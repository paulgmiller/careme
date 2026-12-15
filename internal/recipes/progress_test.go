package recipes

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	statuses := s.generationStatuses.(*status.Store)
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
	assert.NotContains(t, body, `id="regenerateForm"`)
	assert.NotContains(t, body, `href="/admin/mealplan/`)
	assert.Contains(t, body, "Your meals are taking shape. You can add finished recipes as they arrive.")
	assert.Contains(t, body, `hx-get="" hx-trigger="every 1s"`)
	assert.Contains(t, body, "animate-spin")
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
	assert.Contains(t, body, `id="shopping-recipe-`+plans[0].GenerationID+`"`)
	assert.Contains(t, body, `id="shopping-recipe-`+plans[1].GenerationID+`"`)
	assert.Contains(t, body, `hx-post="/recipes/`+hash+`/regenerate"`)
	assert.Equal(t, 1, strings.Count(body, `name="instructions"`))
	assert.Contains(t, body, `id="instructions" hx-preserve`)
	assert.NotContains(t, body, `/save"`)
	assert.Contains(t, body, "/recipe/"+plans[0].GenerationID+"/dismiss?pending")
	assert.NotContains(t, body, `href="/recipe/`)

	ready := ai.Recipe{Title: "Thai tofu", PlanCategory: plans[1].Category, Properties: ai.RecipeProperties{TotalMinutes: 35}, Ingredients: []ai.Ingredient{{Name: "Tofu"}}, Instructions: []string{"Cook."}, OriginHash: hash}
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
	assert.Contains(t, body, `/recipe/`+ready.ComputeHash()+`/save`)
	assert.Contains(t, body, `/recipe/`+ready.ComputeHash()+`/dismiss`)
	assert.NotContains(t, body, `/recipe/`+plans[0].GenerationID+`/save`)
	assert.NotContains(t, body, `/recipe/`+draft.ComputeHash()+`/save`)
	assert.NotContains(t, body, `finalizeButton`)
	assert.NotContains(t, body, `/recipes/`+hash+`/finalize`)

	save := func(recipeHash string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/save", strings.NewReader(url.Values{"h": {hash}}.Encode()))
		req.SetPathValue("hash", recipeHash)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		s.handleSaveRecipe(rr, req)
		return rr
	}
	accepted := save(ready.ComputeHash())
	require.Equal(t, http.StatusOK, accepted.Code, accepted.Body.String())
	assert.Contains(t, accepted.Body.String(), "📍")
	assert.Contains(t, accepted.Body.String(), `/recipes/`+hash+`/finalize`)
	assert.Contains(t, poll(true), "Recipe added")
	dismiss := httptest.NewRequest(http.MethodPost, "/recipe/"+ready.ComputeHash()+"/dismiss", strings.NewReader(url.Values{"h": {hash}}.Encode()))
	dismiss.SetPathValue("hash", ready.ComputeHash())
	dismiss.Header.Set("HX-Request", "true")
	dismiss.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hidden := httptest.NewRecorder()
	s.handleDismissRecipe(hidden, dismiss)
	require.Equal(t, http.StatusOK, hidden.Code, hidden.Body.String())
	assert.Contains(t, hidden.Body.String(), "Restore")
	assert.NotContains(t, hidden.Body.String(), `/recipes/`+hash+`/finalize`)

	selection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", hash)
	require.NoError(t, err)
	assert.Empty(t, selection.SavedHashes)
	assert.Equal(t, []string{ready.ComputeHash()}, selection.DismissedHashes)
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
	selection, err = s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", hash)
	require.NoError(t, err)
	assert.Empty(t, selection.SavedHashes)
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{ready}, Plan: &ai.MenuPlan{Plans: plans[1:]}}, hash))
	body = poll(true)
	assert.NotContains(t, body, "<!doctype html>")
	assert.Contains(t, body, `id="shopping-content"`)
	assert.Contains(t, body, `href="/admin/mealplan/`+hash+`"`)
	assert.NotContains(t, body, `hx-trigger="every 1s"`)
	assert.Contains(t, body, `hx-get="" hx-trigger="careme:plan-restored from:body"`)
	assert.NotContains(t, body, "Considering 12 out of 30 ingredients")
	assert.NotContains(t, body, `id="shopping-recipe-`+plans[0].GenerationID+`"`)
	assert.Contains(t, body, `/recipe/`+ready.ComputeHash()+`/save`)
	assert.Contains(t, body, "Restore")
	accepted = save(ready.ComputeHash())
	require.Equal(t, http.StatusOK, accepted.Code, accepted.Body.String())
	assert.Contains(t, accepted.Body.String(), "📍")
	assert.Contains(t, accepted.Body.String(), `/recipes/`+hash+`/finalize`)
	assert.Contains(t, poll(true), `/recipe/`+ready.ComputeHash()+`/dismiss`)
	for _, fragment := range []bool{true, false} {
		body = poll(fragment)
		assert.Contains(t, body, "Recipe added")
		assert.Contains(t, body, "📍")
		assert.NotContains(t, body, `"category":`)
	}
	s.Wait()
}

