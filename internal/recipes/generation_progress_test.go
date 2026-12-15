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
	ready chan int
}

func (p notifyingProgress) RecipeReady(ctx context.Context, hash string, index int, recipeHash string) error {
	if err := p.Store.RecipeReady(ctx, hash, index, recipeHash); err != nil {
		return err
	}
	p.ready <- index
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
			progress := notifyingProgress{Store: status.NewStore(c), ready: make(chan int, 4)}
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
			// The deferred review release owns worker shutdown; test contexts are
			// canceled before Cleanup waits for the published final recipes.
			go func() { _, err := generator.GenerateRecipes(context.WithoutCancel(t.Context()), p); done <- err }()
			select {
			case <-reviewStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("review did not start")
			}
			require.Eventually(t, func() bool {
				got, err := progress.Load(t.Context(), p.Hash())
				return err == nil && len(got.Slots) == 2 && got.Slots[0].RecipeHash != "" && got.Slots[1].RecipeHash != ""
			}, 5*time.Second, time.Millisecond)
			got, err := progress.Load(t.Context(), p.Hash())
			require.NoError(t, err)
			require.Len(t, got.Slots, 2)
			slow, err := rio.SingleFromCache(t.Context(), got.Slots[0].RecipeHash)
			require.NoError(t, err)
			assert.Equal(t, "Slow", slow.Title, "recipe is visible during review")
			assert.False(t, got.Slots[0].Reviewed)
			assert.Equal(t, "Slow", got.Slots[0].Plan.Cuisine)
			recipe, err := rio.SingleFromCache(t.Context(), got.Slots[1].RecipeHash)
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
				final, err := progress.Load(t.Context(), p.Hash())
				require.NoError(t, err)
				assert.True(t, final.Slots[0].Reviewed)
				assert.True(t, final.Slots[1].Reviewed)
			})
		})
	}
}

type failingProgress struct {
	noopstatuswriter
	stage string
}

func (p failingProgress) Plan(context.Context, string, []ai.RecipePlan) error {
	if p.stage == "plan" {
		return errors.New("progress storage unavailable")
	}
	return nil
}

func (p failingProgress) RecipeReady(context.Context, string, int, string) error {
	if p.stage == "ready" {
		return errors.New("progress storage unavailable")
	}
	return nil
}

func (p failingProgress) RecipeDraft(context.Context, string, int, string) error {
	if p.stage == "draft" {
		return errors.New("progress storage unavailable")
	}
	return nil
}

func TestGenerationHandlesProgressWriteFailures(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"plan", "draft", "ready"} {
		t.Run(stage, func(t *testing.T) {
			p := DefaultParams(&locations.Location{ID: "70000123", Name: "Store"}, time.Now())
			client := &captureGenerateAIClient{shoppingList: &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Dinner"}}}}
			generator := newTestGenerator(t, client, &captureCritiqueService{}, fixedStaplesService{}, failingProgress{stage: stage}, noopRecipeSaver{})
			list, err := generator.GenerateRecipes(t.Context(), p)
			require.ErrorContains(t, err, "progress storage unavailable")
			assert.Nil(t, list)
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
		g := newTestGenerator(t, client, critiquer, fixedStaplesService{}, NoProgress{}, rio)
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
		progress, err := interactive.Load(ctx, p.Hash())
		require.NoError(t, err)
		assert.Equal(t, "Recipe generation timed out.", progress.Failed)
		assert.Equal(t, "Existing interactive progress", progress.Message)
		assert.Empty(t, progress.Slots, "background generation must leave interactive progress alone")
		w := httptest.NewRecorder()
		formatShoppingListHTMLForTest(ctx, p, *saved, true, recipeSelection{}, w)
		assert.Contains(t, assertHTTPSuccess(t, w), recipe.Title)
	})
}

type failedMenuPlanSaver struct{ noopRecipeSaver }

func (failedMenuPlanSaver) saveMenuPlan(context.Context, string, *ai.MenuPlan) (*ai.MenuPlan, error) {
	return nil, errors.New("plan storage unavailable")
}

func TestGenerationRequiresStoredPlanBeforePublishingSlots(t *testing.T) {
	t.Parallel()
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	progress := status.NewStore(cache.NewInMemoryCache())
	require.NoError(t, progress.Start(t.Context(), p.Hash(), ""))
	client := &captureGenerateAIClient{menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{{Cuisine: "Soup"}}}}
	g := newTestGenerator(t, client, &captureCritiqueService{}, fixedStaplesService{}, progress, failedMenuPlanSaver{})
	list, err := g.GenerateRecipes(t.Context(), p)
	require.ErrorContains(t, err, "save menu plan: plan storage unavailable")
	require.Nil(t, list)
	published, err := progress.Load(t.Context(), p.Hash())
	require.NoError(t, err)
	assert.Empty(t, published.Slots)
	assert.Empty(t, client.generateInstructions)
}

func TestBackgroundGenerationUsesWinningMenuPlan(t *testing.T) {
	t.Parallel()
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	rio := IO(cache.NewInMemoryCache())
	winner := &ai.MenuPlan{
		ResponseID: "winner", ChefNoteSuggestion: "More beans", PromptCacheKey: "route",
		Plans: []ai.RecipePlan{{AnchorIngredient: "Soup", Cuisine: "French"}},
	}
	_, err := rio.saveMenuPlan(t.Context(), p.Hash(), winner)
	require.NoError(t, err)
	client := &captureGenerateAIClient{
		menuPlan:     &ai.MenuPlan{ResponseID: "second", Plans: []ai.RecipePlan{{AnchorIngredient: "Pizza"}}},
		shoppingList: &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Soup"}}},
	}
	g := newTestGenerator(t, client, &captureCritiqueService{}, fixedStaplesService{}, NoProgress{}, rio)
	list, err := g.GenerateRecipes(t.Context(), p)
	require.NoError(t, err)
	assert.Equal(t, winner, list.Plan)
	assert.Equal(t, []string{"winner"}, client.generateMenuResponseIDs)
	require.Len(t, list.Recipes, 1)
	assert.Equal(t, "Soup", list.Recipes[0].Title)
}
