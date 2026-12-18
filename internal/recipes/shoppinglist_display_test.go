package recipes

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/locations"
	"careme/internal/templates"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShoppingViewKeepsCatalogNeedsWithoutBuyInSavedGroups(t *testing.T) {
	_ = newTestServer(t)
	sardines := shoppingPurchaseItem{ProductID: "101", Name: "Sardines", Buy: new(float64(2)), Size: "4.4 oz"}
	garlic := shoppingPurchaseItem{ProductID: "202", Name: "Garlic", Needed: "6 cloves"}
	breadcrumbs := shoppingPurchaseItem{Name: "Breadcrumbs", Needed: "¼ cup"}
	onions := shoppingPurchaseItem{ProductID: "303", Name: "Onions", Buy: new(float64(1))}
	groups := []shoppingPurchaseGroup{{Aisle: "Other items", Items: []shoppingPurchaseItem{sardines, garlic, breadcrumbs}}, {Aisle: "Produce", Items: []shoppingPurchaseItem{onions}}}
	p := DefaultParams(&locations.Location{ID: "mnfoodclub_delivery"}, time.Now())
	view, err := newShoppingListPageView(t.Context(), shoppingListViewInput{params: p, purchases: groups})
	require.NoError(t, err)
	assert.Equal(t, []shoppingPurchaseGroup{{Aisle: "To buy", Items: []shoppingPurchaseItem{sardines, garlic}}, {Aisle: "Produce", Items: []shoppingPurchaseItem{onions}}, {Aisle: "Check at home", Items: []shoppingPurchaseItem{breadcrumbs}}}, view.Purchases)
	assert.Len(t, groups[0].Items, 3, "saved groups must remain unchanged")
	var body bytes.Buffer
	require.NoError(t, templates.ShoppingList.ExecuteTemplate(&body, "shopping_purchase_section", view))
	assert.Contains(t, body.String(), ">To buy</h3>")
	assert.Contains(t, body.String(), ">Check at home</h3>")
	assert.Contains(t, body.String(), "6 cloves")
	assert.Contains(t, body.String(), "¼ cup")
	assert.NotContains(t, body.String(), "Other items")
}

func TestWholeFoodsShoppingSnapshot(t *testing.T) {
	_ = newTestServer(t)
	spinach := ai.Ingredient{Name: "Spinach, from your pantry", ProductID: "greens", Price: "$5.54", Quantity: "4 ounces"}
	ingredients := []ai.Ingredient{spinach}
	assert.Empty(t, ingredientsForDisplay(ingredients, nil)[0].Price)
	assert.Equal(t, spinach, ingredients[0])
	enrichIngredientsMetadata(ingredients, map[string]ai.InputIngredient{"greens": {ProductID: "greens", PriceRegular: new(float32(5.54))}})
	assert.Empty(t, ingredients[0].ProductID)
	assert.Empty(t, ingredients[0].Price)
	items := []shoppingPurchaseItem{
		{ProductID: "loose", Name: "Carrots", Aisle: "fresh-vegetables", Size: "lb", Needed: "4 ounces", Buy: new(0.5)},
		{ProductID: "greens", Name: spinach.Name, Aisle: "fresh-vegetables", Needed: "4 ounces", Buy: new(0.25)},
		{ProductID: "bag", Name: "Carrots", Aisle: "fresh-vegetables", Needed: "8 ounces", Buy: new(1.0)},
		{ProductID: "cream", Name: "Heavy cream", Aisle: "milk-cream", Needed: "1/3 cup"},
		{Name: "Plain yogurt", Needed: "1/3 cup"},
	}
	groups := shoppingPurchasesForDisplay(items)
	purchases := shoppingPurchaseGroupsForDisplay(groups, "wholefoods_10216")
	var body bytes.Buffer
	require.NoError(t, templates.ShoppingList.ExecuteTemplate(&body, "shopping_purchase_section", shoppingListPageView{Purchases: purchases}))
	html := body.String()
	assert.Equal(t, 1, strings.Count(html, ">Carrots<"))
	assert.Contains(t, html, "Needed: 12 ounces")
	assert.Contains(t, html, "Buy 0.75 × lb")
	assert.NotContains(t, html, "Buy 0.25")
	require.Len(t, purchases, 4)
	assert.Equal(t, "Milk & cream", purchases[1].Aisle)
	assert.Equal(t, "Check at home", purchases[2].Aisle)
	assert.Equal(t, "Have at home", purchases[3].Aisle)
	assert.Equal(t, spinach.Name, purchases[3].Items[0].Name)
	assert.Len(t, shoppingPurchaseGroupsForDisplay(groups, "another-store")[0].Items, 2)
}
