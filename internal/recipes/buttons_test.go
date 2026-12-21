package recipes

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/locations"
)

func TestFormatShoppingListHTML_ContainsHideAndDetailsButtons(t *testing.T) {
	t.Parallel()
	// Create a shopping list with multiple recipes
	multiRecipeList := ai.ShoppingList{
		Recipes: []ai.Recipe{
			{
				Title: "Recipe One", GenerationID: "one",
				Description: "First recipe",
				Ingredients: []ai.Ingredient{
					{Name: "ingredient1", Quantity: "1 cup", Price: "2.00"},
				},
				Instructions: []string{"Step 1"},
				Health:       "Healthy",
				DrinkPairing: "Water",
			},
			{
				Title: "Recipe Two", GenerationID: "two",
				Description: "Second recipe",
				Ingredients: []ai.Ingredient{
					{Name: "ingredient2", Quantity: "2 cups", Price: "3.00"},
				},
				Instructions: []string{"Step 1"},
				Health:       "Very Healthy",
				DrinkPairing: "Tea",
			},
		},
	}

	loc := locations.Location{ID: "70000001", Name: "Store", Address: "1 Main St"}
	p := DefaultParams(&loc, time.Now())
	w := httptest.NewRecorder()
	formatShoppingListHTMLForTest(t.Context(), p, multiRecipeList, true, hiddenMeals{}, w)
	html := assertHTTPSuccess(t, w)

	// Verify HTML is valid
	isValidHTML(t, html)

	if strings.Contains(html, `/save"`) || !strings.Contains(html, `/hide?h=`) {
		t.Error("expected only Hide on visible meals")
	}
	if !strings.Contains(html, `Hide`) {
		t.Error("HTML should contain Hide label text")
	}
	if !strings.Contains(html, `Details`) {
		t.Error("HTML should contain Details button text")
	}
	if strings.Contains(html, `<details open`) {
		t.Error("recipe details should start collapsed")
	}

	// Check that "Try again, chef" button exists
	if !strings.Contains(html, `Try again, chef`) {
		t.Error("HTML should contain Try again, chef button")
	}

	// Check that build button exists.
	if !strings.Contains(html, `Build Shopping List`) {
		t.Error("HTML should contain Build Shopping List button")
	}
	if !strings.Contains(html, `/finalize"`) {
		t.Error("Build should be enabled by default")
	}
	if !strings.Contains(html, `/recipes/`) || !strings.Contains(html, `/regenerate"`) {
		t.Error("HTML should submit regenerate with POST endpoint")
	}
	if !strings.Contains(html, `hx-params="instructions"`) {
		t.Error("HTML regenerate form should submit only instructions")
	}

	// Check that recipes are present with their titles
	if !strings.Contains(html, "Recipe One") {
		t.Error("HTML should contain Recipe One title")
	}
	if !strings.Contains(html, "Recipe Two") {
		t.Error("HTML should contain Recipe Two title")
	}
}

func TestShoppingRecipeDetailsRequireIngredientsOrInstructions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		recipe  ai.Recipe
		details bool
	}{
		{name: "empty", recipe: ai.Recipe{Title: "Bare recipe"}},
		{name: "ingredients", recipe: ai.Recipe{Title: "Ingredient recipe", Ingredients: []ai.Ingredient{{Name: "Beans"}}}, details: true},
		{name: "instructions", recipe: ai.Recipe{Title: "Instruction recipe", Instructions: []string{"Cook."}}, details: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := DefaultParams(&locations.Location{ID: "70000001", Name: "Store"}, time.Now())
			w := httptest.NewRecorder()
			formatShoppingListHTMLForTest(t.Context(), p, ai.ShoppingList{Recipes: []ai.Recipe{tt.recipe}}, true, hiddenMeals{}, w)
			html := assertHTTPSuccess(t, w)
			if got := strings.Contains(html, `onclick="var d=this.closest('article').querySelector('details');`); got != tt.details {
				t.Errorf("Details button present = %t, want %t", got, tt.details)
			}
			if got := strings.Contains(html, `<details id="shopping-recipe-`); got != tt.details {
				t.Errorf("Details panel present = %t, want %t", got, tt.details)
			}
		})
	}
}

func TestFormatShoppingListHTML_ShowsRestoreOnlyWhenRecipeHidden(t *testing.T) {
	t.Parallel()
	listWithDismissedRecipe := ai.ShoppingList{
		Recipes: []ai.Recipe{
			{
				Title: "Weeknight Noodles", GenerationID: "noodles",
				Description:  "Fast noodles",
				Ingredients:  []ai.Ingredient{{Name: "noodles", Quantity: "1 pound", Price: "2.00"}},
				Instructions: []string{"Step 1"},
				Health:       "Balanced",
				DrinkPairing: "Tea",
			},
		},
	}

	loc := locations.Location{ID: "70000001", Name: "Store", Address: "1 Main St"}
	p := DefaultParams(&loc, time.Now())
	hiddenIDs := hiddenMeals{listWithDismissedRecipe.Recipes[0].GenerationID: true}
	w := httptest.NewRecorder()
	formatShoppingListHTMLForTest(t.Context(), p, listWithDismissedRecipe, true, hiddenIDs, w)
	html := assertHTTPSuccess(t, w)

	if !strings.Contains(html, `/restore?h=`) {
		t.Error("hidden recipe should show a restore action")
	}
	if strings.Contains(html, `/hide?h=`) {
		t.Error("hidden recipe should not show an active hide action")
	}
	if !strings.Contains(html, `Restore`) {
		t.Error("hidden recipe should show restore action")
	}
	if strings.Contains(html, `Hide`) {
		t.Error("hidden recipe should not show hide action")
	}
	if strings.Contains(html, `Dismissed`) {
		t.Error("hidden recipe should not show dismissed status text")
	}
	if strings.Contains(html, `✓ Added`) {
		t.Error("hidden recipe should not show added status text")
	}
	if strings.Contains(html, `Details`) {
		t.Error("hidden recipe should not show details action")
	}
}

func TestFormatShoppingListHTML_SignedOutShowsBuild(t *testing.T) {
	t.Parallel()
	list := ai.ShoppingList{
		Recipes: []ai.Recipe{
			{
				Title:        "Shared Recipe",
				Description:  "Read-only recipe",
				Ingredients:  []ai.Ingredient{{Name: "ingredient1", Quantity: "1 cup", Price: "2.00"}},
				Instructions: []string{"Step 1"},
				Health:       "Healthy",
				DrinkPairing: "Water",
			},
		},
	}

	loc := locations.Location{ID: "70000001", Name: "Store", Address: "1 Main St"}
	p := DefaultParams(&loc, time.Now())
	w := httptest.NewRecorder()
	formatShoppingListHTMLForTest(t.Context(), p, list, false, hiddenMeals{}, w)
	html := assertHTTPSuccess(t, w)

	if strings.Contains(html, `type="radio"`) {
		t.Error("HTML should not contain save/dismiss radio inputs when signed out")
	}
	if !strings.Contains(html, `Try again, chef`) {
		t.Error("HTML should contain regenerate action text when signed out")
	}
	if !strings.Contains(html, `Build Shopping List`) {
		t.Error("HTML should contain finalize action text when signed out")
	}
	if strings.Contains(html, `/save"`) {
		t.Error("menu cards should never offer Save")
	}
	if strings.Contains(html, `Hide`) {
		t.Error("HTML should not contain hide action text when signed out")
	}
}
