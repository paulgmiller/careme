package recipes

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	utypes "careme/internal/users/types"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/locations"
	"careme/internal/recipes/status"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShoppingProgressReadinessAndCompletion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Test Store"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	hash := p.Hash()
	statuses := s.generationStatuses
	require.NoError(t, statuses.Start(t.Context(), hash, status.InitialMessage))
	poll := func(fragment bool) string {
		req := httptest.NewRequest(http.MethodGet, "/recipes?h="+hash+"&help=Welcome", nil)
		if fragment {
			req.Header.Set("HX-Request", "true")
			req.Header.Set("HX-Target", "shopping-content")
		}
		rr := httptest.NewRecorder()
		s.handleRecipes(rr, req)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		return rr.Body.String()
	}
	body := poll(false)
	assert.NotContains(t, body, `href="/admin/mealplan/`)
	assert.Contains(t, body, "Hide any meals you don’t want. Choose “Try again, chef” to replace them.")
	assert.Contains(t, body, `hx-get="" hx-trigger="every 1s"`)
	assert.Contains(t, body, "animate-spin")
	assert.NotContains(t, body, `id="regenerateForm"`)
	message := "Considering 12 out of 30 ingredients\nCarrots & greens <fresh>"
	require.NoError(t, statuses.Update(t.Context(), hash, message))
	for _, fragment := range []bool{false, true} {
		body = poll(fragment)
		assert.Contains(t, body, "Considering 12 out of 30 ingredients\nCarrots &amp; greens &lt;fresh&gt;")
		assert.Less(t, strings.Index(body, "Considering 12"), strings.Index(body, status.InitialMessage))
		assert.Contains(t, body, "whitespace-pre-line")
	}
	plans := []ai.RecipePlan{
		{GenerationID: "stew", Cuisine: "Italian", DishFormat: "stew", AnchorIngredient: "beans", SideVegetable: "kale"},
		{GenerationID: "tofu", Cuisine: "Thai", DishFormat: "stir-fry", AnchorIngredient: "tofu", SideVegetable: "broccoli", Category: ai.MealCategoryLocal},
	}
	_, err := s.saveMenuPlan(t.Context(), hash, &ai.MenuPlan{Plans: plans})
	require.NoError(t, err)
	require.NoError(t, statuses.Plan(t.Context(), hash, plans))
	body = poll(true)
	assert.NotContains(t, body, "<!doctype html>")
	assert.Equal(t, 1, strings.Count(body, `id="instructions" hx-preserve`))
	assert.Contains(t, body, `hx-post="/recipes/`+hash+`/regenerate"`)
	assert.NotContains(t, body, `id="finalizeButton"`)
	assert.Contains(t, body, `id="shopping-recipe-`+plans[0].GenerationID+`"`)
	assert.Contains(t, body, `id="shopping-recipe-`+plans[1].GenerationID+`"`)
	assert.NotContains(t, body, `/save"`)
	assert.Contains(t, body, "/recipes/"+plans[0].GenerationID+"/hide?h=")
	assert.NotContains(t, body, `href="/recipe/`)

	ready := ai.Recipe{Title: "Thai tofu", GenerationID: plans[1].GenerationID, PlanCategory: plans[1].Category, Properties: ai.RecipeProperties{TotalMinutes: 35}, Ingredients: []ai.Ingredient{{Name: "Tofu"}}, Instructions: []string{"Cook."}, OriginHash: hash}
	draft := ai.Recipe{Title: "Draft beans", OriginHash: hash}
	require.NoError(t, s.saveRecipe(t.Context(), ready))
	require.NoError(t, s.saveRecipe(t.Context(), draft))
	require.NoError(t, statuses.RecipeReady(t.Context(), plans[1].GenerationID, ready.ComputeHash()))
	body = poll(true)
	require.Contains(t, body, "Italian stew")
	require.Contains(t, body, "using beans and kale")
	require.Contains(t, body, ready.Title)
	require.Contains(t, body, "📍")
	assert.Less(t, strings.Index(body, "35 min"), strings.Index(body, "📍"))
	assert.Less(t, strings.Index(body, "Italian stew"), strings.Index(body, ready.Title))
	assert.Contains(t, body, `id="shopping-recipe-`+plans[0].GenerationID+`"`)
	assert.Contains(t, body, `id="shopping-recipe-`+strings.TrimRight(ready.ComputeHash(), "=")+`"`)
	assert.Contains(t, body, "35 min")
	assert.Contains(t, body, `href="/recipe/`+ready.ComputeHash()+`"`)
	assert.NotContains(t, body, `href="/recipe/`+plans[0].GenerationID+`"`)
	assert.NotContains(t, body, `href="/recipe/`+draft.ComputeHash()+`"`)
	assert.Contains(t, body, `id="shopping-recipe-`+strings.TrimRight(ready.ComputeHash(), "=")+`-details" hx-preserve`)
	assert.NotContains(t, body, "hx-sync")
	assert.NotContains(t, body, `/save"`)
	assert.Contains(t, body, `/recipes/tofu/hide?h=`)
	assert.NotContains(t, body, `finalizeButton`)
	assert.NotContains(t, body, `/recipes/`+hash+`/finalize`)

	hidden := menuAction(t, s, hash, "tofu", "hide")
	assert.Contains(t, hidden, "Restore")
	assert.NotContains(t, hidden, "finalizeButton")
	assert.Contains(t, poll(true), "Restore")

	require.NoError(t, statuses.Fail(t.Context(), hash, errors.New("Recipe service unavailable")))
	failedPoll := httptest.NewRequest(http.MethodGet, "/recipes?h="+hash+"&help=Welcome", nil)
	failedPoll.Header.Set("HX-Request", "true")
	failedPoll.Header.Set("HX-Target", "shopping-content")
	failedResponse := httptest.NewRecorder()
	s.handleRecipes(failedResponse, failedPoll)
	require.Equal(t, http.StatusOK, failedResponse.Code)
	assert.Equal(t, failedPoll.URL.RequestURI(), failedResponse.Header().Get("HX-Redirect"))
	assert.Empty(t, failedResponse.Body.String())
	body = poll(false)
	assert.Contains(t, body, `id="spin-page-work"`)
	assert.Contains(t, body, "Recipe service unavailable")
	assert.Contains(t, body, `/recipes/`+hash+`/retry`)
	assert.NotContains(t, body, `help=Welcome`)
	assert.NotContains(t, body, `id="shopping-content"`)

	// Retrying the list preserves independently reviewed meals.
	require.NoError(t, statuses.Start(t.Context(), hash, ""))
	assert.Contains(t, poll(true), `href="/recipe/`+ready.ComputeHash())
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{ready}, Plan: &ai.MenuPlan{Plans: plans[1:]}}, hash))
	body = poll(true)
	assert.NotContains(t, body, "<!doctype html>")
	assert.Contains(t, body, `id="shopping-content"`)
	assert.Contains(t, body, `href="/admin/mealplan/`+hash+`"`)
	assert.NotContains(t, body, `hx-trigger="every 1s"`)
	assert.Contains(t, body, `/recipes/tofu/restore?h=`)
	assert.NotContains(t, body, "Considering 12 out of 30 ingredients")
	assert.NotContains(t, body, `id="shopping-recipe-`+plans[0].GenerationID+`"`)
	assert.Contains(t, body, "Restore")
	restored := menuAction(t, s, hash, "tofu", "restore")
	assert.Contains(t, restored, "📍")
	assert.Contains(t, restored, `/recipes/`+hash+`/finalize`)
	for _, fragment := range []bool{true, false} {
		body = poll(fragment)
		assert.NotContains(t, body, "Recipe added")
		assert.Contains(t, body, "📍")
		assert.NotContains(t, body, `"category":`)
	}
	s.Wait()
}

