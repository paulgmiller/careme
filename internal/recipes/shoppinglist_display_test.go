package recipes

import (
	"bytes"
	"strings"
	"testing"
	"time"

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
	assert.NotContains(t, body.String(), "Buy 1 ×")
}

func TestWholeFoodsShoppingSnapshot(t *testing.T) {
	_ = newTestServer(t)
	items := []shoppingPurchaseItem{
		{ProductID: "loose", Name: "Carrots", Aisle: "fresh-vegetables", Size: "lb", Needed: "4 ounces", Buy: new(0.5)},
		{ProductID: "bag", Name: "Carrots", Aisle: "fresh-vegetables", Needed: "8 ounces", Buy: new(1.0)},
	}
	groups := shoppingPurchasesForDisplay(items)
	purchases := shoppingPurchaseGroupsForDisplay(groups, "wholefoods_10216")
	var body bytes.Buffer
	require.NoError(t, templates.ShoppingList.ExecuteTemplate(&body, "shopping_purchase_section", shoppingListPageView{Purchases: purchases}))
	html := body.String()
	assert.Equal(t, 1, strings.Count(html, ">Carrots<"))
	assert.Contains(t, html, "Needed: 12 ounces")
	assert.Contains(t, html, "Buy 0.75 × lb")
	assert.Len(t, shoppingPurchaseGroupsForDisplay(groups, "another-store")[0].Items, 2)
	items[1].Needed = "2 bunches"
	assert.Len(t, shoppingPurchaseGroupsForDisplay(shoppingPurchasesForDisplay(items), "wholefoods_10216")[0].Items, 2)
}