func TestShoppingProgressKeepsSavedRecipesDuringReplacement(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	saved := ai.Recipe{Title: "Already added", CookTime: "25 min", Instructions: []string{"Cook."}}
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
	p.Saved = []ai.Recipe{saved}
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.generationStatuses.Start(t.Context(), p.Hash(), ""))
	menu, err := s.saveMenuPlan(t.Context(), p.Hash(), &ai.MenuPlan{Plans: []ai.RecipePlan{{GenerationID: "beans", Cuisine: "French", AnchorIngredient: "beans"}}})
	require.NoError(t, err)
	require.NoError(t, s.generationStatuses.(*status.Store).Plan(t.Context(), p.Hash(), menu.Plans))
	rr := httptest.NewRecorder()
	s.handleRecipes(rr, httptest.NewRequest(http.MethodGet, "/recipes?h="+p.Hash(), nil))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), saved.Title)
	assert.Contains(t, rr.Body.String(), "25 min")
	assert.NotContains(t, rr.Body.String(), "Meal category")
	assert.Contains(t, rr.Body.String(), `href="/recipe/`+saved.ComputeHash()+`"`)
	assert.Contains(t, rr.Body.String(), `/recipe/`+saved.ComputeHash()+`/dismiss`)
	assert.Contains(t, rr.Body.String(), "Recipe added")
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
	formatShoppingListHTMLForTest(t.Context(), p, ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, true, recipeSelection{}, rr)
	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	assert.Contains(t, body, `id="shopping-recipe-`+strings.TrimRight(hash, "=")+`"`)
	assert.NotContains(t, body, `id="shopping-recipe-`+hash+`"`)
	assert.Contains(t, body, `/recipe/`+hash+`/save`, "recipe identity must retain padding")
	assert.Contains(t, body, `/recipe/`+hash+`/dismiss`)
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
		selection:           selectionFromSaved(p.Saved),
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
	assert.Contains(t, body, "Recipe added")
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
	soup := ai.Recipe{Title: "Soup"}
	for _, tc := range []struct {
		name   string
		hashes []string
	}{
		{"only unknown", []string{"unknown"}},
		{"mixed", []string{soup.ComputeHash(), "unknown"}},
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
			require.NoError(t, s.saveRecipeSelection(ctx, "mock-clerk-user-id", hash, recipeSelection{DismissedHashes: tc.hashes}))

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

func TestPlanDismissalSurvivesCompletion(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	require.NoError(t, s.SaveParams(ctx, p))
	meal := ai.RecipePlan{GenerationID: "soup", Cuisine: "Thai", DishFormat: "soup", AnchorIngredient: "tofu", SideVegetable: "broccoli"}
	recipe := ai.Recipe{Title: "Final soup", GenerationID: meal.GenerationID}
	list := ai.ShoppingList{Recipes: []ai.Recipe{recipe}, Plan: &ai.MenuPlan{Plans: []ai.RecipePlan{meal}}}
	selection := recipeSelection{DismissedHashes: []string{meal.GenerationID}}
	require.NoError(t, s.saveRecipeSelection(ctx, "user", p.Hash(), selection))
	require.NoError(t, s.SaveShoppingList(ctx, &list, p.Hash()))
	views, err := shoppingRecipeViews(shoppingListViewInput{list: list, selection: selection})
	require.NoError(t, err)
	require.True(t, views[0].Dismissed)
	require.True(t, views[0].Pending)
	require.Equal(t, meal.GenerationID, views[0].Hash)
	next, err := s.paramsForAction(ctx, p.Hash(), "user", "", &list)
	require.NoError(t, err)
	require.Len(t, next.Dismissed, 1)
	assert.Equal(t, "Thai soup", next.Dismissed[0].Title)
	assert.Equal(t, "using tofu and broccoli", next.Dismissed[0].Description)
}

func TestRestorePlannedRecipeRequiresSession(t *testing.T) {
	s := newTestServer(t, withTestClerk(noSessionAuth{}))
	mux := http.NewServeMux()
	s.registerSelectionRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/recipe/plan/save?pending&h=list", nil)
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
	statuses := s.generationStatuses.(*status.Store)
	require.NoError(t, statuses.Start(ctx, hash, ""))
	require.NoError(t, statuses.Plan(ctx, hash, plan.Plans))
	mux := http.NewServeMux()
	s.registerSelectionRoutes(mux)
	post := func(id, action string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/recipe/"+id+"/"+action, strings.NewReader(url.Values{"h": {hash}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr
	}
	require.Equal(t, http.StatusNoContent, post("unknown", "dismiss?pending").Code)
	require.Equal(t, http.StatusNoContent, post("unknown", "save?pending").Code)
	rr := post(meal.GenerationID, "dismiss?pending")
	assert.Contains(t, rr.Body.String(), "Thai soup")
	assert.NotContains(t, rr.Body.String(), "salad")
	assert.NotContains(t, rr.Body.String(), `id="shopping-content"`)
	assert.NotContains(t, rr.Body.String(), `href="/recipe/`)
	assert.Contains(t, rr.Body.String(), "/recipe/"+meal.GenerationID+"/save?pending")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.NotContains(t, rr.Body.String(), `/save"`)
	selection, err := s.loadRecipeSelection(ctx, "mock-clerk-user-id", hash)
	require.NoError(t, err)
	assert.Equal(t, []string{meal.GenerationID}, selection.DismissedHashes)
	assert.Empty(t, selection.SavedHashes)

	saladHash := plan.Plans[1].GenerationID
	require.Equal(t, http.StatusOK, post(saladHash, "dismiss?pending").Code)
	restore := func() string {
		rr := post(meal.GenerationID, "save?pending")
		assert.Empty(t, rr.Header().Get("HX-Trigger"))
		assert.Equal(t, "careme:plan-restored", rr.Header().Get("HX-Trigger-After-Swap"))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		selection, err := s.loadRecipeSelection(ctx, "mock-clerk-user-id", hash)
		require.NoError(t, err)
		assert.Equal(t, []string{saladHash}, selection.DismissedHashes)
		assert.Empty(t, selection.SavedHashes)
		assert.NotContains(t, rr.Body.String(), "Recipe added")
		assert.NotContains(t, rr.Body.String(), "salad")
		assert.NotContains(t, rr.Body.String(), `id="shopping-content"`)
		return rr.Body.String()
	}
	preview := restore()
	assert.Contains(t, preview, "Thai soup")
	assert.Contains(t, preview, "/recipe/"+meal.GenerationID+"/dismiss?pending")
	assert.NotContains(t, preview, "/save")
	require.Equal(t, http.StatusOK, post(meal.GenerationID, "dismiss?pending").Code)
	soup := ai.Recipe{Title: "Soup", GenerationID: meal.GenerationID}
	require.NoError(t, s.SaveShoppingList(ctx, &ai.ShoppingList{Recipes: []ai.Recipe{soup}, Plan: plan}, hash))
	assert.Equal(t, preview, restore())

	req := httptest.NewRequest(http.MethodGet, "/recipes?h="+hash, nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "shopping-content")
	refreshed := httptest.NewRecorder()
	s.handleRecipes(refreshed, req)
	require.Equal(t, http.StatusOK, refreshed.Code)
	assert.Contains(t, refreshed.Body.String(), "/recipe/"+soup.ComputeHash()+"/save")
	assert.NotContains(t, refreshed.Body.String(), `hx-trigger="every 1s"`)
}

func TestRegenerateFromSavedPlan(t *testing.T) {
	ctx := t.Context()
	generator := &captureKickgenerationGenerator{}
	s := newTestServer(t, withTestGenerator(generator))
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	hash := p.Hash()
	require.NoError(t, s.SaveParams(ctx, p))
	meal := ai.RecipePlan{GenerationID: "soup", DishFormat: "soup"}
	_, err := s.saveMenuPlan(ctx, hash, &ai.MenuPlan{ResponseID: "menu", PromptCacheKey: "key", Plans: []ai.RecipePlan{meal}})
	require.NoError(t, err)
	require.NoError(t, s.generationStatuses.Start(ctx, hash, ""))
	require.NoError(t, s.generationStatuses.(*status.Store).Plan(ctx, hash, []ai.RecipePlan{meal}))
	require.NoError(t, s.saveRecipeSelection(ctx, "mock-clerk-user-id", hash, recipeSelection{DismissedHashes: []string{meal.GenerationID}}))
	req := httptest.NewRequest(http.MethodPost, "/recipes/"+hash+"/regenerate?instructions=vegetarian", nil)
	req.SetPathValue("hash", hash)
	rr := httptest.NewRecorder()
	s.handleRegenerate(rr, req)
	require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
	s.Wait()
	next := generator.LastParams()
	require.NotNil(t, next)
	assert.NotEqual(t, hash, next.Hash())
	assert.Equal(t, ai.ResponseRef{ID: "menu", PromptCacheKey: "key"}, next.previousMenuPlanResponse())
	assert.Equal(t, []string{"vegetarian", "Passed on soup"}, regenerateInstructions(next))
}
