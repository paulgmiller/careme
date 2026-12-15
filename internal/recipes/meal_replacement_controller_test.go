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

func mealPost(mux http.Handler, path, note string, htmx bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"instructions": {note}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestMealReplacementHTTP(t *testing.T) {
	t.Parallel()
	c := cache.NewInMemoryCache()
	g := &mealRetryGenerator{started: make(chan struct{}, 3), release: make(chan struct{})}
	close(g.release)
	s, mux := mealHTTPServer(t, c, g)
	replica, replicaMux := mealHTTPServer(t, c, g)
	p := DefaultParams(&locations.Location{ID: "70000002", Name: "Test Store"}, time.Now())
	p.Instructions = "Keep dinner simple"
	require.NoError(t, s.SaveParams(t.Context(), p))
	hash := p.Hash()
	progress := s.generationStatuses.(*status.Store)
	menu := ai.MenuPlan{ResponseID: "parent-response", PromptCacheKey: "parent-prompt", Plans: []ai.RecipePlan{{Cuisine: "Tacos"}, {Cuisine: "Curry"}}}
	require.NoError(t, progress.Start(t.Context(), hash, status.InitialMessage))
	require.NoError(t, progress.Plan(t.Context(), hash, menu))
	path := "/recipes/" + hash + "/slots/1/replace"
	// Old in-flight runs have placeholders but no standalone menu yet.
	require.Equal(t, http.StatusConflict, mealPost(mux, path, "", false).Code)
	_, err := s.saveMenuPlan(t.Context(), hash, &menu)
	require.NoError(t, err)

	// The visible draft title is the dish the user passed on, even during review.
	draft := ai.Recipe{Title: "Chickpea curry"}
	require.NoError(t, s.SaveRecipe(t.Context(), draft))
	require.NoError(t, progress.RecipeDraft(t.Context(), hash, 1, draft.ComputeHash()))
	// Two replicas receive the same form from a live menu before either recipe finishes.
	var replies [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i, handler := range []http.Handler{mux, replicaMux} {
		wg.Go(func() { replies[i] = mealPost(handler, path, "  make it vegetarian  ", true) })
	}
	wg.Wait()
	s.wg.Wait()
	replica.wg.Wait()
	require.Equal(t, int32(1), g.count.Load())
	fork := g.LastParams()
	require.NotNil(t, fork.Fork)
	require.Equal(t, &draft, fork.Fork.Recipes[1])
	assert.Equal(t, menu.ResponseRef(), fork.Fork.Menu.ResponseRef())
	assert.Equal(t, "make it vegetarian", fork.Fork.Note)
	assert.Equal(t, p.Instructions, fork.Instructions)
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
	after := mealPost(mux, path, "make it vegetarian", false)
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

func TestMealReplacementKeepsRetainedSelections(t *testing.T) {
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
	fork, err := s.paramsForReplacement(t.Context(), p.Hash(), 1, "", "user")
	require.NoError(t, err)
	assert.Equal(t, []string{soup.ComputeHash()}, fork.baseSelection().SavedHashes)
	assert.Equal(t, []string{tacos.ComputeHash()}, fork.baseSelection().DismissedHashes)
	guestFork, err := s.paramsForReplacement(t.Context(), p.Hash(), 1, "", "")
	require.NoError(t, err)
	assert.NotEqual(t, fork.Hash(), guestFork.Hash())
	require.NoError(t, s.SaveParams(t.Context(), fork))
	saved, err := s.ParamsFromCache(t.Context(), fork.Hash())
	require.NoError(t, err)
	assert.Equal(t, fork.baseSelection(), saved.baseSelection())
}

func TestMealReplacementGuestLimit(t *testing.T) {
	t.Parallel()
	s, mux := mealHTTPServer(t, cache.NewInMemoryCache(), nil)
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Curry"}}}, p.Hash()))
	path := "/recipes/" + p.Hash() + "/slots/0/replace"
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "2"})
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Contains(t, rr.Header().Get("Location"), "account")
	fork, err := s.paramsForReplacement(t.Context(), p.Hash(), 0, "", "")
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

func TestMealReplacementHTTPMalformed(t *testing.T) {
	t.Parallel()
	s, mux := mealHTTPServer(t, cache.NewInMemoryCache(), nil)
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	menu := ai.MenuPlan{ResponseID: "resp", Plans: []ai.RecipePlan{{Cuisine: "Curry"}}}
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Plan: &menu, Recipes: []ai.Recipe{{Title: "Curry"}}}, p.Hash()))
	for _, index := range []string{"oops", "-1", "1"} {
		rr := mealPost(mux, "/recipes/"+p.Hash()+"/slots/"+index+"/replace", "", true)
		assert.Equal(t, http.StatusBadRequest, rr.Code, index)
	}
	missing := mealPost(mux, "/recipes/unknown/slots/0/replace", "", false)
	assert.Equal(t, http.StatusNotFound, missing.Code)
}

