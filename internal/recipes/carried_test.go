package recipes

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/locations"
	"careme/internal/recipes/status"
	"github.com/stretchr/testify/require"
)

func TestRegenerateKeepsOriginalWorkerAcrossPlans(t *testing.T) {
	ctx := t.Context()
	replacement := ai.Recipe{Title: "Tacos"}
	nextMenu := &ai.MenuPlan{ResponseID: "second", Plans: []ai.RecipePlan{{DishFormat: "tacos"}}}
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1), shoppingList: &ai.ShoppingList{Plan: nextMenu, Recipes: []ai.Recipe{replacement}}}
	s := newTestServer(t, withTestGenerator(generator))
	statuses := s.generationStatuses.(*status.Store)
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	origin := p.Hash()
	require.NoError(t, s.SaveParams(ctx, p))
	plans := []ai.RecipePlan{{DishFormat: "stew"}, {DishFormat: "soup"}, {DishFormat: "salad"}}
	_, err := s.saveMenuPlan(ctx, origin, &ai.MenuPlan{ResponseID: "first", Plans: plans})
	require.NoError(t, err)
	require.NoError(t, statuses.Start(ctx, origin, ""))
	require.NoError(t, statuses.Plan(ctx, origin, plans))
	salad := ai.Recipe{Title: "Salad", PlanHash: plans[2].ComputeHash()}
	saveRecipesForOrigin(t, s, origin, salad)
	require.NoError(t, statuses.RecipeReady(ctx, origin, 2, salad.ComputeHash()))
	regenerate := func(hash string, hide ai.RecipePlan) *generatorParams {
		require.NoError(t, s.saveRecipeSelection(ctx, "user", hash, recipeSelection{DismissedHashes: []string{hide.ComputeHash()}}))
		list, err := s.listForRegeneration(ctx, hash)
		require.NoError(t, err)
		next, err := s.paramsForAction(ctx, hash, "user", "", list)
		require.NoError(t, err)
		require.Len(t, next.Dismissed, 1)
		require.Empty(t, next.Saved)
		require.Equal(t, []mealSource{{origin, plans[1].ComputeHash()}, {origin, plans[2].ComputeHash()}}, next.Kept)
		return next
	}
	next := regenerate(origin, plans[0])
	require.NoError(t, s.SaveParams(ctx, next))
	_, err = s.saveMenuPlan(ctx, next.Hash(), nextMenu)
	require.NoError(t, err)
	// The soup title comes from the original plan, but Restore acts on this list.
	card := httptest.NewRecorder()
	s.writePlanCard(ctx, card, next.Hash(), plans[1].ComputeHash(), true)
	require.Contains(t, card.Body.String(), "soup")
	require.Contains(t, card.Body.String(), next.Hash())
	require.NotContains(t, card.Body.String(), origin)

	require.NoError(t, s.kickgeneration(ctx, next, guestUser.ID))
	select {
	case <-generator.called:
	case <-time.After(2 * time.Second):
		t.Fatal("replacement waited for soup")
	}
	require.NoError(t, statuses.Plan(ctx, next.Hash(), nextMenu.Plans))
	third := regenerate(next.Hash(), nextMenu.Plans[0])
	require.NotEqual(t, next.Hash(), third.Hash())
	soup := ai.Recipe{Title: "Reviewed soup", OriginHash: origin, PlanHash: plans[1].ComputeHash()}
	require.NoError(t, s.saveRecipe(ctx, soup))
	require.NoError(t, statuses.RecipeReady(ctx, origin, 1, soup.ComputeHash()))
	s.Wait()
	result, err := s.FromCache(ctx, next.Hash())
	require.NoError(t, err)
	require.Len(t, result.Recipes, 3)
	require.Equal(t, soup.ComputeHash(), result.Recipes[1].ComputeHash())
	require.Equal(t, salad.ComputeHash(), result.Recipes[2].ComputeHash())
	require.Equal(t, plans[1:], result.Plan.Plans[1:])
}

func TestRetryFailedCarriedMeal(t *testing.T) {
	ctx := t.Context()
	generator := &captureKickgenerationGenerator{}
	s := newTestServer(t, withTestGenerator(generator))
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	hash := p.Hash()
	require.NoError(t, s.SaveParams(ctx, p))
	plan, err := s.saveMenuPlan(ctx, hash, &ai.MenuPlan{Plans: []ai.RecipePlan{{DishFormat: "soup"}}})
	require.NoError(t, err)
	statuses := s.generationStatuses.(*status.Store)
	require.NoError(t, statuses.Start(ctx, hash, ""))
	require.NoError(t, statuses.Plan(ctx, hash, plan.Plans))
	require.NoError(t, statuses.Fail(ctx, hash, errors.New("failed soup")))
	kept := []mealSource{{hash, plan.Plans[0].ComputeHash()}}
	_, err = s.keptSlots(ctx, kept)
	require.ErrorContains(t, err, "failed soup")
	require.NoError(t, s.retryKept(ctx, kept))
	s.Wait()
	require.Equal(t, hash, generator.LastParams().Hash())
}

func TestKeptMealMatchesReorderedShoppingList(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	soup := ai.RecipePlan{DishFormat: "soup"}
	salad := ai.RecipePlan{DishFormat: "salad"}
	first := ai.Recipe{Title: "Caesar", PlanHash: salad.ComputeHash()}
	second := ai.Recipe{Title: "Minestrone", PlanHash: soup.ComputeHash()}
	list := ai.ShoppingList{Plan: &ai.MenuPlan{Plans: []ai.RecipePlan{soup, salad}}, Recipes: []ai.Recipe{first, second}}
	require.NoError(t, s.SaveShoppingList(ctx, &list, "original"))
	slots, err := s.keptSlots(ctx, []mealSource{{"original", soup.ComputeHash()}})
	require.NoError(t, err)
	require.Equal(t, second.ComputeHash(), slots[0].RecipeHash)
	views, err := shoppingRecipeViews(shoppingListViewInput{list: list, selection: recipeSelection{DismissedHashes: []string{soup.ComputeHash()}}})
	require.NoError(t, err)
	require.False(t, views[0].Dismissed)
	require.True(t, views[1].Dismissed)
	_, err = s.keptSlots(ctx, []mealSource{{"original", "absent"}})
	require.ErrorContains(t, err, "missing meal")
}