func TestShoppingProgressKeepsSavedAndPendingRecipesDuringReplacement(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	saved := ai.Recipe{GenerationID: "saved", Title: "Already added", CookTime: "25 min", Instructions: []string{"Cook."}}
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
	p.Saved = []ai.Recipe{saved}
	p.Pending = []ai.RecipePlan{{GenerationID: "soup", DishFormat: "Soup"}, {GenerationID: "fish", DishFormat: "Fish"}}
	require.NoError(t, s.generationStatuses.Start(t.Context(), "original", ""))
	require.NoError(t, s.generationStatuses.Plan(t.Context(), "original", p.Pending))
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.generationStatuses.Start(t.Context(), p.Hash(), ""))
	rr := httptest.NewRecorder()
	s.handleRecipes(rr, httptest.NewRequest(http.MethodGet, "/recipes?h="+p.Hash(), nil))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), saved.Title)
	assert.Contains(t, rr.Body.String(), "/recipes/soup/hide")
	assert.Contains(t, rr.Body.String(), "/recipes/fish/hide")
	assert.NotContains(t, rr.Body.String(), `id="regenerateForm"`)

	menu, err := s.saveMenuPlan(t.Context(), p.Hash(), &ai.MenuPlan{Plans: append([]ai.RecipePlan{{GenerationID: "beans", Cuisine: "French", AnchorIngredient: "beans"}}, p.Pending...)})
	require.NoError(t, err)
	require.NoError(t, s.generationStatuses.Plan(t.Context(), p.Hash(), menu.Plans))
	req := httptest.NewRequest(http.MethodGet, "/recipes?h="+p.Hash(), nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "shopping-content")
	rr = httptest.NewRecorder()
	s.handleRecipes(rr, req)
	assert.Contains(t, rr.Body.String(), `id="regenerateForm"`)
	for _, id := range []string{"beans", "soup", "fish"} {
		assert.Equal(t, 1, strings.Count(rr.Body.String(), "/recipes/"+id+"/hide"))
	}
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), saved.Title)
	assert.Contains(t, rr.Body.String(), "25 min")
	assert.NotContains(t, rr.Body.String(), "Meal category")
	assert.Contains(t, rr.Body.String(), `href="/recipe/`+saved.ComputeHash()+`"`)
	assert.Contains(t, rr.Body.String(), `/recipes/saved/hide`)
	assert.NotContains(t, rr.Body.String(), "Recipe added")
	assert.NotContains(t, rr.Body.String(), `/recipes/`+p.Hash()+`/finalize`)
	_, err = s.FromCache(t.Context(), p.Hash())
	require.ErrorIs(t, err, cache.ErrNotFound)
}

