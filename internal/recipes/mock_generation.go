package recipes

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"careme/internal/ai"
	"careme/internal/locations"

	"github.com/google/uuid"
)

// mockMenuClient uses the same generation flow as live generation.
type mockMenuClient struct{ mock mock }

var _ aiClient = mockMenuClient{}

func mockGenerationDelay(ctx context.Context) error {
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (m mockMenuClient) CreateMenuPlan(ctx context.Context, _ *locations.Location, _ []ai.InputIngredient, instructions []string, _ time.Time, _ []string, count int) (*ai.MenuPlan, error) {
	return m.RegenerateMenuPlan(ctx, instructions, ai.ResponseRef{}, count)
}

func (m mockMenuClient) RegenerateMenuPlan(ctx context.Context, instructions []string, _ ai.ResponseRef, count int) (*ai.MenuPlan, error) {
	if err := mockGenerationDelay(ctx); err != nil {
		return nil, err
	}
	text := strings.ToLower(strings.Join(instructions, "\n"))
	menu := &ai.MenuPlan{ResponseID: uuid.NewString()}
	if count == 0 {
		return menu, nil
	}
	categories := []ai.MealCategory{ai.MealCategoryHealthy, ai.MealCategoryFancy, ai.MealCategoryLocal, ai.MealCategoryDifferent}
	for _, index := range rand.Perm(len(mockRecipes)) {
		recipe := mockRecipes[index]
		if strings.Contains(text, strings.ToLower(recipe.Title)) {
			continue
		}
		category := categories[len(menu.Plans)%len(categories)]
		menu.Plans = append(menu.Plans, ai.RecipePlan{Cuisine: recipe.Title, AnchorIngredient: recipe.Ingredients[0].Name, Category: category})
		if len(menu.Plans) == count {
			return menu, nil
		}
	}
	return nil, fmt.Errorf("mock replacement menu: insufficient unused meal ideas for %d meals", count)
}

func (m mockMenuClient) GenerateRecipe(ctx context.Context, instructions []string, _ ai.ResponseRef) (*ai.Recipe, error) {
	if err := mockGenerationDelay(ctx); err != nil {
		return nil, err
	}
	for _, instruction := range instructions {
		for _, recipe := range mockRecipes {
			if instruction == fmt.Sprintf("Cuisine direction for this recipe: %s.", recipe.Title) {
				recipe.ResponseID = uuid.NewString()
				return &recipe, nil
			}
		}
	}
	return nil, fmt.Errorf("mock recipe generation: no recipe matches the meal plan")
}

func (m mockMenuClient) Regenerate(ctx context.Context, instructions []string, previous ai.ResponseRef) (*ai.Recipe, error) {
	recipe := mockRecipes[0]
	recipe.Title = "Fresh " + recipe.Title
	recipe.ResponseID = uuid.NewString()
	return &recipe, nil
}

func (m mockMenuClient) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	return m.mock.AskQuestion(ctx, question, previous)
}

func (m mockMenuClient) PickWine(ctx context.Context, recipe ai.Recipe, _ []ai.InputIngredient) (*ai.WineSelection, error) {
	return &ai.WineSelection{
		Wines:      []ai.Ingredient{},
		Commentary: fmt.Sprintf("Mock wine pick for %s: try a medium-bodied red.", recipe.Title),
	}, nil
}

type mockGenerationCritiquer struct{ critiquer mockRecipeCritiquer }

func (m mockGenerationCritiquer) CritiqueRecipe(ctx context.Context, recipe ai.Recipe) (*ai.RecipeCritique, error) {
	return m.critiquer.CritiqueRecipe(ctx, recipe)
}

func (mockGenerationCritiquer) CritiqueRecipeInBackground(context.Context, ai.Recipe) {}
