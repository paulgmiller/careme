package recipes

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/locations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSaveParams_IsAtomic(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "careme-test-saveparams-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(tmpDir); err != nil {
			t.Fatalf("failed to remove temp dir: %v", err)
		}
	})

	rio := IO(cache.NewFileCache(tmpDir))
	p := DefaultParams(&locations.Location{ID: "123", Name: "Test Store"}, time.Date(2026, 1, 25, 0, 0, 0, 0, time.UTC))

	const n = 32
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			errs <- rio.SaveParams(t.Context(), p)
		})
	}
	wg.Wait()
	close(errs)

	var ok, alreadyExists, other int
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrAlreadyExists):
			alreadyExists++
		default:
			other++
		}
	}

	if ok != 1 || other != 0 || alreadyExists != n-1 {
		t.Fatalf("expected 1 success + %d ErrAlreadyExists, got ok=%d alreadyExists=%d other=%d", n-1, ok, alreadyExists, other)
	}
}

func TestSaveParams_UsesPrefixedKey(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	cacheStore := cache.NewFileCache(tmpDir)
	rio := IO(cacheStore)

	p := DefaultParams(&locations.Location{ID: "123", Name: "Test Store"}, time.Date(2026, 1, 25, 0, 0, 0, 0, time.UTC))
	if err := rio.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("SaveParams failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(tmpDir, paramsCachePrefix, p.Hash())); err != nil {
		t.Fatalf("expected params at prefixed key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpDir, p.Hash()+".params")); !os.IsNotExist(err) {
		t.Fatalf("did not expect legacy params key to be written; err=%v", err)
	}
}

func TestSaveParams_PersistsPreviousMenuPlanResponse(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	cacheStore := cache.NewFileCache(tmpDir)
	rio := IO(cacheStore)

	p := DefaultParams(&locations.Location{ID: "123", Name: "Test Store"}, time.Date(2026, 1, 25, 0, 0, 0, 0, time.UTC))
	p.PreviousMenuPlanResponseID = "resp-menu-123"
	p.PreviousMenuPlanPromptCacheKey = "careme:store-day:v1:test"

	if err := rio.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("SaveParams failed: %v", err)
	}

	got, err := rio.ParamsFromCache(t.Context(), p.Hash())
	if err != nil {
		t.Fatalf("ParamsFromCache failed: %v", err)
	}
	if got.PreviousMenuPlanResponseID != p.PreviousMenuPlanResponseID {
		t.Fatalf("expected previous menu plan response id %q, got %q", p.PreviousMenuPlanResponseID, got.PreviousMenuPlanResponseID)
	}
	if got.PreviousMenuPlanPromptCacheKey != p.PreviousMenuPlanPromptCacheKey {
		t.Fatalf("expected previous menu plan cache key %q, got %q", p.PreviousMenuPlanPromptCacheKey, got.PreviousMenuPlanPromptCacheKey)
	}
}

