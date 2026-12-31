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

func TestHealthyCampaignKeepsEveryDinnerAlcoholFree(t *testing.T) {
	selection, err := dinner.Parse(url.Values{"campaign": {"healthy"}, "diet": {"low-carb"}, "calories": {"550"}})
	require.NoError(t, err)
	for _, tt := range []struct {
		name, previous string
	}{
		{"initial", ""},
		{"replacement", "resp-old"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := DefaultParams(&locations.Location{ID: "70004001"}, time.Now())
			p.Campaign = &selection.Plan
			p.PreviousMenuPlanResponseID = tt.previous
			p.Instructions = "Cook for four"
			// The campaign applies even if the planner allows wine for a non-healthy category.
			planned := ai.RecipePlan{AnchorIngredient: "Trout", Category: ai.MealCategoryLocal, AllowAlcoholicPairings: true, RecipeInstructions: []string{"Serve with lemon."}}
			stub := &captureRegenerateAIClient{
				menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{planned}},
				recipe:   &ai.Recipe{Title: "Trout", WineStyles: []string{"Pinot Gris"}},
			}
			g := newTestGenerator(t, stub, nil, seededStaples(t, p), noopstatuswriter{}, nil)
			list, err := g.GenerateRecipes(t.Context(), p)
			require.NoError(t, err)
			instructions := stub.createMenuPlanInstructions
			if tt.previous != "" {
				instructions = stub.menuPlanInstructions
			}
			assert.Contains(t, instructions, "Cook for four")
			assert.Contains(t, instructions, selection.Plan.Instructions)
			assert.Contains(t, selection.Plan.Instructions, "most dinners")
			assert.Contains(t, selection.Plan.Instructions, "low-carb")
			assert.Contains(t, selection.Plan.Instructions, "550 calories per serving")
			require.Len(t, list.Recipes, 1)
			assert.Equal(t, planned.Category, list.Recipes[0].PlanCategory)
			assert.False(t, list.Plan.Plans[0].AllowAlcoholicPairings)
			assert.Equal(t, new(false), list.Recipes[0].AllowAlcoholicPairings)
			assert.Empty(t, list.Recipes[0].WineStyles)
			assert.Contains(t, stub.instructions, "User direction for this recipe: Serve with lemon.")
			assert.Contains(t, strings.Join(stub.instructions, "\n"), "Do not use alcohol in cooking.")
			assert.Contains(t, strings.Join(stub.instructions, "\n"), "nonalcoholic drink pairing")
			assert.NotContains(t, stub.instructions, selection.Plan.Instructions)
		})
	}
}
