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

func TestRegenerateMenuKeepsOriginalMeals(t *testing.T) {
	for _, mode := range []string{"completed", "legacy completed", "pending", "restarting parent", "failed parent"} {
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
			parent.Saved = []ai.Recipe{*soup}
			require.NoError(t, rio.SaveParams(t.Context(), parent))
			if mode == "completed" || mode == "legacy completed" {
				list := &ai.ShoppingList{Plan: &menu, Recipes: []ai.Recipe{*recipes[0], *tacos, *soup}}
				require.NoError(t, rio.SaveShoppingList(t.Context(), list, parent.Hash()))
			} else {
				_, err := rio.saveMenuPlan(t.Context(), parent.Hash(), &menu)
				require.NoError(t, err)
			}
			fork := DefaultParams(parent.Location, parent.Date)
			fork.ParentHash = parent.Hash()
			fork.DismissedSlots = []int{0}
			fork.Instructions = "vegetarian"
			require.NoError(t, progress.Start(t.Context(), fork.Hash(), ""))
			require.NoError(t, progress.Start(t.Context(), parent.Hash(), ""))
			if mode != "restarting parent" {
				require.NoError(t, progress.Plan(t.Context(), parent.Hash(), menu.Plans))
			}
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
					assert.NotContains(t, strings.Join(in, " "), "vegetarian", "planner assigns per-recipe instructions")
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
			case "pending", "restarting parent":
				if mode == "restarting parent" {
					require.NoError(t, progress.Plan(ctx, parent.Hash(), menu.Plans))
				}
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
			assert.Equal(t, "risotto", got.list.Recipes[2].Title)
			assert.Equal(t, *soup, got.list.Recipes[1])
			if mode == "failed parent" {
				assert.Equal(t, "recovered tacos", got.list.Recipes[0].Title)
			} else {
				assert.Equal(t, *tacos, got.list.Recipes[0])
				assert.Empty(t, generated)
			}
		})
	}
}

func TestReplanningCountAndSharedFeedback(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		dismissed                  []int
		defaultCount, plannerCount int
		feedback, retained         []string
	}{
		{"add to menu", nil, 1, 2, nil, []string{"Curry", "Soup", "Tacos"}},
		{"replace two with one", []int{0, 2}, 2, 1, []string{"Passed on Curry", "Passed on Tacos"}, []string{"Soup"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := []ai.Recipe{{Title: "Curry"}, {Title: "Soup"}, {Title: "Tacos"}}
			parent := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			ctx := t.Context()
			rio := IO(cache.NewInMemoryCache())
			require.NoError(t, rio.SaveParams(ctx, parent))
			require.NoError(t, rio.SaveShoppingList(ctx, &ai.ShoppingList{Recipes: original, Plan: menuPlanForRecipes(original)}, parent.Hash()))
			child := DefaultParams(parent.Location, parent.Date)
			child.ParentHash = parent.Hash()
			child.DismissedSlots = tc.dismissed
			child.Instructions = "something vegetarian"
			client := &captureRegenerateAIClient{menuPlan: &ai.MenuPlan{Plans: make([]ai.RecipePlan, tc.plannerCount)}, recipe: &ai.Recipe{Title: "New dinner"}}
			g := newTestGenerator(t, client, &captureCritiqueService{}, fixedStaplesService{}, NoProgress{}, rio)
			list, err := g.GenerateRecipes(ctx, child)
			require.NoError(t, err)
			assert.Equal(t, tc.defaultCount, client.menuPlanCount)
			assert.Contains(t, client.menuPlanInstructions, child.Instructions)
			for _, passed := range tc.feedback {
				assert.Contains(t, client.menuPlanInstructions, passed)
			}
			if len(tc.dismissed) == 0 {
				assert.Contains(t, client.menuPlanInstructions, "Suggest an additional meal for the menu.")
			}
			require.Len(t, list.Recipes, len(tc.retained)+tc.plannerCount)
			for i, keep := range tc.retained {
				assert.Equal(t, keep, list.Recipes[i].Title)
				assert.Contains(t, client.menuPlanInstructions, "Keeping this meal; avoid repeating it: "+keep)
			}
			for _, newMeal := range list.Recipes[len(tc.retained):] {
				assert.Equal(t, "New dinner", newMeal.Title)
			}
		})
	}
}
