package recipes

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/locations"
	"careme/internal/recipes/critique"
	"careme/internal/recipes/status"

	"github.com/stretchr/testify/require"
)

func TestMockGenerateRecipes_Returns3Recipes(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(t.TempDir())
	m := NewMockGenerator(IO(cacheStore), critique.NewMock(cacheStore), noopstatuswriter{}, noopRecipeImages{})
	loc := &locations.Location{ID: "70000002", Name: "Test Location", Address: "123 Test St", State: "TS"}
	params := DefaultParams(loc, time.Now())

	result, err := m.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if result == nil {
		t.Fatal("expected non-nil result")
		return
	}

	if len(result.Recipes) != 3 {
		t.Errorf("expected 3 recipes, got %d", len(result.Recipes))
	}

	// Check that all recipes have required fields
	for i, recipe := range result.Recipes {
		if recipe.Title == "" {
			t.Errorf("recipe %d has empty title", i)
		}
		if recipe.Description == "" {
			t.Errorf("recipe %d has empty description", i)
		}
		if len(recipe.Ingredients) == 0 {
			t.Errorf("recipe %d has no ingredients", i)
		}
		if len(recipe.Instructions) == 0 {
			t.Errorf("recipe %d has no instructions", i)
		}
	}
}

func TestMockGenerateRecipes_ReturnsRandomRecipes(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(t.TempDir())
	m := NewMockGenerator(IO(cacheStore), critique.NewMock(cacheStore), noopstatuswriter{}, noopRecipeImages{})
	loc := &locations.Location{ID: "70000002", Name: "Test Location", Address: "123 Test St", State: "TS"}
	date := time.Now()

	// Generate recipes multiple times and check that we get different combinations
	// With 20 recipes choosing 3, it's very unlikely to get the same 3 in the same order multiple times
	results := make([]string, 10)
	for i := range 10 {
		params := DefaultParams(loc, date.AddDate(0, 0, i*7))
		result, err := m.GenerateRecipes(t.Context(), params)
		if err != nil {
			t.Fatalf("expected no error on iteration %d, got %v", i, err)
		}

		// Create a string representation of the recipe titles
		var titles strings.Builder
		for _, recipe := range result.Recipes {
			titles.WriteString(recipe.Title + "|")
		}
		results[i] = titles.String()
	}

	// Check that we got at least 2 different combinations
	// (It's statistically almost impossible to get the same 3 recipes in order 10 times)
	uniqueResults := make(map[string]bool)
	for _, res := range results {
		uniqueResults[res] = true
	}

	if len(uniqueResults) < 2 {
		t.Errorf("expected at least 2 different recipe combinations out of 10 runs, got %d", len(uniqueResults))
	}
}

func TestMockRecipesHaveCartItems(t *testing.T) {
	t.Parallel()
	for _, recipe := range mockRecipes {
		require.True(t, slices.ContainsFunc(recipe.Ingredients, func(i ai.Ingredient) bool {
			return i.ProductID != ""
		}), "%s has no purchasable ingredient", recipe.Title)
	}
}

func TestMockGenerateRecipes_Has20UniqueRecipes(t *testing.T) {
	t.Parallel()
	if len(mockRecipes) != 20 {
		t.Errorf("expected 20 mock recipes, got %d", len(mockRecipes))
	}

	// Check that all recipes have unique titles
	titles := make(map[string]bool)
	for _, recipe := range mockRecipes {
		if titles[recipe.Title] {
			t.Errorf("duplicate recipe title found: %s", recipe.Title)
		}
		titles[recipe.Title] = true
	}
}

func TestMockGenerateRecipes_SavesReturnedRecipes(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(t.TempDir())
	rio := IO(cacheStore)
	m := NewMockGenerator(rio, critique.NewMock(cacheStore), noopstatuswriter{}, noopRecipeImages{})
	params := DefaultParams(&locations.Location{ID: "70000002", Name: "Test Location", State: "TS"}, time.Now())

	result, err := m.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if len(result.Recipes) == 0 {
		t.Fatal("expected recipes")
	}
	for _, recipe := range result.Recipes {
		got, err := rio.SingleFromCache(t.Context(), recipe.ComputeHash())
		if err != nil {
			t.Fatalf("expected recipe %q to be saved: %v", recipe.Title, err)
		}
		if got.Title != recipe.Title {
			t.Fatalf("unexpected saved recipe: got %q want %q", got.Title, recipe.Title)
		}
	}
}

