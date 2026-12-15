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
	for _, mode := range []string{"completed", "legacy completed", "pending", "failed parent"} {
		t.Run(mode, func(t *testing.T) {
			c := cache.NewInMemoryCache()
			progress := status.NewStore(c)
			rio := IO(c)
			parent := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			menu := ai.MenuPlan{ResponseID: "parent response", PromptCacheKey: "parent routing", Plans: []ai.RecipePlan{{Cuisine: "curry"}, {Cuisine: "tacos"}}}
			tacos := &ai.Recipe{Title: "original tacos", OriginHash: parent.Hash(), ResponseID: "exact result"}
			soup := &ai.Recipe{Title: "saved soup"}
			recipes := []*ai.Recipe{nil, nil, soup}
			if mode == "legacy completed" {
				menu = ai.MenuPlan{}
			}
			if mode == "completed" || mode == "legacy completed" {
				recipes[0] = &ai.Recipe{Title: "Chickpea curry"}
				recipes[1] = tacos
			}
			fork, err := forkParams(parent, parent.Hash(), 0, "  vegetarian  ", menu, recipes)
			require.NoError(t, err)
			require.NoError(t, progress.Start(t.Context(), fork.Hash(), ""))
			require.NoError(t, progress.Start(t.Context(), parent.Hash(), ""))
			require.NoError(t, progress.Plan(t.Context(), parent.Hash(), menu))
			generated := make(chan string, 3)
			replacement := &ai.MenuPlan{ResponseID: "fork response", Plans: []ai.RecipePlan{{Cuisine: "risotto"}}}
			client := steeringAIClient{
				captureGenerateAIClient: &captureGenerateAIClient{menuPlan: replacement},
				replace: func(_ context.Context, in []string, ref ai.ResponseRef, count int) (*ai.MenuPlan, error) {
					assert.Equal(t, menu.ResponseRef(), ref)
					assert.Equal(t, 1, count)
					assert.Contains(t, in, "vegetarian")
					if recipes[0] != nil {
						assert.Contains(t, in, "Passed on Chickpea curry")
					} else {
						assert.Contains(t, strings.Join(in, "\n"), `Passed on {"cuisine":"curry"`)
					}
					return replacement, nil
				},
				generate: func(_ context.Context, in []string, ref ai.ResponseRef) (*ai.Recipe, error) {
					title := "risotto"
					assert.Equal(t, ref.ID == "fork response", strings.Contains(strings.Join(in, " "), "vegetarian"))
					if strings.Contains(strings.Join(in, " "), "tacos") {
						title = "recovered tacos"
						assert.Equal(t, menu.ResponseRef(), ref)
					}
					generated <- title
					return &ai.Recipe{Title: title, ResponseID: title}, nil
				},
			}
			g := newTestGenerator(t, client, steeringCritiquer{critique: func(context.Context, ai.Recipe) (*ai.RecipeCritique, error) {
				return &ai.RecipeCritique{OverallScore: 10}, nil
			}}, fixedStaplesService{}, progress, rio)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			type result struct {
				list *ai.ShoppingList
				err  error
			}
			done := make(chan result, 1)
			go func() { list, err := g.GenerateRecipes(ctx, fork); done <- result{list, err} }()
			select {
			case title := <-generated:
				require.Equal(t, "risotto", title)
			case <-ctx.Done():
				t.Fatal("replacement did not start")
			}
			switch mode {
			case "pending":
				require.NoError(t, rio.SaveRecipe(ctx, *tacos))
				require.NoError(t, progress.RecipeReady(ctx, parent.Hash(), 1, tacos.ComputeHash()))
			case "failed parent":
				require.NoError(t, progress.Fail(ctx, parent.Hash(), errors.New("failed")))
			}
			got := <-done
			require.NoError(t, got.err)
			if mode == "legacy completed" {
				require.Len(t, client.instructions, 1)
				assert.Contains(t, client.instructions[0], "Passed on Chickpea curry")
				assert.Contains(t, client.instructions[0], "vegetarian")
			}
			require.Len(t, got.list.Recipes, 3)
			assert.Equal(t, "risotto", got.list.Recipes[0].Title)
			assert.Equal(t, *soup, got.list.Recipes[2])
			if mode == "failed parent" {
				assert.Equal(t, "recovered tacos", got.list.Recipes[1].Title)
			} else {
				assert.Equal(t, *tacos, got.list.Recipes[1])
				assert.Empty(t, generated)
			}
		})
	}
}
