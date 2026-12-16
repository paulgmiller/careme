package recipes

import (
	"errors"
	"net/http"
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
		next.ParentHash = hash
		_, slots, err := s.parentMeals(ctx, next)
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
	// The inherited soup is rendered by the next poll.
	card := httptest.NewRecorder()
	s.writePlanCard(ctx, card, next.Hash(), plans[1].ComputeHash(), true)
	require.Equal(t, http.StatusNoContent, card.Code)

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
	require.Equal(t, []ai.RecipePlan{{DishFormat: "tacos"}}, result.Plan.Plans)
	require.Equal(t, plans[1].ComputeHash(), result.Recipes[1].PlanHash)
	require.Equal(t, plans[2].ComputeHash(), result.Recipes[2].PlanHash)

	// The same two meals now come from the completed middle list.
	recipes, slots, err := s.parentMeals(ctx, third)
	require.NoError(t, err)
	require.Empty(t, slots)
	require.Equal(t, result.Recipes[1:], recipes)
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
	next := &generatorParams{ParentHash: hash, Location: p.Location, Date: p.Date, Instructions: "vegetarian"}
	require.NoError(t, statuses.Start(ctx, hash, ""))
	_, _, err = s.parentMeals(ctx, next)
	require.ErrorContains(t, err, "parent shopping list "+hash+" has no recipe slots")
	require.NoError(t, statuses.Plan(ctx, hash, plan.Plans))
	require.NoError(t, statuses.Fail(ctx, hash, errors.New("failed soup")))
	_, _, err = s.parentMeals(ctx, next)
	require.ErrorContains(t, err, "failed soup")
	require.NoError(t, s.SaveParams(ctx, next))
	require.NoError(t, statuses.Start(ctx, next.Hash(), ""))
	require.NoError(t, statuses.Plan(ctx, next.Hash(), []ai.RecipePlan{{DishFormat: "salad"}}))
	page := httptest.NewRecorder()
	s.handleRecipes(page, httptest.NewRequest(http.MethodGet, "/recipes?h="+next.Hash(), nil))
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), "failed soup")
	path := "/recipes/" + next.Hash() + "/retry"
	require.Contains(t, page.Body.String(), path)
	require.Nil(t, generator.LastParams())

	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.SetPathValue("hash", next.Hash())
	rr := httptest.NewRecorder()
	s.handleRetryGeneration(rr, req)
	s.Wait()
	require.Equal(t, http.StatusSeeOther, rr.Code)
	_, err = s.FromCache(ctx, hash)
	require.NoError(t, err)
	_, err = s.FromCache(ctx, next.Hash())
	require.NoError(t, err)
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
	recipes, slots, err := s.parentMeals(ctx, next)
	require.NoError(t, err)
	require.Empty(t, slots)
	require.Equal(t, []ai.Recipe{second}, recipes)
	kept, err := s.waitForKeptRecipes(ctx, next)
	require.NoError(t, err)
	require.Equal(t, []ai.Recipe{second}, kept)
	views, err := shoppingRecipeViews(shoppingListViewInput{list: list, selection: recipeSelection{DismissedHashes: []string{soup.ComputeHash()}}})
	require.NoError(t, err)
	require.False(t, views[0].Dismissed)
	require.True(t, views[1].Dismissed)
	next.Dismissed = []ai.Recipe{*plannedRecipe(soup)}
	recipes, _, err = s.parentMeals(ctx, next)
	require.NoError(t, err)
	require.Empty(t, recipes)
}

func TestParentMealsDistinguishIdenticalPreviews(t *testing.T) {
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
	_, slots, err := s.parentMeals(ctx, next)
	require.NoError(t, err)
	require.Equal(t, []status.Slot{{Plan: second}}, slots)

	// Failure of the hidden soup must not block the reviewed one.
	require.NoError(t, statuses.RecipeReady(ctx, p.Hash(), 1, "chunky"))
	require.NoError(t, statuses.Fail(ctx, p.Hash(), errors.New("blended soup failed")))
	_, slots, err = s.parentMeals(ctx, next)
	require.NoError(t, err)
	require.Equal(t, []status.Slot{{Plan: second, RecipeHash: "chunky", Reviewed: true}}, slots)
}

