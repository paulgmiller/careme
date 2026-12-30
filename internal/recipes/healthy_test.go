package recipes

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/campaigns/dinner"
	"careme/internal/locations"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthyGenerationForm(t *testing.T) {
	store := staticLocationLookup{location: &locations.Location{ID: "70004001"}}
	parse := func(fields string) (*GeneratorParams, error) {
		req := httptest.NewRequest("POST", "/recipes", strings.NewReader("location=70004001&instructions=quick&date=2027-01-01&"+fields))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return parseGenerationForm(t.Context(), req, store)
	}
	seen := map[string]bool{}
	for _, fields := range []string{
		"",
		"campaign=healthy",
		"campaign=healthy&calories=500",
		"campaign=healthy&calories=550",
		"campaign=healthy&calories=550&diet=low-carb",
		"campaign=healthy&diet=other&details=fish",
		"campaign=healthy&diet=other&details=vegan",
	} {
		p, err := parse(fields)
		require.NoError(t, err)
		assert.Equal(t, "quick", p.Instructions)
		assert.False(t, seen[p.Hash()], fields)
		seen[p.Hash()] = true
		req := httptest.NewRequest("POST", "/recipes", nil)
		req.Header.Set("Referer", "http://example.com/locations?zip=90005&"+fields)
		target, err := url.Parse(generationReturnTo(req, p))
		require.NoError(t, err)
		assert.Equal(t, "/locations", target.Path)
		assert.Equal(t, "quick", target.Query().Get("chef_notes"))
		assert.Equal(t, "70004001", target.Query().Get("location"))
		if p.Campaign != nil {
			selection, err := dinner.Parse(target.Query())
			require.NoError(t, err)
			assert.Equal(t, *p.Campaign, selection.Plan)
		}
	}
	_, err := parse("campaign=healthy&diet=other")
	require.Error(t, err)
}

func TestHealthyMenuAndRecipeDirections(t *testing.T) {
	p := DefaultParams(&locations.Location{ID: "70004001"}, time.Now())
	selection, err := dinner.Parse(url.Values{"campaign": {"healthy"}, "diet": {"low-carb"}, "calories": {"550"}})
	require.NoError(t, err)
	p.Campaign = &selection.Plan
	p.Instructions = "Cook for four"
	stub := &captureGenerateAIClient{
		menuPlan: &ai.MenuPlan{ResponseID: "resp-menu", Plans: []ai.RecipePlan{
			{AnchorIngredient: "Chicken", Category: ai.MealCategoryFancy},
			{AnchorIngredient: "Salmon", Category: ai.MealCategoryLocal},
			{AnchorIngredient: "Tofu", Category: ai.MealCategoryDifferent, RecipeInstructions: []string{"Use fresh basil."}},
		}},
		shoppingList: &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Chicken"}, {Title: "Salmon"}, {Title: "Tofu"}}},
	}
	g := newTestGenerator(t, stub, nil, seededStaples(t, p), noopstatuswriter{}, nil)
	list, err := g.GenerateRecipes(t.Context(), p)
	require.NoError(t, err)
	require.Len(t, stub.instructions, 1)
	assert.Contains(t, stub.instructions[0], "Cook for four")
	assert.Contains(t, strings.Join(stub.instructions[0], " "), "strict majority")
	require.Len(t, stub.generateInstructions, 3)
	for _, instructions := range append(stub.generateInstructions, stub.instructions[0]) {
		body := strings.Join(instructions, " ")
		assert.Contains(t, body, "550 calories per serving")
		assert.Contains(t, body, "low-carb")
		assert.NotContains(t, body, "higher-calorie")
	}
	assert.Contains(t, instructionsForAnchor(t, stub.generateInstructions, "Tofu"), "User direction for this recipe: Use fresh basil.")
	require.Len(t, list.Recipes, 3)
	for i := range 2 {
		assert.Equal(t, ai.MealCategoryHealthy, list.Recipes[i].PlanCategory)
		assert.Contains(t, strings.Join(instructionsForAnchor(t, stub.generateInstructions, list.Recipes[i].Title), " "), "lighter proteins")
	}
}

func TestHealthyReplacementCountsRetainedDinners(t *testing.T) {
	p := DefaultParams(&locations.Location{ID: "70004001"}, time.Now())
	selection, err := dinner.Parse(url.Values{"campaign": {"healthy"}, "diet": {"other"}, "details": {"Pescatarian"}})
	require.NoError(t, err)
	p.Campaign = &selection.Plan
	p.PreviousMenuPlanResponseID = "resp-old"
	p.Saved = []ai.Recipe{{Title: "Salmon", PlanCategory: ai.MealCategoryHealthy}}
	p.Pending = []ai.RecipePlan{{Category: ai.MealCategoryDifferent, GenerationID: "pending"}}
	stub := &captureRegenerateAIClient{
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{{AnchorIngredient: "Trout", Category: ai.MealCategoryLocal}}},
		recipe:   &ai.Recipe{Title: "Trout"},
	}
	g := newTestGenerator(t, stub, nil, seededStaples(t, p), noopstatuswriter{}, nil)
	list, err := g.GenerateRecipes(t.Context(), p)
	require.NoError(t, err)
	assert.Equal(t, ai.MealCategoryHealthy, list.Recipes[0].PlanCategory)
	assert.Contains(t, strings.Join(stub.menuPlanInstructions, " "), "Pescatarian")
	assert.Contains(t, strings.Join(stub.instructions, " "), "Pescatarian")
}