func TestAddingRecipeAfterGenerationCompletionPreservesProfile(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	user := &utypes.User{ID: "progress-user", Email: []string{"progress@example.com"}, ShoppingDay: "Saturday"}
	require.NoError(t, s.storage.Update(user))
	location := &locations.Location{ID: "70000123", Name: "Store"}
	recipe := ai.Recipe{Title: "Ready dinner"}
	require.NoError(t, s.recordShoppingListForUser(user.ID, "complete-list", location))
	// A save request loads the current profile after generation completes.
	user, err := s.storage.GetByID(user.ID)
	require.NoError(t, err)
	require.NoError(t, s.storage.SetRecipeSaved(user, userRecipe(recipe), true /* saved */))
	got, err := s.storage.GetByID(user.ID)
	require.NoError(t, err)
	require.Len(t, got.ShoppingLists, 1)
	require.Len(t, got.LastRecipes, 1)
	assert.Equal(t, "complete-list", got.ShoppingLists[0].Hash)
	assert.Equal(t, recipe.ComputeHash(), got.LastRecipes[0].Hash)
	assert.Equal(t, user.Email, got.Email)
	assert.Equal(t, "Saturday", got.ShoppingDay)
}

func TestShoppingRecipeDOMIDsExcludeHashPadding(t *testing.T) {
	t.Parallel()
	recipe := ai.Recipe{Title: "Padded hash recipe", Instructions: []string{"Cook."}}
	hash := recipe.ComputeHash()
	require.True(t, strings.HasSuffix(hash, "=="), "regression requires a padded hash")
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
	rr := httptest.NewRecorder()
	formatShoppingListHTMLForTest(t.Context(), p, ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, true, hiddenMeals{}, rr)
	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	assert.Contains(t, body, `id="shopping-recipe-`+strings.TrimRight(hash, "=")+`"`)
	assert.NotContains(t, body, `id="shopping-recipe-`+hash+`"`)
	assert.Contains(t, body, `href="/recipe/`+hash+`"`, "recipe identity must retain padding")
	// Recipes from older lists still open and build, but have no generation ID for Hide.
	assert.NotContains(t, body, `/hide?h=`)
	assert.NotContains(t, body, `/restore?h=`)
	assert.Contains(t, body, `/finalize"`)
}

