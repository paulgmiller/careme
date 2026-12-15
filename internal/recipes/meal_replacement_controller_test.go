package recipes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/guest"
	"careme/internal/locations"
	"careme/internal/recipes/status"
	utypes "careme/internal/users/types"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mealHTTPServer(t *testing.T, c cache.ListCache, g generator) (*server, *http.ServeMux) {
	t.Helper()
	options := []testServerOption{withTestCache(c), withTestClerk(noSessionAuth{})}
	if g != nil {
		options = append(options, withTestGenerator(g))
	}
	s := newTestServer(t, options...)
	mux := http.NewServeMux()
	s.registerShoppingListRoutes(mux)
	return s, mux
}

func mealPost(mux http.Handler, path, note string, htmx bool, slots ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"instructions": {note}, "dismissed": slots}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestMenuReplanHTTP(t *testing.T) {
	t.Parallel()
	c := cache.NewInMemoryCache()
	g := &countMenuGenerator{}
	s, mux := mealHTTPServer(t, c, g)
	replica, replicaMux := mealHTTPServer(t, c, g)
	p := DefaultParams(&locations.Location{ID: "70000002", Name: "Test Store"}, time.Now())
	p.Instructions = "Keep dinner simple"
	require.NoError(t, s.SaveParams(t.Context(), p))
	hash := p.Hash()
	progress := s.generationStatuses.(*status.Store)
	menu := ai.MenuPlan{ResponseID: "parent-response", PromptCacheKey: "parent-prompt", Plans: []ai.RecipePlan{{Cuisine: "Tacos"}, {Cuisine: "Curry"}}}
	require.NoError(t, progress.Start(t.Context(), hash, status.InitialMessage))
	require.NoError(t, progress.Plan(t.Context(), hash, menu.Plans))
	path := "/recipes/" + hash + "/regenerate"
	// Old in-flight runs have placeholders but no standalone menu yet.
	require.Equal(t, http.StatusConflict, mealPost(mux, path, "", false).Code)
	_, err := s.saveMenuPlan(t.Context(), hash, &menu)
	require.NoError(t, err)

	// Submitting while a draft is under review uses the same slot as the completed menu.
	draft := ai.Recipe{Title: "Chickpea curry"}
	require.NoError(t, s.SaveRecipe(t.Context(), draft))
	require.NoError(t, progress.RecipeDraft(t.Context(), hash, 1, draft.ComputeHash()))
	// Two replicas receive the same form from a live menu before either recipe finishes.
	var replies [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i, handler := range []http.Handler{mux, replicaMux} {
		slots := [][]string{{"0", "1"}, {"1", "0", "0"}}[i]
		wg.Go(func() { replies[i] = mealPost(handler, path, "  make it vegetarian  ", true, slots...) })
	}
	wg.Wait()
	s.wg.Wait()
	replica.wg.Wait()
	require.Equal(t, int32(1), g.count.Load())
	fork := g.LastParams()
	require.Equal(t, hash, fork.ParentHash)
	assert.Equal(t, []int{0, 1}, fork.DismissedSlots)
	assert.Equal(t, "make it vegetarian", fork.Instructions)
	assert.NotEqual(t, hash, fork.Hash())
	for _, rr := range replies {
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		target, err := url.Parse(rr.Header().Get("HX-Redirect"))
		require.NoError(t, err)
		assert.Equal(t, fork.Hash(), target.Query().Get("h"))
	}

	// A form opened on a pending card still addresses the same meal after it finishes.
	original := &ai.ShoppingList{Plan: &menu, Recipes: []ai.Recipe{{Title: "Tacos"}, {Title: "Curry"}}}
	require.NoError(t, s.SaveShoppingList(t.Context(), original, hash))
	after := mealPost(mux, path, "make it vegetarian", false, "0", "1")
	require.Equal(t, http.StatusSeeOther, after.Code)
	target, err := url.Parse(after.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, fork.Hash(), target.Query().Get("h"))
	assert.Equal(t, int32(1), g.count.Load())

	blank := mealPost(mux, path, "", false)
	require.Equal(t, http.StatusSeeOther, blank.Code, blank.Body.String())
	s.wg.Wait()
	assert.Equal(t, int32(2), g.count.Load())
	assert.NotEqual(t, fork.Hash(), g.LastParams().Hash())
	got, err := s.FromCache(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, original, got)
}

func TestMenuReplanKeepsRetainedSelections(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	soup := ai.Recipe{Title: "Soup"}
	tacos := ai.Recipe{Title: "Tacos"}
	curry := ai.Recipe{Title: "Curry"}
	p.Saved = []ai.Recipe{soup}
	require.NoError(t, s.SaveParams(t.Context(), p))
	menu := ai.MenuPlan{ResponseID: "parent", Plans: []ai.RecipePlan{{Cuisine: "Tacos"}, {Cuisine: "Curry"}}}
	list := ai.ShoppingList{Plan: &menu, Recipes: []ai.Recipe{tacos, curry, soup}}
	require.NoError(t, s.SaveShoppingList(t.Context(), &list, p.Hash()))
	var selection recipeSelection
	selection.markSaved(curry.ComputeHash())
	selection.markDismissed(tacos.ComputeHash())
	require.NoError(t, s.saveRecipeSelection(t.Context(), "user", p.Hash(), selection))
	user := &utypes.User{ID: "user"}
	fork, history, err := s.paramsForReplan(t.Context(), p.Hash(), []string{"1"}, "", user)
	require.NoError(t, err)
	assert.Equal(t, []string{soup.ComputeHash()}, fork.baseSelection().SavedHashes)
	assert.Equal(t, []ai.Recipe{curry}, history)
	assert.Empty(t, fork.baseSelection().DismissedHashes)
	guestFork, _, err := s.paramsForReplan(t.Context(), p.Hash(), []string{"1"}, "", nil)
	require.NoError(t, err)
	assert.Equal(t, fork.Hash(), guestFork.Hash())
	require.NoError(t, s.SaveParams(t.Context(), fork))
	saved, err := s.ParamsFromCache(t.Context(), fork.Hash())
	require.NoError(t, err)
	assert.Equal(t, fork.baseSelection(), saved.baseSelection())
}

func TestReplanKeepsAddedRecipeUntilReviewIsPublished(t *testing.T) {
	s, _ := mealHTTPServer(t, cache.NewInMemoryCache(), nil)
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	p.ParentHash = "previous-menu"
	tacos := ai.Recipe{Title: "Tacos"}
	p.AddedSlots = map[int]string{1: tacos.ComputeHash()}
	assert.Empty(t, p.baseSelectionForList([]ai.Recipe{{Title: "Soup"}, {Title: "Recovered tacos"}}).SavedHashes)
	require.NoError(t, s.SaveParams(t.Context(), p))
	menu := ai.MenuPlan{ResponseID: "source", Plans: []ai.RecipePlan{{Cuisine: "Soup"}, {Cuisine: "Tacos"}}}
	_, err := s.saveMenuPlan(t.Context(), p.Hash(), &menu)
	require.NoError(t, err)
	progress := s.generationStatuses.(*status.Store)
	require.NoError(t, progress.Start(t.Context(), p.Hash(), status.InitialMessage))
	require.NoError(t, progress.Plan(t.Context(), p.Hash(), menu.Plans))
	keep, _, err := s.paramsForReplan(t.Context(), p.Hash(), []string{"0"}, "", nil)
	require.NoError(t, err)
	assert.Equal(t, map[int]string{0: tacos.ComputeHash()}, keep.AddedSlots)
	drop, _, err := s.paramsForReplan(t.Context(), p.Hash(), []string{"1"}, "", nil)
	require.NoError(t, err)
	assert.Empty(t, drop.AddedSlots)
}

func TestMenuReplanGuestLimit(t *testing.T) {
	t.Parallel()
	s, mux := mealHTTPServer(t, cache.NewInMemoryCache(), nil)
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Curry"}}}, p.Hash()))
	path := "/recipes/" + p.Hash() + "/regenerate"
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "2"})
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Contains(t, rr.Header().Get("Location"), "account")
	fork, _, err := s.paramsForReplan(t.Context(), p.Hash(), nil, "", nil)
	require.NoError(t, err)
	exists, err := s.ParamsExist(t.Context(), fork)
	require.NoError(t, err)
	assert.False(t, exists)

	require.NoError(t, s.SaveParams(t.Context(), fork))
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	target, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, fork.Hash(), target.Query().Get("h"))
}

