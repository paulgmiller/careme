package recipes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/locations"
	"careme/internal/recipes/status"
	"github.com/stretchr/testify/require"
)

func TestRegenerateSharesPendingMealAcrossMenus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		c := cache.NewInMemoryCache()
		progress := NewRecipeProgress(c)
		rio := IO(c)
		p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
		var soupCalls atomic.Int32
		release := make(chan struct{})
		client := progressAIClient{captureRegenerateAIClient: &captureRegenerateAIClient{}, generate: func(_ context.Context, instructions []string) (*ai.Recipe, error) {
			for _, title := range []string{"soup", "salad", "tacos", "pasta"} {
				if strings.Contains(strings.Join(instructions, " "), title) {
					if title == "soup" {
						soupCalls.Add(1)
					}
					return &ai.Recipe{Title: title}, nil
				}
			}
			return nil, errors.New("unexpected meal")
		}}
		critic := &captureCritiqueService{fn: func(r ai.Recipe) (*ai.RecipeCritique, error) {
			if r.Title == "soup" {
				<-release
			}
			return &ai.RecipeCritique{OverallScore: 10}, nil
		}}
		g := newTestGenerator(t, client, critic, fixedStaplesService{}, progress, rio)
		s := newTestServer(t, withTestCache(c), withTestGenerator(g))
		client.menuPlan = &ai.MenuPlan{ResponseID: "first", Plans: []ai.RecipePlan{{DishFormat: "soup"}, {DishFormat: "salad"}}}
		require.NoError(t, s.SaveParams(ctx, p))
		require.NoError(t, s.kickgeneration(ctx, p, guestUser.ID, false))
		synctest.Wait()
		_, first, err := s.mealsInProgress(ctx, p.Hash())
		require.NoError(t, err)
		require.Len(t, first, 2)
		soup := first[0]
		require.NotEmpty(t, soup.Plan.GenerationID)
		require.NotEmpty(t, soup.RecipeHash)
		require.False(t, soup.Reviewed)
		replace := func(hash string, index int, title string) string {
			_, old, err := s.mealsInProgress(ctx, hash)
			require.NoError(t, err)
			require.NoError(t, s.saveRecipeSelection(ctx, "mock-clerk-user-id", hash, recipeSelection{DismissedHashes: []string{old[index].Plan.GenerationID}}))
			client.menuPlan = &ai.MenuPlan{ResponseID: title, Plans: []ai.RecipePlan{{DishFormat: title}}}
			req := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/regenerate", nil)
			req.SetPathValue("hash", hash)
			rr := httptest.NewRecorder()
			s.handleRegenerate(rr, req)
			require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
			synctest.Wait()
			next := rr.Result().Header.Get("Location")
			u, err := req.URL.Parse(next)
			require.NoError(t, err)
			id := u.Query().Get("h")
			_, got, err := s.mealsInProgress(ctx, id)
			require.NoError(t, err)
			require.Len(t, got, 2)
			require.True(t, got[0].Reviewed)
			require.Equal(t, soup, got[1])
			require.Equal(t, 1, client.menuPlanCount)
			card := httptest.NewRecorder()
			s.writePlanCard(ctx, card, id, soup.Plan.GenerationID, true)
			require.Contains(t, card.Body.String(), "soup")
			require.Contains(t, card.Body.String(), id)
			return id
		}
		second := replace(p.Hash(), 1, "tacos")
		third := replace(second, 0, "pasta")
		close(release)
		s.Wait()
		require.EqualValues(t, 1, soupCalls.Load())
		for _, hash := range []string{second, third} {
			list, err := s.FromCache(ctx, hash)
			require.NoError(t, err)
			require.Len(t, list.Recipes, 2)
			require.Equal(t, soup.RecipeHash, list.Recipes[1].ComputeHash())
			require.Equal(t, soup.Plan.GenerationID, list.Recipes[1].GenerationID)
		}
	})
}

func TestMissingKeptMealDoesNotStartNewProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		c := cache.NewInMemoryCache()
		progress := NewRecipeProgress(c)
		p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
		p.PreviousMenuPlanResponseID = "first"
		p.Kept = []ai.RecipePlan{{GenerationID: "missing", DishFormat: "soup"}}
		client := &captureRegenerateAIClient{
			menuPlan: &ai.MenuPlan{ResponseID: "next", Plans: []ai.RecipePlan{{DishFormat: "salad"}}},
			recipe:   &ai.Recipe{Title: "salad"},
		}
		g := newTestGenerator(t, client, nil, fixedStaplesService{}, progress, IO(c))
		require.NoError(t, progress.Start(ctx, p.Hash(), ""))
		_, err := g.GenerateRecipes(ctx, p)
		require.ErrorIs(t, err, cache.ErrNotFound)
		require.ErrorContains(t, err, "missing")
	})
}

func TestRegenerateCompletedListWithoutProgress(t *testing.T) {
	ctx := t.Context()
	c := cache.NewInMemoryCache()
	progress := NewRecipeProgress(c)
	client := &captureRegenerateAIClient{
		menuPlan: &ai.MenuPlan{ResponseID: "next", Plans: []ai.RecipePlan{{DishFormat: "salad"}}},
		recipe:   &ai.Recipe{Title: "salad"},
	}
	g := newTestGenerator(t, client, nil, fixedStaplesService{}, progress, IO(c))
	s := newTestServer(t, withTestCache(c), withTestGenerator(g))
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	require.NoError(t, s.SaveParams(ctx, p))
	soup := ai.Recipe{Title: "soup", GenerationID: "original"}
	saveRecipesForOrigin(t, s, p.Hash(), soup)
	require.NoError(t, s.SaveShoppingList(ctx, &ai.ShoppingList{
		Plan:    &ai.MenuPlan{ResponseID: "mail", Plans: []ai.RecipePlan{{GenerationID: soup.GenerationID, DishFormat: "soup"}}},
		Recipes: []ai.Recipe{soup},
	}, p.Hash()))

	req := httptest.NewRequest(http.MethodPost, "/recipes/"+p.Hash()+"/regenerate", nil)
	req.SetPathValue("hash", p.Hash())
	rr := httptest.NewRecorder()
	s.handleRegenerate(rr, req)
	s.Wait()
	require.Equal(t, http.StatusSeeOther, rr.Code)
	target, err := rr.Result().Location()
	require.NoError(t, err)
	hash := target.Query().Get(queryArgHash)
	list, err := s.FromCache(ctx, hash)
	require.NoError(t, err)
	require.Len(t, list.Recipes, 2)
	require.Equal(t, "salad", list.Recipes[0].Title)
	require.Equal(t, soup.ComputeHash(), list.Recipes[1].ComputeHash())
	_, meals, err := s.mealsInProgress(ctx, hash)
	require.NoError(t, err)
	require.Len(t, meals, 2)
	require.True(t, meals[1].Reviewed)
	require.Equal(t, soup.ComputeHash(), meals[1].RecipeHash)
}

func TestKeptMealFailureStopsRegeneration(t *testing.T) {
	ctx := t.Context()
	progress := NewRecipeProgress(cache.NewInMemoryCache())
	require.NoError(t, progress.RecipeFailed(ctx, "soup", errors.New("review failed")))
	recipe, err := progress.recipeForGeneration(ctx, "soup", true, false)
	require.ErrorContains(t, err, "meal soup failed: review failed")
	require.Nil(t, recipe)
}

func TestRegenerateWithoutDismissalsKeepsAllGenerationIDs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		query string
	}{
		{"pending", 0, ""},
		{"partial with note", 1, "?instructions=make+it+vegetarian"},
		{"completed", 3, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			generator := &captureKickgenerationGenerator{}
			s := newTestServer(t, withTestGenerator(generator))
			p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			hash := p.Hash()
			require.NoError(t, s.SaveParams(ctx, p))
			plans := []ai.RecipePlan{{GenerationID: "one", DishFormat: "soup"}, {GenerationID: "two", DishFormat: "salad"}, {GenerationID: "three", DishFormat: "pasta"}}
			menu, err := s.saveMenuPlan(ctx, hash, &ai.MenuPlan{ResponseID: "menu", Plans: plans})
			require.NoError(t, err)
			progress := s.generationStatuses.(*status.Store)
			require.NoError(t, progress.Start(ctx, hash, ""))
			require.NoError(t, progress.Plan(ctx, hash, plans))
			list := &ai.ShoppingList{Plan: menu}
			for _, plan := range plans[:tc.count] {
				r := ai.Recipe{GenerationID: plan.GenerationID, Title: plan.DishFormat}
				saveRecipesForOrigin(t, s, hash, r)
				require.NoError(t, progress.RecipeReady(ctx, plan.GenerationID, r.ComputeHash()))
				list.Recipes = append(list.Recipes, r)
			}
			if tc.count == len(plans) {
				require.NoError(t, s.SaveShoppingList(ctx, list, hash))
			}
			req := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/regenerate"+tc.query, nil)
			req.SetPathValue("hash", hash)
			rr := httptest.NewRecorder()
			s.handleRegenerate(rr, req)
			s.Wait()
			require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
			next := generator.LastParams()
			require.NotNil(t, next)
			require.Empty(t, next.Saved)
			require.Empty(t, next.Dismissed)
			require.Equal(t, plans, next.Kept)
		})
	}
}