func TestShoppingProgressPreservesMenuOrder(t *testing.T) {
	t.Parallel()
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
	first := ai.Recipe{Title: "First ready recipe"}
	last := ai.Recipe{Title: "Last ready recipe"}
	saved := ai.Recipe{Title: "Previously saved recipe"}
	p.Saved = []ai.Recipe{saved}
	// The stub list contains only saved recipes; meals supply generated cards.
	list := ai.ShoppingList{Recipes: []ai.Recipe{saved}}
	finished := map[string]ai.Recipe{
		first.ComputeHash(): first,
		last.ComputeHash():  last,
	}
	progress := shoppingProgress{
		Finished:   finished,
		Generating: true,
		Fragment:   true,
		Meals: []status.RecipeProgress{
			{RecipeHash: first.ComputeHash()},
			{Plan: ai.RecipePlan{Cuisine: "Thai", DishFormat: "stir-fry", AnchorIngredient: "tofu", SideVegetable: "broccoli"}},
			{RecipeHash: last.ComputeHash()},
		},
	}
	rr := httptest.NewRecorder()
	writeShoppingListPage(t.Context(), rr, shoppingListViewInput{
		params:              p,
		list:                list,
		wineRecommendations: map[string]*ai.WineSelection{},
		recipeImages:        map[string]bool{},
		currentUser:         &utypes.User{ID: "test-user"},
		hash:                p.Hash(),
		helpMessage:         "",
		pendingInstructions: "",
		progress:            progress,
	})
	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	assert.Contains(t, body, "using tofu and broccoli")
	titles := []string{first.Title, "Thai stir-fry", last.Title, saved.Title}
	for _, title := range titles {
		require.Contains(t, body, title)
	}
	for i := 1; i < len(titles); i++ {
		assert.Less(t, strings.Index(body, titles[i-1]), strings.Index(body, titles[i]))
	}
	assert.NotContains(t, body, `href="/recipe/`+progress.Meals[1].Plan.GenerationID+`"`)
	assert.NotContains(t, body, "Recipe added")
}

func TestShoppingProgressCategories(t *testing.T) {
	t.Parallel()
	p := DefaultParams(&locations.Location{Name: "Test Store"}, time.Now())
	progress := shoppingProgress{Generating: true, Fragment: true, StatusMessage: "Preparing your recipes"}
	for _, category := range []ai.MealCategory{ai.MealCategoryHealthy, ai.MealCategoryFancy, ai.MealCategoryLocal, ai.MealCategoryDifferent, ""} {
		progress.Meals = append(progress.Meals, status.RecipeProgress{Plan: ai.RecipePlan{Category: category}})
	}
	rr := httptest.NewRecorder()
	writeShoppingListPage(t.Context(), rr, shoppingListViewInput{params: p, progress: progress})
	require.Equal(t, http.StatusOK, rr.Code)
	cards := strings.Split(rr.Body.String(), "<article ")[1:]
	require.Len(t, cards, 5)
	for i, emoji := range []string{"🥗", "🎩", "📍", "🧭"} {
		assert.Contains(t, cards[i], emoji)
		assert.Contains(t, strings.ToLower(cards[i]), string(progress.Meals[i].Plan.Category))
	}
	assert.NotContains(t, cards[4], "Meal category")
	assert.NotContains(t, cards[4], `aria-label="Recipe details"`)
	assert.NotContains(t, rr.Body.String(), "Total time")
}

func TestFinalizedRecipesKeepTheirOwnCategories(t *testing.T) {
	t.Parallel()
	list := ai.ShoppingList{
		Recipes: []ai.Recipe{{Title: "Saved stew", OriginHash: "original", PlanCategory: ai.MealCategoryHealthy, Instructions: []string{"Simmer."}}},
		Plan:    &ai.MenuPlan{Plans: []ai.RecipePlan{{Category: ai.MealCategoryLocal}}},
	}
	views, err := shoppingRecipeViews(shoppingListViewInput{list: list, hash: "finalized"})
	require.NoError(t, err)
	require.Len(t, views, 1)
	assert.Contains(t, views[0].Badges, recipeBadge{"Meal category", "🥗", "Healthy"})
}

func TestHandleRegenerateRejectsUnknownDismissal(t *testing.T) {
	soup := ai.Recipe{Title: "Soup", GenerationID: "soup"}
	for _, tc := range []struct {
		name   string
		hidden hiddenMeals
	}{
		{"only unknown", hiddenMeals{"unknown": true}},
		{"mixed", hiddenMeals{soup.GenerationID: true, "unknown": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			generator := &captureKickgenerationGenerator{}
			s := newTestServer(t, withTestGenerator(generator))
			p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			hash := p.Hash()
			require.NoError(t, s.SaveParams(ctx, p))
			list := &ai.ShoppingList{Recipes: []ai.Recipe{soup, {Title: "Salad"}}, Plan: &ai.MenuPlan{ResponseID: "menu"}}
			require.NoError(t, s.SaveShoppingList(ctx, list, hash))
			require.NoError(t, s.saveHiddenMeals(ctx, "mock-clerk-user-id", hash, tc.hidden))

			req := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/regenerate", nil)
			req.SetPathValue("hash", hash)
			rr := httptest.NewRecorder()
			s.handleRegenerate(rr, req)
			s.Wait()
			assert.Equal(t, http.StatusInternalServerError, rr.Code)
			assert.Nil(t, generator.LastParams())
		})
	}
}