func TestSaveShoppingList_UsesPrefixedKey(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	cacheStore := cache.NewFileCache(tmpDir)
	rio := IO(cacheStore)

	hash := "test-hash"
	list := &ai.ShoppingList{
		Recipes: []ai.Recipe{
			{
				OriginHash:   hash,
				ResponseID:   "resp-123",
				Title:        "One Pan Chicken",
				Description:  "Simple weeknight meal",
				Ingredients:  []ai.Ingredient{{Name: "Chicken", Quantity: "1 lb", Price: "5.99"}},
				Instructions: []string{"Prep ingredients", "Cook chicken"},
				Health:       "Balanced",
				DrinkPairing: "Chardonnay",
			},
		},
		Plan: &ai.MenuPlan{ResponseID: "resp-menu-123"},
	}

	if err := rio.SaveShoppingList(t.Context(), list, hash); err != nil {
		t.Fatalf("SaveShoppingList failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(tmpDir, ShoppingListCachePrefix, hash)); err != nil {
		t.Fatalf("expected shopping list at prefixed key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpDir, hash)); !os.IsNotExist(err) {
		t.Fatalf("did not expect legacy root shopping list key to be written; err=%v", err)
	}

	got, err := rio.FromCache(t.Context(), hash)
	if err != nil {
		t.Fatalf("FromCache failed: %v", err)
	}
	if got.Recipes[0].ResponseID != list.Recipes[0].ResponseID {
		t.Fatalf("expected recipe response id %q, got %q", list.Recipes[0].ResponseID, got.Recipes[0].ResponseID)
	}
	if got.Plan == nil || got.Plan.ResponseID != list.Plan.ResponseID {
		t.Fatalf("expected menu plan response id %q, got %+v", list.Plan.ResponseID, got.Plan)
	}
}

func TestSaveIngredients_UsesPrefixedKey(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	cacheStore := cache.NewFileCache(tmpDir)
	rio := IO(cacheStore)

	hash := "ingredient-hash"
	ingredients := []ai.InputIngredient{
		{
			ProductID:   "chicken-1",
			VariantID:   "variant-42",
			Description: "Chicken Breast",
			Size:        "1 lb",
		},
	}

	if err := rio.SaveIngredients(t.Context(), hash, ingredients); err != nil {
		t.Fatalf("SaveIngredients failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(tmpDir, ingredientsCachePrefix, hash)); err != nil {
		t.Fatalf("expected ingredients at prefixed key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpDir, hash)); !os.IsNotExist(err) {
		t.Fatalf("did not expect legacy root ingredients key to be written; err=%v", err)
	}

	got, err := rio.IngredientsFromCache(t.Context(), hash)
	if err != nil {
		t.Fatalf("IngredientsFromCache failed: %v", err)
	}
	if len(got) != 1 || got[0].Description != "Chicken Breast" || got[0].ProductID != "chicken-1" || got[0].VariantID != "variant-42" {
		t.Fatalf("unexpected ingredients payload: %+v", got)
	}
}

func TestSaveIngredients_PreservesGrade(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	cacheStore := cache.NewFileCache(tmpDir)
	rio := IO(cacheStore)

	hash := "ingredient-input-hash"
	ingredients := []ai.InputIngredient{
		{
			ProductID:   "chicken-1",
			Description: "Chicken Breast",
			Size:        "1 lb",
			Grade:       &ai.IngredientGrade{Score: 9, Reason: "Fresh and flexible."},
		},
	}

	if err := rio.SaveIngredients(t.Context(), hash, ingredients); err != nil {
		t.Fatalf("SaveIngredients failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(tmpDir, ingredientsCachePrefix, hash)); err != nil {
		t.Fatalf("expected ingredients at prefixed key: %v", err)
	}

	got, err := rio.IngredientsFromCache(t.Context(), hash)
	if err != nil {
		t.Fatalf("IngredientsFromCache failed: %v", err)
	}
	if len(got) != 1 || got[0].Description != "Chicken Breast" || got[0].Grade == nil || got[0].Grade.Score != 9 {
		t.Fatalf("unexpected input ingredients payload: %+v", got)
	}
}

func TestSaveWine_UsesNonConflictingPrefixWhenRecipeKeyAlreadyExists(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	cacheStore := cache.NewFileCache(tmpDir)
	rio := IO(cacheStore)

	hash := "recipe-hash"
	if err := cacheStore.Put(t.Context(), recipeCachePrefix+hash, `{"title":"Roast Chicken"}`, cache.Unconditional()); err != nil {
		t.Fatalf("failed to seed recipe entry: %v", err)
	}

	if err := rio.saveWine(t.Context(), hash, &ai.WineSelection{
		Commentary: "Try a tempranillo.",
		Wines:      []ai.Ingredient{{Name: "Tempranillo", Quantity: "750mL", Price: "$12.99"}},
	}); err != nil {
		t.Fatal("shouldn't matter if theres a conflicting recipe key", "error", err)
	}

	if _, err := os.Stat(filepath.Join(tmpDir, wineRecommendationsCachePrefix, hash)); err != nil {
		t.Fatalf("expected wine recommendation at prefixed key: %v", err)
	}

	got, err := rio.wineFromCache(t.Context(), hash)
	if err != nil {
		t.Fatalf("WineFromCache failed: %v", err)
	}
	if got.Commentary != "Try a tempranillo." {
		t.Fatalf("unexpected cached wine recommendation: got %q", got)
	}
}

func TestParamsStoreDatesRoundTrip(t *testing.T) {
	t.Parallel()
	zone, err := time.LoadLocation("America/Chicago")
	require.NoError(t, err)
	for _, id := range []string{"70500874", "mnfoodclub_delivery"} {
		for _, day := range []int{19, 20} {
			for _, clock := range []time.Duration{0, 8*time.Hour + 123*time.Nanosecond} {
				t.Run(fmt.Sprintf("%s/day%d/time%s", id, day, clock), func(t *testing.T) {
					date := time.Date(2026, 10, day, 0, 0, 0, 0, zone).Add(clock)
					p := DefaultParams(&locations.Location{ID: id}, date)
					p.Instructions = "vegetarian"
					p.Directive = "seasonal"
					p.Saved = []ai.Recipe{{Title: "Saved recipe"}}
					p.Dismissed = []ai.Recipe{{Title: "Dismissed recipe"}}
					expectedHash, locationHash := p.Hash(), p.LocationHash()
					rio := IO(cache.NewFileCache(t.TempDir()))
					require.NoError(t, rio.SaveParams(t.Context(), p))
					loaded, err := rio.ParamsFromCache(t.Context(), expectedHash)
					require.NoError(t, err)
					assert.True(t, date.Equal(loaded.Date))
					assert.Equal(t, date.Format(time.RFC3339Nano), loaded.Date.Format(time.RFC3339Nano))
					assert.Equal(t, expectedHash, loaded.Hash())
					assert.Equal(t, locationHash, loaded.LocationHash())
					blob, err := json.Marshal(loaded)
					require.NoError(t, err)
					assert.NotContains(t, string(blob), "date_hash_version")
					loaded.Directive = "make it spicy"
					assert.NotEqual(t, expectedHash, loaded.Hash())
					assert.Equal(t, locationHash, loaded.LocationHash())
					require.NoError(t, rio.SaveParams(t.Context(), loaded))
					regenerated, err := rio.ParamsFromCache(t.Context(), loaded.Hash())
					require.NoError(t, err)
					assert.Equal(t, loaded.Hash(), regenerated.Hash())
				})
			}
		}
	}
}

func TestSaveShoppingListFirstWriterWins(t *testing.T) {
	for _, backend := range []string{"memory", "file"} {
		t.Run(backend, func(t *testing.T) {
			for _, winner := range []string{"Standard dinner", "Flex dinner"} {
				t.Run(winner, func(t *testing.T) {
					var c cache.Cache = cache.NewInMemoryCache()
					if backend == "file" {
						c = cache.NewFileCache(t.TempDir())
					}
					rio := IO(c)
					first := &ai.ShoppingList{Recipes: []ai.Recipe{{Title: winner}}}
					second := &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Later dinner"}}}
					require.NoError(t, rio.SaveShoppingList(t.Context(), first, "shared"))
					require.ErrorIs(t, rio.SaveShoppingList(t.Context(), second, "shared"), cache.ErrAlreadyExists)
					saved, err := rio.FromCache(t.Context(), "shared")
					require.NoError(t, err)
					assert.Equal(t, first, saved)
					require.NoError(t, rio.SaveShoppingList(t.Context(), second, "new-selection"))
					saved, err = rio.FromCache(t.Context(), "new-selection")
					require.NoError(t, err)
					assert.Equal(t, second, saved, "new hashes still allow regeneration and finalization")
				})
			}
		})
	}
}

func TestSaveShoppingListConcurrentPublishers(t *testing.T) {
	for _, backend := range []string{"memory", "file"} {
		t.Run(backend, func(t *testing.T) {
			var c cache.Cache = cache.NewInMemoryCache()
			if backend == "file" {
				c = cache.NewFileCache(t.TempDir())
			}
			rio := IO(c)
			type result struct {
				title string
				err   error
			}
			results := make(chan result, 12)
			start := make(chan struct{})
			for i := range 12 {
				go func() {
					<-start
					title := fmt.Sprintf("Dinner %d", i)
					err := rio.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{{Title: title}}}, "shared")
					results <- result{title, err}
				}()
			}
			close(start)
			var winner string
			for range 12 {
				result := <-results
				if result.err == nil {
					assert.Empty(t, winner, "only one publisher may win")
					winner = result.title
				} else {
					assert.ErrorIs(t, result.err, cache.ErrAlreadyExists)
				}
			}
			require.NotEmpty(t, winner)
			saved, err := rio.FromCache(t.Context(), "shared")
			require.NoError(t, err)
			assert.Equal(t, winner, saved.Recipes[0].Title)
		})
	}
}

func TestCachedMenuKeepsLegacyDismissalID(t *testing.T) {
	ctx := t.Context()
	rio := IO(cache.NewInMemoryCache())
	menu := &ai.MenuPlan{Plans: []ai.RecipePlan{{Cuisine: "Italian"}, {GenerationID: "existing"}}}
	_, err := rio.saveMenuPlan(ctx, "list", menu)
	require.NoError(t, err)
	require.NoError(t, rio.SaveShoppingList(ctx, &ai.ShoppingList{Plan: menu}, "list"))
	plan, err := rio.menuPlanFromCache(ctx, "list")
	require.NoError(t, err)
	list, err := rio.FromCache(ctx, "list")
	require.NoError(t, err)
	require.Equal(t, "c9R5t7VmRv74o_H-r3JP8A", plan.Plans[0].GenerationID)
	require.Equal(t, "existing", plan.Plans[1].GenerationID)
	require.Equal(t, plan, list.Plan)
}