func TestMockGenerateRecipes_SavesRubberstampCritiques(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(t.TempDir())
	rio := IO(cacheStore)
	critiqueStore := critique.NewStore(cacheStore)
	m := NewMockGenerator(rio, critique.NewMock(cacheStore), noopstatuswriter{}, noopRecipeImages{})
	params := DefaultParams(&locations.Location{ID: "70000002", Name: "Test Location", State: "TS"}, time.Now())

	result, err := m.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if len(result.Recipes) == 0 {
		t.Fatal("expected recipes")
	}
	for _, recipe := range result.Recipes {
		got, err := critiqueStore.Load(t.Context(), recipe.ComputeHash())
		if err != nil {
			t.Fatalf("expected critique for %q to be saved: %v", recipe.Title, err)
		}
		if got.OverallScore != 10 {
			t.Fatalf("unexpected critique score for %q: got %d want 10", recipe.Title, got.OverallScore)
		}
	}
}

func TestMockUsesStoredMenu(t *testing.T) {
	ctx := t.Context()
	c := cache.NewInMemoryCache()
	rio := IO(c)
	p := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
	menu := &ai.MenuPlan{Plans: []ai.RecipePlan{{GenerationID: "stored-meal", Cuisine: mockRecipes[7].Title, Category: ai.MealCategoryLocal}}}
	_, err := rio.saveMenuPlan(ctx, p.Hash(), menu)
	require.NoError(t, err)
	m := NewMockGenerator(rio, critique.NewMock(c), noopstatuswriter{}, noopRecipeImages{})
	list, err := m.GenerateRecipes(ctx, p)
	require.NoError(t, err)
	require.Equal(t, menu, list.Plan)
	require.Len(t, list.Recipes, 1)
	require.Equal(t, mockRecipes[7].Title, list.Recipes[0].Title)
	require.Equal(t, ai.MealCategoryLocal, list.Recipes[0].PlanCategory)
}

func TestMockSavesPendingMealsForPollingAndRegeneration(t *testing.T) {
	ctx := t.Context()
	store := cache.NewInMemoryCache()
	rio, progress := IO(store), status.NewStore(store)
	s := newTestServer(t, withTestCache(store))
	p := DefaultParams(&locations.Location{ID: "70000002", Name: "Store"}, time.Now())
	p.PreviousMenuPlanResponseID = "previous"
	p.Pending = []ai.RecipePlan{{GenerationID: "carried", Cuisine: "Carried dinner"}}
	hash := p.Hash()
	require.NoError(t, s.SaveParams(ctx, p))
	require.NoError(t, progress.Start(ctx, hash, ""))
	require.NoError(t, progress.Plan(ctx, hash, p.Pending))
	m := NewMockGenerator(rio, critique.NewMock(store), progress, noopRecipeImages{})
	generated, err := m.GenerateRecipes(ctx, p)
	require.NoError(t, err)
	require.Len(t, generated.Recipes, 1, "only the new meal gets a worker")
	stored, err := rio.menuPlanFromCache(ctx, hash)
	require.NoError(t, err)
	require.Len(t, stored.Plans, 2)
	require.Equal(t, p.Pending[0], stored.Plans[1])
	require.Equal(t, stored, generated.Plan)
	_, meals, err := s.mealsInProgress(ctx, hash)
	require.NoError(t, err)
	require.Len(t, meals, 2)
	list, pending, err := s.listForRegeneration(ctx, hash)
	require.NoError(t, err)
	require.Len(t, list.Recipes, 1)
	require.Equal(t, p.Pending, pending)
}

func TestMockReviewCanBeCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.NewInMemoryCache()
		m := NewMockGenerator(IO(c), critique.NewMock(c), noopstatuswriter{}, noopRecipeImages{})
		m.ReviewGate = make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		params := DefaultParams(&locations.Location{ID: "70000002"}, time.Now())
		done := make(chan error, 1)
		go func() {
			_, err := m.GenerateRecipes(ctx, params)
			done <- err
		}()
		time.Sleep(time.Second)
		synctest.Wait()
		require.Empty(t, done)
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}