func TestParamsForActionReportsAllUnresolvedDismissals(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	require.NoError(t, s.SaveParams(ctx, p))
	list := &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Soup", GenerationID: "soup"}}}
	hidden := hiddenMeals{"soup": true, "pasta": true, "curry": true}
	require.NoError(t, s.saveHiddenMeals(ctx, "user", p.Hash(), hidden))

	_, err := s.paramsForAction(ctx, p.Hash(), "user", "", list, nil)
	require.EqualError(t, err, `cannot resolve hidden meals for shopping list "`+p.Hash()+`": curry, pasta`)
}

func TestPlanDismissalSurvivesCompletion(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	require.NoError(t, s.SaveParams(ctx, p))
	meal := ai.RecipePlan{GenerationID: "soup", Cuisine: "Thai", DishFormat: "soup", AnchorIngredient: "tofu", SideVegetable: "broccoli"}
	recipe := ai.Recipe{Title: "Final soup", GenerationID: meal.GenerationID}
	list := ai.ShoppingList{Recipes: []ai.Recipe{recipe}, Plan: &ai.MenuPlan{Plans: []ai.RecipePlan{meal}}}
	hiddenIDs := hiddenMeals{meal.GenerationID: true}
	require.NoError(t, s.saveHiddenMeals(ctx, "user", p.Hash(), hiddenIDs))
	require.NoError(t, s.SaveShoppingList(ctx, &list, p.Hash()))
	views, err := shoppingRecipeViews(shoppingListViewInput{list: list, hiddenIDs: hiddenIDs})
	require.NoError(t, err)
	require.True(t, views[0].Dismissed)
	require.False(t, views[0].Pending)
	require.Equal(t, meal.GenerationID, views[0].GenerationID)
	next, err := s.paramsForAction(ctx, p.Hash(), "user", "", &list, nil)
	require.NoError(t, err)
	require.Len(t, next.Dismissed, 1)
	assert.Equal(t, recipe, next.Dismissed[0])
	assert.Empty(t, next.Saved)
}

func menuAction(t *testing.T, s *server, hash, id, action string) string {
	t.Helper()
	mux := http.NewServeMux()
	s.registerSelectionRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/recipes/"+id+"/"+action+"?h="+hash, nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "shopping-content")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	body := rr.Body.String()
	require.Contains(t, body, `id="shopping-content"`)
	require.NotContains(t, body, "<!doctype html>")
	return body
}

func TestRestorePlannedRecipeRequiresSession(t *testing.T) {
	s := newTestServer(t, withTestClerk(noSessionAuth{}))
	mux := http.NewServeMux()
	s.registerSelectionRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/recipes/plan/restore?h=list", nil)
	req.Header.Set("HX-Request", "true")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	require.Equal(t, http.StatusUnauthorized, rr.Code)
	require.Equal(t, signInPath("/recipes?h=list"), rr.Header().Get("HX-Redirect"))
}

func TestHidePlannedMeal(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	hash := p.Hash()
	require.NoError(t, s.SaveParams(ctx, p))
	meal := ai.RecipePlan{GenerationID: "soup", Cuisine: "Thai", DishFormat: "soup"}
	plan, err := s.saveMenuPlan(ctx, hash, &ai.MenuPlan{Plans: []ai.RecipePlan{meal, {GenerationID: "salad", DishFormat: "salad"}}})
	require.NoError(t, err)
	statuses := s.generationStatuses
	require.NoError(t, statuses.Start(ctx, hash, ""))
	require.NoError(t, statuses.Plan(ctx, hash, plan.Plans))
	hidden := menuAction(t, s, hash, "soup", "hide")
	assert.Contains(t, hidden, "Thai soup")
	assert.Contains(t, hidden, "/recipes/soup/restore?h=")
	assert.NotContains(t, hidden, `href="/recipe/`)
	menuAction(t, s, hash, "salad", "hide")
	preview := menuAction(t, s, hash, "soup", "restore")
	assert.Contains(t, preview, "/recipes/soup/hide?h=")
	assert.Contains(t, preview, "/recipes/salad/restore?h=")
	menuAction(t, s, hash, "soup", "hide")
	soup := ai.Recipe{Title: "Soup", GenerationID: meal.GenerationID}
	require.NoError(t, s.SaveShoppingList(ctx, &ai.ShoppingList{Recipes: []ai.Recipe{soup, {Title: "Salad", GenerationID: "salad"}}, Plan: plan}, hash))
	restored := menuAction(t, s, hash, "soup", "restore")
	assert.Contains(t, restored, `href="/recipe/`+soup.ComputeHash())
	assert.NotContains(t, restored, `hx-trigger="every 1s"`)
	hiddenIDs, err := s.loadHiddenMeals(ctx, "mock-clerk-user-id", hash)
	require.NoError(t, err)
	assert.Equal(t, hiddenMeals{"salad": true}, hiddenIDs)
	user, err := s.storage.GetByID("mock-clerk-user-id")
	require.NoError(t, err)
	assert.Empty(t, user.LastRecipes)
	assert.Empty(t, user.DismissedRecipes)
}