type mealRetryGenerator struct {
	captureKickgenerationGenerator
	count   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (g *mealRetryGenerator) GenerateRecipes(ctx context.Context, p *generatorParams) (*ai.ShoppingList, error) {
	g.count.Add(1)
	g.started <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-g.release:
	}
	return g.captureKickgenerationGenerator.GenerateRecipes(ctx, p)
}

func TestMealRetryConcurrentReplicas(t *testing.T) {
	t.Parallel()
	c := cache.NewInMemoryCache()
	g := &mealRetryGenerator{started: make(chan struct{}, 2), release: make(chan struct{}), captureKickgenerationGenerator: captureKickgenerationGenerator{shoppingList: &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Retry meal"}}}}}
	owner, ownerMux := mealHTTPServer(t, c, g)
	replica, replicaMux := mealHTTPServer(t, c, g)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(g.release) }) }
	t.Cleanup(func() { release(); owner.wg.Wait(); replica.wg.Wait() })
	p := DefaultParams(&locations.Location{ID: "70000002", Name: "Test Store"}, time.Now())
	require.NoError(t, owner.SaveParams(t.Context(), p))
	hash := p.Hash()
	progress := owner.generationStatuses.(*status.Store)
	require.NoError(t, progress.Start(t.Context(), hash, "original run"))
	require.NoError(t, progress.Fail(t.Context(), hash, errors.New("original failed")))
	retry := *p
	retry.RetryOf = hash
	retryHash := retry.Hash()
	require.NotEqual(t, hash, retryHash)
	replies := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i, mux := range []http.Handler{ownerMux, replicaMux} {
		wg.Go(func() { replies[i] = mealPost(mux, "/recipes/"+hash+"/retry", "", false) })
	}
	wg.Wait()
	for _, rr := range replies {
		require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
		redirect, err := url.Parse(rr.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, retryHash, redirect.Query().Get("h"))
	}
	select {
	case <-g.started:
	case <-time.After(5 * time.Second):
		t.Fatal("retry generation never started")
	}
	assert.Equal(t, int32(1), g.count.Load())
	saved, err := replica.ParamsFromCache(t.Context(), retryHash)
	require.NoError(t, err)
	assert.Equal(t, hash, saved.RetryOf)
	assert.Equal(t, retryHash, saved.Hash())
	old, err := progress.Load(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, "original failed", old.Failed)
	assert.Equal(t, "original run", old.Message)
	// A late old worker can only publish under its original URL.
	require.NoError(t, owner.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Late original meal"}}}, hash))
	release()
	owner.wg.Wait()
	replica.wg.Wait()
	current, err := replica.FromCache(t.Context(), retryHash)
	require.NoError(t, err)
	require.Len(t, current.Recipes, 1)
	assert.Equal(t, "Retry meal", current.Recipes[0].Title)
	original, err := owner.FromCache(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, "Late original meal", original.Recipes[0].Title)
	assert.Equal(t, int32(1), g.count.Load())
}

func TestMealRetryActiveJoinsOriginal(t *testing.T) {
	t.Parallel()
	c := cache.NewInMemoryCache()
	g := &mealRetryGenerator{started: make(chan struct{}, 1), release: make(chan struct{})}
	s, mux := mealHTTPServer(t, c, g)
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.generationStatuses.Start(t.Context(), p.Hash(), "active"))
	rr := mealPost(mux, "/recipes/"+p.Hash()+"/retry", "", false)
	require.Equal(t, http.StatusSeeOther, rr.Code)
	target, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, p.Hash(), target.Query().Get("h"))
	s.wg.Wait()
	assert.Zero(t, g.count.Load())
}