func TestHiddenParentMealFinishesBeforeRestore(t *testing.T) {
	ctx := t.Context()
	s := newTestServer(t)
	recipe := ai.Recipe{Title: "Finished soup", PlanHash: "soup"}
	require.NoError(t, s.SaveShoppingList(ctx, &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, "parent"))
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	p.ParentHash = "parent"
	require.NoError(t, s.SaveParams(ctx, p))
	_, err := s.saveMenuPlan(ctx, p.Hash(), &ai.MenuPlan{Plans: []ai.RecipePlan{{DishFormat: "salad"}}})
	require.NoError(t, err)
	require.NoError(t, s.generationStatuses.Start(ctx, p.Hash(), ""))
	list, err := s.listForRegeneration(ctx, p.Hash())
	require.NoError(t, err)
	require.Len(t, list.Plan.Plans, 1)
	require.NoError(t, s.saveRecipeSelection(ctx, "user", p.Hash(), recipeSelection{DismissedHashes: []string{"soup"}}))
	next, err := s.paramsForAction(ctx, p.Hash(), "user", "", list)
	require.NoError(t, err)
	require.Equal(t, []ai.Recipe{recipe}, next.Dismissed)
	card := httptest.NewRecorder()
	s.writePlanCard(ctx, card, p.Hash(), "soup", false)
	require.Equal(t, http.StatusNoContent, card.Code)
	require.Equal(t, "careme:plan-restored", card.Header().Get("HX-Trigger"))
}

func TestNoteOnlyRegenerationKeepsAllMeals(t *testing.T) {
	for name, reviewed := range map[string]int{"pending": 0, "partial": 1, "complete": 3} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			generator := &captureKickgenerationGenerator{shoppingList: &ai.ShoppingList{
				Plan:    &ai.MenuPlan{Plans: []ai.RecipePlan{{DishFormat: "tacos"}}},
				Recipes: []ai.Recipe{{Title: "Tacos"}},
			}}
			s := newTestServer(t, withTestGenerator(generator))
			p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			hash := p.Hash()
			require.NoError(t, s.SaveParams(ctx, p))
			plans := []ai.RecipePlan{{DishFormat: "stew"}, {DishFormat: "soup"}, {DishFormat: "salad"}}
			plan, err := s.saveMenuPlan(ctx, hash, &ai.MenuPlan{ResponseID: "menu", Plans: plans})
			require.NoError(t, err)
			statuses := s.generationStatuses.(*status.Store)
			require.NoError(t, statuses.Start(ctx, hash, ""))
			require.NoError(t, statuses.Plan(ctx, hash, plans))
			var recipes []ai.Recipe
			reviewThrough := func(count int) {
				for i := len(recipes); i < count; i++ {
					r := ai.Recipe{Title: plans[i].DishFormat, PlanHash: plans[i].ComputeHash(), OriginHash: hash}
					require.NoError(t, s.saveRecipe(ctx, r))
					require.NoError(t, statuses.RecipeReady(ctx, hash, i, r.ComputeHash()))
					recipes = append(recipes, r)
				}
			}
			reviewThrough(reviewed)
			if reviewed == len(plans) {
				require.NoError(t, s.SaveShoppingList(ctx, &ai.ShoppingList{Plan: plan, Recipes: recipes}, hash))
			}
			req := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/regenerate?instructions=make+it+vegetarian", nil)
			req.SetPathValue("hash", hash)
			rr := httptest.NewRecorder()
			s.handleRegenerate(rr, req)
			require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
			reviewThrough(len(plans))
			s.Wait()
			next := generator.LastParams()
			require.NotNil(t, next)
			require.Empty(t, next.Saved)
			require.Empty(t, next.Dismissed)
			result, err := s.FromCache(ctx, next.Hash())
			require.NoError(t, err)
			require.Len(t, result.Recipes, 4)
			require.Equal(t, recipes, result.Recipes[1:])
		})
	}
}
