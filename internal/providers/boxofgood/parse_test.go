package boxofgood

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"careme/internal/locations/geo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalog(t *testing.T) {
	products := []product{
		{ID: 1, Name: "Carrots", Available: true, CategoryList: []string{"Vegetable"}, offer: offer{Price: 3}},
		{ID: 2, Name: "Apples", Available: true, CategoryList: []string{"Fruit"}, PriceID: 21, Variations: []variant{
			{ID: 20, Label: "Each", InStock: true, offer: offer{Price: 1}},
			{ID: 21, Label: "1 lb", InStock: true, offer: offer{Price: 2, OnSale: true, PriceHTML: "<del><bdi>&#36;3.00</bdi></del>"}},
		}},
		{ID: 3, Name: "Beef", Available: true, CategoryList: []string{"Meat"}, Variations: []variant{
			{ID: 30, Label: "0.5 lb", offer: offer{Price: 4}},
			{ID: 31, Label: "1 lb", InStock: true, offer: offer{Price: 7}},
			{ID: 32, Label: "2 lb", InStock: true, offer: offer{Price: 12}},
		}},
		{ID: 4, Name: "Milk", Available: true, CategoryList: []string{"Dairy"}, offer: offer{Price: 5}},
		{ID: 5, Name: "Bread, 16 oz", Available: true, CategoryList: []string{"Bakery"}, offer: offer{Price: 6}},
		{ID: 6, Name: "Rolls", CategoryList: []string{"Bakery"}, offer: offer{Price: 6}},
	}
	raw, err := json.Marshal(products)
	require.NoError(t, err)
	items, err := parseCatalog(raw)
	require.NoError(t, err)
	require.Len(t, items, 5)
	assert.Equal(t, "21", items[1].VariantID)
	assert.Equal(t, float32(3), *items[1].PriceRegular)
	assert.Equal(t, float32(2), *items[1].PriceSale)
	assert.Equal(t, "31", items[2].VariantID)
	assert.Equal(t, "16 oz", items[4].Size)
	_, err = parseCatalog([]byte("[]"))
	require.ErrorContains(t, err, "category")
}

func TestFamilyBox(t *testing.T) {
	page := []byte(`<div class="flex-child-box-grid">
 <form action="/?add-to-cart=11523"></form>
 <div class="sol-box-grid-date">December 27th – January 2nd</div>
 <div class="sol-box-menu-items-list"><div class="sol-box-menu-item">
 <span class="sol-box-menu-item__name">Pears, Red D&#039;anjou <span class="sol-box-menu-item__local">•</span></span>
 <span class="sol-box-menu-item__qty">2 ea</span></div></div></div>`)
	now := time.Date(2027, time.January, 1, 20, 0, 0, 0, time.UTC)
	items, err := parseFamilyBox(page, now)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Contains(t, items[0].Description, "Pears, Red D'anjou")
	assert.NotContains(t, items[0].Description, "•")
	assert.Equal(t, "2 ea", items[0].Size)
	assert.Nil(t, items[0].PriceRegular)
	_, err = parseFamilyBox(page, now.AddDate(0, 0, 3))
	require.ErrorContains(t, err, "expired")
	_, err = parseFamilyBox([]byte("<html></html>"), now)
	require.ErrorContains(t, err, "missing")
}

func TestStanwoodLocation(t *testing.T) {
	backend := NewLocationBackend()
	point := geo.Coordinate{Lat: 48.22555, Lon: -122.30507}
	locations, err := backend.GetLocationsByCoordinates(context.Background(), point)
	require.NoError(t, err)
	require.Len(t, locations, 1)
	assert.Equal(t, "98292", locations[0].ZipCode)
	assert.True(t, backend.HasInventory(locations[0].ID))
}

func TestLiveStorefront(t *testing.T) {
	if os.Getenv("BOXOFGOOD_LIVE") != "1" {
		t.Skip("set BOXOFGOOD_LIVE=1 to query the public Box of Good storefront")
	}
	provider := NewStaplesProvider(NewClient(&http.Client{}))
	items, err := provider.FetchStaples(t.Context(), locationID)
	require.NoError(t, err)
	categories := make(map[string]bool)
	for _, item := range items {
		for _, category := range item.Categories {
			categories[category] = true
		}
	}
	for _, category := range append(append([]string{}, requested...), "Produce box") {
		assert.True(t, categories[category], "missing %s", category)
	}
}
