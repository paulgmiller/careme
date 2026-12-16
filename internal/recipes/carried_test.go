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
	nextMenu := &ai.MenuPlan{ResponseID: "second", Plans: []ai.RecipePlan{{DishFormat: "tacos"}}}
	replacement := ai.Recipe{Title: "Tacos", PlanHash: nextMenu.Plans[0].ComputeHash()}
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
		require.Equal(t, hash, next.ParentHash)
		slots, err := s.parentSlots(ctx, next, false)
		require.NoError(t, err)
		require.Len(t, slots, 2)
		require.Equal(t, plans[1], slots[0].Plan)
		require.Equal(t, salad.ComputeHash(), slots[1].RecipeHash)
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

	// The same two meals now come from the completed middle list.
	slots, err := s.parentSlots(ctx, third, false)
	require.NoError(t, err)
	require.Len(t, slots, 2)
	require.Equal(t, soup.ComputeHash(), slots[0].RecipeHash)
	require.Equal(t, salad.ComputeHash(), slots[1].RecipeHash)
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
	next := &generatorParams{ParentHash: hash}
	require.NoError(t, statuses.Start(ctx, hash, ""))
	// Between Start and Plan, the child must still wait for soup.
	slots, err := s.parentSlots(ctx, next, false)
	require.NoError(t, err)
	require.Equal(t, []status.Slot{{Plan: plan.Plans[0]}}, slots)
	require.NoError(t, statuses.Plan(ctx, hash, plan.Plans))
	require.NoError(t, statuses.Fail(ctx, hash, errors.New("failed soup")))
	_, err = s.parentSlots(ctx, next, false)
	require.ErrorContains(t, err, "failed soup")
	_, err = s.parentSlots(ctx, next, true)
	require.NoError(t, err)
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
	next := &generatorParams{ParentHash: "original", Saved: []ai.Recipe{first}}
	slots, err := s.parentSlots(ctx, next, false)
	require.NoError(t, err)
	require.Len(t, slots, 1)
	require.Equal(t, soup, slots[0].Plan)
	require.Equal(t, second.ComputeHash(), slots[0].RecipeHash)
	views, err := shoppingRecipeViews(shoppingListViewInput{list: list, selection: recipeSelection{DismissedHashes: []string{soup.ComputeHash()}}})
	require.NoError(t, err)
	require.False(t, views[0].Dismissed)
	require.True(t, views[1].Dismissed)
	next.Dismissed = []ai.Recipe{*plannedRecipe(soup)}
	slots, err = s.parentSlots(ctx, next, false)
	require.NoError(t, err)
	require.Empty(t, slots)
}

func TestParentSlotsDistinguishIdenticalPreviews(t *testing.T) {
	ctx := t.Context()
	s := newTestServer(t)
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	require.NoError(t, s.SaveParams(ctx, p))
	first := ai.RecipePlan{DishFormat: "soup", RecipeInstructions: []string{"blend"}}
	second := ai.RecipePlan{DishFormat: "soup", RecipeInstructions: []string{"leave chunky"}}
	statuses := s.generationStatuses.(*status.Store)
	require.NoError(t, statuses.Start(ctx, p.Hash(), ""))
	require.NoError(t, statuses.Plan(ctx, p.Hash(), []ai.RecipePlan{first, second}))
	next := &generatorParams{Location: p.Location, ParentHash: p.Hash(), Dismissed: []ai.Recipe{*plannedRecipe(first)}}
	slots, err := s.parentSlots(ctx, next, false)
	require.NoError(t, err)
	require.Equal(t, []status.Slot{{Plan: second}}, slots)
}

func TestParentSlotsRejectsMissingMenuPlan(t *testing.T) {
	s := newTestServer(t)
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{}, "original"))
	_, err := s.parentSlots(t.Context(), &generatorParams{ParentHash: "original"}, false)
	require.ErrorContains(t, err, "shopping list original has no menu plan")
}
