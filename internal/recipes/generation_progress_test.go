package recipes

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/locations"
	"careme/internal/recipes/status"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type progressAIClient struct {
	*captureRegenerateAIClient
	generate func(context.Context, []string) (*ai.Recipe, error)
}

func (c progressAIClient) GenerateRecipe(ctx context.Context, instructions []string, _ ai.ResponseRef) (*ai.Recipe, error) {
	return c.generate(ctx, instructions)
}

type notifyingProgress struct {
	*status.Store
	ready chan string
}

func (p notifyingProgress) RecipeReady(ctx context.Context, id, recipeHash string) error {
	if err := p.Store.RecipeReady(ctx, id, recipeHash); err != nil {
		return err
	}
	p.ready <- id
	return nil
}

func TestGenerationPublishesRecipesBeforeReviewInPlanOrder(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		name := "initial"
		if replacement {
			name = "replacement"
		}
		t.Run(name, func(t *testing.T) {
			c := cache.NewInMemoryCache()
			rio := IO(c)
			p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
			if replacement {
				p.PreviousMenuPlanResponseID = "previous-menu"
			}
			progress := notifyingProgress{Store: status.NewStore(c), ready: make(chan string, 4)}
			require.NoError(t, progress.Start(t.Context(), p.Hash(), ""))
			releaseReview := make(chan struct{})
			reviewStarted := make(chan struct{})
			defer close(releaseReview)
			client := progressAIClient{
				captureRegenerateAIClient: &captureRegenerateAIClient{menuPlan: &ai.MenuPlan{
					ResponseID: "menu", Plans: []ai.RecipePlan{{Cuisine: "Slow"}, {Cuisine: "Fast"}},
				}},
				generate: func(_ context.Context, instructions []string) (*ai.Recipe, error) {
					title := "Fast"
					if strings.Contains(strings.Join(instructions, " "), "Slow") {
						title = "Slow"
					}
					return &ai.Recipe{Title: title, ResponseID: "response-" + title}, nil
				},
			}
			critiquer := &captureCritiqueService{fn: func(recipe ai.Recipe) (*ai.RecipeCritique, error) {
				if recipe.Title == "Slow" {
					close(reviewStarted)
					<-releaseReview
				}
				return &ai.RecipeCritique{OverallScore: 10}, nil
			}}
			generator := newTestGenerator(t, client, critiquer, fixedStaplesService{}, progress, rio)
			images := make(chan ai.Recipe, 2)
			generator.postJobs = recipeImageStarterFunc(func(_ context.Context, recipe ai.Recipe) { images <- recipe })
			done := make(chan error, 1)
			go func() { _, err := generator.GenerateRecipes(t.Context(), p); done <- err }()
			select {
			case <-reviewStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("review did not start")
			}
			require.Eventually(t, func() bool {
				got, err := progress.Meals(t.Context(), client.menuPlan.Plans)
				return err == nil && len(got) == 2 && got[0].RecipeHash != "" && got[1].RecipeHash != ""
			}, 5*time.Second, time.Millisecond)
			got, err := progress.Meals(t.Context(), client.menuPlan.Plans)
			require.NoError(t, err)
			require.Len(t, got, 2)
			slow, err := rio.SingleFromCache(t.Context(), got[0].RecipeHash)
			require.NoError(t, err)
			assert.Equal(t, "Slow", slow.Title, "recipe is visible during review")
			assert.False(t, got[0].Reviewed)
			assert.Equal(t, "Slow", got[0].Plan.Cuisine)
			recipe, err := rio.SingleFromCache(t.Context(), got[1].RecipeHash)
			require.NoError(t, err)
			assert.Equal(t, "Fast", recipe.Title)
			select {
			case image := <-images:
				assert.Equal(t, "Fast", image.Title, "start the finished recipe's image while another recipe is still under review")
			case <-time.After(5 * time.Second):
				t.Fatal("finished recipe did not start its image")
			}
			select {
			case <-done:
				t.Fatal("shopping list completed while a recipe was still under review")
			default:
			}

			// Release in a defer so failed assertions also unblock the worker.
			t.Cleanup(func() {
				require.NoError(t, <-done)
				assert.Len(t, progress.ready, 2, "unchanged recipes should each be published once")
				assert.Equal(t, "Slow", (<-images).Title)
				final, err := progress.Meals(t.Context(), client.menuPlan.Plans)
				require.NoError(t, err)
				assert.True(t, final[0].Reviewed)
				assert.True(t, final[1].Reviewed)
			})
		})
	}
}

