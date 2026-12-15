package recipes

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/locations"
	"careme/internal/recipes/status"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type steeringAIClient struct {
	*captureGenerateAIClient
	generate func(context.Context, []string, ai.ResponseRef) (*ai.Recipe, error)
	replace  func(context.Context, []string, ai.ResponseRef, int) (*ai.MenuPlan, error)
}

func (c steeringAIClient) GenerateRecipe(ctx context.Context, instructions []string, response ai.ResponseRef) (*ai.Recipe, error) {
	return c.generate(ctx, instructions, response)
}

func (c steeringAIClient) RegenerateMenuPlan(ctx context.Context, instructions []string, previous ai.ResponseRef, count int) (*ai.MenuPlan, error) {
	return c.replace(ctx, instructions, previous, count)
}

type steeringCritiquer struct {
	critique func(context.Context, ai.Recipe) (*ai.RecipeCritique, error)
}

func (c steeringCritiquer) CritiqueRecipe(ctx context.Context, recipe ai.Recipe) (*ai.RecipeCritique, error) {
	return c.critique(ctx, recipe)
}

func (steeringCritiquer) CritiqueRecipeInBackground(context.Context, ai.Recipe) {}

func TestMealCompletionFailureDoesNotPublishReviewedRecipe(t *testing.T) {
	t.Parallel()
	for _, regeneration := range []bool{false, true} {
		name := "initial"
		if regeneration {
			name = "regeneration"
		}
		t.Run(name, func(t *testing.T) {
			c := cache.NewInMemoryCache()
			progress := status.NewStore(c)
			p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			if regeneration {
				p.PreviousMenuPlanResponseID = "previous-menu"
			}
			require.NoError(t, progress.Start(t.Context(), p.Hash(), ""))
			client := &sequenceAIClient{generateResponses: []*ai.ShoppingList{{Recipes: []ai.Recipe{{Title: "Dinner"}}}}}
			g := newTestGenerator(t, client, &captureCritiqueService{}, fixedStaplesService{}, progress, IO(c))
			failure := errors.New("completion failed")
			g.postJobs = postRecipeFunc(func(context.Context, ai.Recipe, string, time.Time) error { return failure })
			list, err := g.GenerateRecipes(t.Context(), p)
			require.ErrorIs(t, err, failure)
			assert.Nil(t, list)
			published, err := progress.Load(t.Context(), p.Hash())
			require.NoError(t, err)
			require.Len(t, published.Slots, 1)
			assert.False(t, published.Slots[0].Reviewed)
		})
	}
}

func TestMealFork(t *testing.T) {
	for _, mode := range []string{"completed", "legacy completed"} {
		t.Run(mode, func(t *testing.T) {
			c := cache.NewInMemoryCache()
			progress := status.NewStore(c)
			rio := IO(c)
			parent := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			menu := ai.MenuPlan{ResponseID: "parent response", PromptCacheKey: "parent routing", Plans: []ai.RecipePlan{{Cuisine: "curry"}, {Cuisine: "tacos"}}}
			tacos := &ai.Recipe{Title: "original tacos", OriginHash: parent.Hash(), ResponseID: "exact result"}
			soup := &ai.Recipe{Title: "saved soup"}
			recipes := []ai.Recipe{{Title: "curry"}, *tacos, *soup}
			if mode == "legacy completed" {
				menu = ai.MenuPlan{}
			}
			fork, err := forkParams(parent, parent.Hash(), 0, "  vegetarian  ", menu, recipes)
			require.NoError(t, err)
			require.NoError(t, progress.Start(t.Context(), fork.Hash(), ""))
			replacement := &ai.MenuPlan{ResponseID: "fork response", Plans: []ai.RecipePlan{{Cuisine: "risotto"}}}
			client := steeringAIClient{
				captureGenerateAIClient: &captureGenerateAIClient{menuPlan: replacement},
				replace: func(_ context.Context, in []string, ref ai.ResponseRef, count int) (*ai.MenuPlan, error) {
					assert.Equal(t, menu.ResponseRef(), ref)
					assert.Equal(t, 1, count)
					assert.Contains(t, strings.Join(in, "\n"), "vegetarian")
					return replacement, nil
				},
				generate: func(_ context.Context, in []string, ref ai.ResponseRef) (*ai.Recipe, error) {
					assert.Equal(t, "fork response", ref.ID)
					assert.Contains(t, strings.Join(in, " "), "vegetarian")
					return &ai.Recipe{Title: "risotto", ResponseID: "risotto"}, nil
				},
			}
			g := newTestGenerator(t, client, steeringCritiquer{critique: func(context.Context, ai.Recipe) (*ai.RecipeCritique, error) {
				return &ai.RecipeCritique{OverallScore: 10}, nil
			}}, fixedStaplesService{}, progress, rio)
			got, err := g.GenerateRecipes(t.Context(), fork)
			require.NoError(t, err)
			require.Len(t, got.Recipes, 3)
			assert.Equal(t, "risotto", got.Recipes[0].Title)
			assert.Equal(t, *tacos, got.Recipes[1])
			assert.Equal(t, *soup, got.Recipes[2])
		})
	}
}