func TestRetryPublishedMenu(t *testing.T) {
	for _, tc := range []struct {
		name      string
		inherited bool
	}{{"failed original", false}, {"failed inherited", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c := cache.NewInMemoryCache()
			// Keep progress separate so retries must use the injected status store.
			progress := &recipeProgress{Store: status.NewStore(cache.NewInMemoryCache()), recipes: IO(c)}
			p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			menu := &ai.MenuPlan{ResponseID: "menu", Plans: []ai.RecipePlan{{DishFormat: "salad"}}}
			if tc.inherited {
				p.PreviousMenuPlanResponseID = "first"
				p.Kept = []ai.RecipePlan{{DishFormat: "soup", GenerationID: "original-soup"}}
				require.NoError(t, progress.RecipeFailed(ctx, p.Kept[0].GenerationID, errors.New("soup failed")))
			} else {
				menu.Plans = append(menu.Plans, ai.RecipePlan{DishFormat: "soup"})
			}
			var soups, salads atomic.Int32
			client := progressAIClient{captureRegenerateAIClient: &captureRegenerateAIClient{menuPlan: menu}, generate: func(_ context.Context, instructions []string) (*ai.Recipe, error) {
				if strings.Contains(strings.Join(instructions, " "), "soup") {
					if soups.Add(1) == 1 && !tc.inherited {
						return nil, errors.New("soup failed")
					}
					return &ai.Recipe{Title: "soup"}, nil
				}
				salads.Add(1)
				return &ai.Recipe{Title: "salad"}, nil
			}}
			g := newTestGenerator(t, client, nil, fixedStaplesService{}, progress, IO(c))
			s := newTestServer(t, withTestCache(c), withTestStatusStore(progress), withTestGenerator(g))
			require.NoError(t, s.SaveParams(ctx, p))
			require.NoError(t, s.kickgeneration(ctx, p, guestUser.ID, false))
			s.Wait()
			got, err := progress.Load(ctx, p.Hash())
			require.NoError(t, err)
			require.Contains(t, got.Failed, "soup failed")
			if tc.inherited {
				require.Zero(t, soups.Load())
			} else {
				require.EqualValues(t, 1, soups.Load())
			}
			require.EqualValues(t, 1, salads.Load())
			client.menuPlan = nil // A second planning request cannot succeed.
			beforePlan, err := s.menuPlanFromCache(ctx, p.Hash())
			require.NoError(t, err)
			beforeParams, err := s.ParamsFromCache(ctx, p.Hash())
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/recipes/"+p.Hash()+"/retry", nil)
			req.SetPathValue("hash", p.Hash())
			rr := httptest.NewRecorder()
			s.handleRetryGeneration(rr, req)
			s.Wait()
			require.Equal(t, http.StatusSeeOther, rr.Code)
			list, err := s.FromCache(ctx, p.Hash())
			require.NoError(t, err)
			require.Len(t, list.Recipes, 2)
			require.Equal(t, beforePlan.Plans[1].GenerationID, list.Recipes[1].GenerationID)
			require.Equal(t, "soup", list.Recipes[1].Title)
			if tc.inherited {
				require.EqualValues(t, 1, soups.Load())
			} else {
				require.EqualValues(t, 2, soups.Load())
			}
			require.EqualValues(t, 1, salads.Load())
			require.Equal(t, beforePlan, list.Plan)
			afterParams, err := s.ParamsFromCache(ctx, p.Hash())
			require.NoError(t, err)
			require.Equal(t, beforeParams, afterParams)
		})
	}
}