type failingProgress struct {
	noopstatuswriter
	failPlan bool
}

func (p failingProgress) Plan(context.Context, string, []ai.RecipePlan) error {
	if p.failPlan {
		return errors.New("progress storage unavailable")
	}
	return nil
}

func (p failingProgress) RecipeReady(context.Context, string, string) error {
	return errors.New("progress storage unavailable")
}

func TestGenerationHandlesProgressWriteFailures(t *testing.T) {
	t.Parallel()
	for _, failPlan := range []bool{true, false} {
		t.Run(map[bool]string{true: "plan", false: "ready recipe"}[failPlan], func(t *testing.T) {
			p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
			client := &captureGenerateAIClient{shoppingList: &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Dinner"}}}}
			rio := IO(cache.NewInMemoryCache())
			generator := newTestGenerator(t, client, &captureCritiqueService{}, fixedStaplesService{}, failingProgress{failPlan: failPlan}, rio)
			list, err := generator.GenerateRecipes(t.Context(), p)
			require.ErrorContains(t, err, "progress storage unavailable")
			assert.Nil(t, list)
			_, err = rio.menuPlanFromCache(t.Context(), p.Hash())
			if failPlan {
				require.ErrorIs(t, err, cache.ErrNotFound)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// Simulate capacity waits in both menu planning and recipe generation.
type slowBackgroundAIClient struct{ *captureGenerateAIClient }

func (c slowBackgroundAIClient) CreateMenuPlan(ctx context.Context, location *locations.Location, ingredients []ai.InputIngredient, instructions []string, date time.Time, lastRecipes []string, count int) (*ai.MenuPlan, error) {
	time.Sleep(21 * time.Minute)
	return c.captureGenerateAIClient.CreateMenuPlan(ctx, location, ingredients, instructions, date, lastRecipes, count)
}

func (c slowBackgroundAIClient) GenerateRecipe(ctx context.Context, instructions []string, menu ai.ResponseRef) (*ai.Recipe, error) {
	time.Sleep(16 * time.Minute)
	return c.captureGenerateAIClient.GenerateRecipe(ctx, instructions, menu)
}

func TestBackgroundGenerationIgnoresInteractiveStatusTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.NewInMemoryCache()
		rio := IO(c)
		p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
		interactive := status.NewStore(c)
		require.NoError(t, interactive.Start(t.Context(), p.Hash(), "Existing interactive progress"))
		recipe := ai.Recipe{Title: "Slow Flex dinner", Instructions: []string{"Cook dinner."}, ResponseID: "recipe-response"}
		client := slowBackgroundAIClient{&captureGenerateAIClient{shoppingList: &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}}}
		critiquer := &captureCritiqueService{fn: func(ai.Recipe) (*ai.RecipeCritique, error) {
			return &ai.RecipeCritique{OverallScore: 10}, nil
		}}
		g := newTestGenerator(t, client, critiquer, fixedStaplesService{}, status.Background{Store: interactive}, rio)
		ctx, cancel := context.WithTimeout(t.Context(), ai.FlexJobTimeout)
		defer cancel()
		started := time.Now()
		list, err := g.GenerateRecipes(ctx, p)
		require.NoError(t, err)
		require.NoError(t, ctx.Err())
		assert.Equal(t, 37*time.Minute, time.Since(started))
		require.Len(t, list.Recipes, 1)
		assert.Equal(t, recipe.Title, list.Recipes[0].Title)
		assert.Equal(t, []string{list.Plan.ResponseID}, client.generateMenuResponseIDs)
		require.NoError(t, rio.SaveShoppingList(ctx, list, p.Hash()))
		saved, err := rio.FromCache(ctx, p.Hash())
		require.NoError(t, err)
		assert.Equal(t, recipe.Title, saved.Recipes[0].Title)
		meals, err := interactive.Meals(ctx, saved.Plan.Plans)
		require.NoError(t, err)
		require.Len(t, meals, 1)
		assert.True(t, meals[0].Reviewed)
		assert.Equal(t, saved.Recipes[0].ComputeHash(), meals[0].RecipeHash)
		progress, err := interactive.Load(ctx, p.Hash())
		require.NoError(t, err)
		assert.Equal(t, "Recipe generation timed out.", progress.Failed)
		assert.Equal(t, "Existing interactive progress", progress.Message)
		w := httptest.NewRecorder()
		formatShoppingListHTMLForTest(ctx, p, *saved, true, recipeSelection{}, w)
		assert.Contains(t, assertHTTPSuccess(t, w), recipe.Title)
	})
}