func TestRegenerateFromSavedPlan(t *testing.T) {
	ctx := t.Context()
	generator := &captureKickgenerationGenerator{}
	s := newTestServer(t, withTestGenerator(generator))
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	hash := p.Hash()
	require.NoError(t, s.SaveParams(ctx, p))
	meal := ai.RecipePlan{GenerationID: "soup", DishFormat: "soup"}
	plans := []ai.RecipePlan{meal, {GenerationID: "pasta", DishFormat: "pasta"}}
	_, err := s.saveMenuPlan(ctx, hash, &ai.MenuPlan{ResponseID: "menu", PromptCacheKey: "key", Plans: plans})
	require.NoError(t, err)
	progress := s.generationStatuses
	require.NoError(t, progress.Start(ctx, hash, ""))
	require.NoError(t, progress.Plan(ctx, hash, plans))
	require.NoError(t, progress.RecipeDraft(ctx, "pasta", "draft"))
	require.NoError(t, progress.RecipeFailed(ctx, "soup", errors.New("hidden meal failed")))
	require.NoError(t, s.saveHiddenMeals(ctx, "mock-clerk-user-id", hash, hiddenMeals{meal.GenerationID: true}))
	req := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/regenerate?instructions=vegetarian", nil)
	req.SetPathValue("hash", hash)
	rr := httptest.NewRecorder()
	s.handleRegenerate(rr, req)
	require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
	// Hide the replacement too while the original pasta is still being reviewed.
	nextURL, err := rr.Result().Location()
	require.NoError(t, err)
	first := nextURL.Query().Get("h")
	nextParams, err := s.ParamsFromCache(ctx, first)
	require.NoError(t, err)
	require.Equal(t, plans[1:], nextParams.Pending)
	assert.Empty(t, nextParams.Saved)
	assert.Equal(t, ai.ResponseRef{ID: "menu", PromptCacheKey: "key"}, nextParams.previousMenuPlanResponse())
	assert.Equal(t, []string{"vegetarian", "Passed on soup"}, regenerateInstructions(nextParams))
	replacement := []ai.RecipePlan{{GenerationID: "rice", DishFormat: "rice"}}
	require.NoError(t, progress.Plan(ctx, first, replacement))
	_, err = s.saveMenuPlan(ctx, first, &ai.MenuPlan{ResponseID: "second", Plans: append(replacement, nextParams.Pending...)})
	require.NoError(t, err)
	require.NoError(t, s.saveHiddenMeals(ctx, "mock-clerk-user-id", first, hiddenMeals{"rice": true}))
	req = httptest.NewRequest(http.MethodPost, "/recipes/"+first+"/regenerate?instructions=vegetarian", nil)
	req.SetPathValue("hash", first)
	rr = httptest.NewRecorder()
	s.handleRegenerate(rr, req)
	require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
	secondURL, err := rr.Result().Location()
	require.NoError(t, err)
	second := secondURL.Query().Get("h")
	require.NotEqual(t, first, second)
	next, err := s.ParamsFromCache(ctx, second)
	require.NoError(t, err)
	require.Equal(t, plans[1:], next.Pending)
	assert.Equal(t, []string{"vegetarian", "Passed on rice"}, regenerateInstructions(next))
	pasta := ai.Recipe{Title: "Reviewed pasta", GenerationID: "pasta", OriginHash: hash}
	require.NoError(t, s.saveRecipe(ctx, pasta))
	require.NoError(t, progress.RecipeReady(ctx, "pasta", pasta.ComputeHash()))
	s.Wait()
	for _, id := range []string{first, second} {
		list, err := s.FromCache(ctx, id)
		require.NoError(t, err)
		require.Equal(t, []ai.Recipe{pasta}, list.Recipes)
	}
	user, err := s.storage.GetByID("mock-clerk-user-id")
	require.NoError(t, err)
	require.Len(t, user.DismissedRecipes, 2)
	assert.Empty(t, user.LastRecipes)
}