func TestMenuReplanHTTPMalformed(t *testing.T) {
	t.Parallel()
	s, mux := mealHTTPServer(t, cache.NewInMemoryCache(), nil)
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	menu := ai.MenuPlan{ResponseID: "resp", Plans: []ai.RecipePlan{{Cuisine: "Curry"}}}
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Plan: &menu, Recipes: []ai.Recipe{{Title: "Curry"}}}, p.Hash()))
	for _, index := range []string{"oops", "-1", "1"} {
		rr := mealPost(mux, "/recipes/"+p.Hash()+"/regenerate", "", true, index)
		assert.Equal(t, http.StatusBadRequest, rr.Code, index)
	}
	missing := mealPost(mux, "/recipes/unknown/regenerate", "", false)
	assert.Equal(t, http.StatusNotFound, missing.Code)
}

type countMenuGenerator struct {
	captureKickgenerationGenerator
	count atomic.Int32
}

func (g *countMenuGenerator) GenerateRecipes(ctx context.Context, p *generatorParams) (*ai.ShoppingList, error) {
	g.count.Add(1)
	return g.captureKickgenerationGenerator.GenerateRecipes(ctx, p)
}

func TestFailedReplanRetriesOriginalURL(t *testing.T) {
	s, mux := mealHTTPServer(t, cache.NewInMemoryCache(), &captureKickgenerationGenerator{})
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	p.ParentHash = "source"
	p.DismissedSlots = []int{1, 2}
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.generationStatuses.Start(t.Context(), p.Hash(), "planning"))
	require.NoError(t, s.generationStatuses.Fail(t.Context(), p.Hash(), errors.New("planner failed")))
	rr := mealPost(mux, "/recipes/"+p.Hash()+"/retry", "", false)
	require.Equal(t, http.StatusSeeOther, rr.Code)
	target, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, p.Hash(), target.Query().Get("h"))
	s.Wait()
	_, err = s.FromCache(t.Context(), p.Hash())
	require.NoError(t, err)
}