func TestPendingFailurePreventsPartialList(t *testing.T) {
	ctx := t.Context()
	s := newTestServer(t, withTestGenerator(&captureKickgenerationGenerator{}))
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	p.Pending = []ai.RecipePlan{{GenerationID: "soup"}}
	require.NoError(t, s.generationStatuses.RecipeFailed(ctx, "soup", errors.New("review failed")))
	require.NoError(t, s.kickgeneration(ctx, p, guestUser.ID))
	s.Wait()
	progress, err := s.generationStatuses.Load(ctx, p.Hash())
	require.NoError(t, err)
	assert.Contains(t, progress.Failed, "meal soup failed: review failed")
	_, err = s.FromCache(ctx, p.Hash())
	require.ErrorIs(t, err, cache.ErrNotFound)
}

func TestRegenerationAppendsFailedMealWithoutRequestingAnotherReplacement(t *testing.T) {
	ctx := t.Context()
	s := newTestServer(t)
	client := &sequenceAIClient{
		menuPlanResponses: []*ai.MenuPlan{{ResponseID: "next", Plans: []ai.RecipePlan{{AnchorIngredient: "Tofu"}}}},
		plannedRecipes:    []ai.Recipe{{Title: "Tofu"}, {Title: "Soup"}},
	}
	s.generator = newTestGenerator(t, client, nil, fixedStaplesService{}, s.generationStatuses, s.recipeio)
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	hash := p.Hash()
	require.NoError(t, s.SaveParams(ctx, p))
	soup := ai.RecipePlan{GenerationID: "old", AnchorIngredient: "Soup", DishFormat: "soup"}
	plans := []ai.RecipePlan{soup, {GenerationID: "hidden", DishFormat: "salmon"}}
	_, err := s.saveMenuPlan(ctx, hash, &ai.MenuPlan{ResponseID: "previous", Plans: plans})
	require.NoError(t, err)
	require.NoError(t, s.generationStatuses.Start(ctx, hash, ""))
	require.NoError(t, s.generationStatuses.Plan(ctx, hash, plans))
	for _, plan := range plans {
		require.NoError(t, s.generationStatuses.RecipeFailed(ctx, plan.GenerationID, errors.New("review failed")))
	}
	require.NoError(t, s.saveHiddenMeals(ctx, "mock-clerk-user-id", hash, hiddenMeals{"hidden": true}))

	req := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/regenerate", nil)
	req.SetPathValue("hash", hash)
	rr := httptest.NewRecorder()
	s.handleRegenerate(rr, req)
	s.Wait()
	require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
	target, err := rr.Result().Location()
	require.NoError(t, err)
	next := target.Query().Get("h")
	list, err := s.FromCache(ctx, next)
	require.NoError(t, err)
	assert.Equal(t, []int{1}, client.menuPlanCounts)
	assert.Equal(t, []string{"Passed on salmon"}, client.menuPlanInstructions[0])
	require.Len(t, list.Recipes, 2)
	assert.Equal(t, "Tofu", list.Recipes[0].Title)
	assert.Equal(t, "Soup", list.Recipes[1].Title)
	menu, err := s.menuPlanFromCache(ctx, next)
	require.NoError(t, err)
	require.Len(t, menu.Plans, 2)
	restarted := menu.Plans[1]
	require.NotEmpty(t, restarted.GenerationID)
	require.NotEqual(t, soup.GenerationID, restarted.GenerationID)
	assert.Equal(t, restarted.GenerationID, list.Recipes[1].GenerationID)
	soup.GenerationID = restarted.GenerationID
	assert.Equal(t, soup, restarted)
	_, err = s.generationStatuses.WaitOnGeneration(ctx, "old")
	require.ErrorContains(t, err, "review failed")
}

func TestRetryFailedListReplansAndRestartsFailedPendingMeal(t *testing.T) {
	ctx := t.Context()
	s := newTestServer(t)
	client := &sequenceAIClient{
		menuPlanResponses: []*ai.MenuPlan{
			{ResponseID: "first", Plans: []ai.RecipePlan{{AnchorIngredient: "Chili"}}},
			{ResponseID: "retry", Plans: []ai.RecipePlan{{AnchorIngredient: "Curry"}}},
		},
		plannedRecipes: []ai.Recipe{{Title: "Chili"}, {Title: "Curry"}, {Title: "Soup"}, {Title: "Pasta"}},
	}
	s.generator = newTestGenerator(t, client, nil, fixedStaplesService{}, s.generationStatuses, s.recipeio)
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
	p.PreviousMenuPlanResponseID = "original"
	p.Dismissed = []ai.Recipe{{Title: "Fish"}}
	p.Pending = []ai.RecipePlan{{GenerationID: "first-pasta", AnchorIngredient: "Pasta"}, {GenerationID: "soup", AnchorIngredient: "Soup"}, {GenerationID: "salad", AnchorIngredient: "Salad"}}
	hash := p.Hash()
	require.NoError(t, s.SaveParams(ctx, p))
	require.NoError(t, s.generationStatuses.Start(ctx, "original", ""))
	require.NoError(t, s.generationStatuses.Plan(ctx, "original", p.Pending))
	salad := ai.Recipe{Title: "Salad", GenerationID: "salad"}
	require.NoError(t, s.saveRecipe(ctx, salad))
	require.NoError(t, s.generationStatuses.RecipeReady(ctx, "salad", salad.ComputeHash()))
	require.NoError(t, s.generationStatuses.RecipeFailed(ctx, "first-pasta", errors.New("first failure")))
	require.NoError(t, s.kickgeneration(ctx, p, guestUser.ID))
	// Soup fails after the first combined plan was published.
	var first *ai.MenuPlan
	require.Eventually(t, func() bool {
		var err error
		first, err = s.menuPlanFromCache(ctx, hash)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	require.Len(t, first.Plans, 4)
	require.NotEqual(t, "first-pasta", first.Plans[1].GenerationID)
	require.Equal(t, "soup", first.Plans[2].GenerationID)
	// Chili will be replaced on retry, but the carried salad keeps its ID.
	menuAction(t, s, hash, first.Plans[0].GenerationID, "hide")
	menuAction(t, s, hash, "salad", "hide")
	require.NoError(t, s.generationStatuses.RecipeFailed(ctx, "soup", errors.New("review failed")))
	s.Wait()
	failed, err := s.generationStatuses.Load(ctx, hash)
	require.NoError(t, err)
	require.Contains(t, failed.Failed, "review failed")

	req := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/retry", nil)
	req.SetPathValue("hash", hash)
	rr := httptest.NewRecorder()
	s.handleRetryGeneration(rr, req)
	s.Wait()
	require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
	target, err := rr.Result().Location()
	require.NoError(t, err)
	next := target.Query().Get("h")
	require.Equal(t, hash, next)
	list, err := s.FromCache(ctx, next)
	require.NoError(t, err)
	require.Len(t, list.Recipes, 4)
	assert.Equal(t, "Curry", list.Recipes[0].Title)
	assert.Equal(t, "Pasta", list.Recipes[1].Title)
	assert.NotEqual(t, first.Plans[1].GenerationID, list.Recipes[1].GenerationID)
	assert.Equal(t, "Soup", list.Recipes[2].Title)
	assert.NotEqual(t, "soup", list.Recipes[2].GenerationID)
	assert.Equal(t, salad, list.Recipes[3])
	assert.Equal(t, []int{1, 1}, client.menuPlanCounts)
	assert.Equal(t, []string{"original", "original"}, client.menuPlanResponseIDs)
	original, err := s.ParamsFromCache(ctx, hash)
	require.NoError(t, err)
	assert.Equal(t, p.Pending, original.Pending)
	assert.Equal(t, hash, original.Hash())
	menu, err := s.menuPlanFromCache(ctx, hash)
	require.NoError(t, err)
	assert.Equal(t, "retry", menu.ResponseID)
	assert.Equal(t, list.Plan, menu)
	assert.Len(t, client.generateInstructions, 5)
	selection, err := s.paramsForAction(ctx, hash, "mock-clerk-user-id", "", list, nil)
	require.NoError(t, err)
	assert.Equal(t, []ai.Recipe{salad}, selection.Dismissed)
	assert.Equal(t, list.Recipes[:3], selection.Saved)

	build := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/finalize", nil)
	build.Header.Set("HX-Request", "true")
	build.SetPathValue("hash", hash)
	rr = httptest.NewRecorder()
	s.handleFinalize(rr, build)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.NotEmpty(t, rr.Header().Get("HX-Redirect"))

	// A late retry cannot replace a completed menu or shopping list.
	rr = httptest.NewRecorder()
	s.handleRetryGeneration(rr, req)
	s.Wait()
	require.Equal(t, http.StatusSeeOther, rr.Code)
	completed, err := s.FromCache(ctx, hash)
	require.NoError(t, err)
	assert.Equal(t, list, completed)
	assert.Len(t, client.menuPlanCounts, 2)
}
