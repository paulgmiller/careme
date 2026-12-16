package lfm

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"

	"careme/internal/ai"
	"careme/internal/providers/localfoodmarketplace"
	"careme/internal/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testCatalog struct {
	baseURL   string
	selection localfoodmarketplace.Selection
	item      ai.InputIngredient
	err       error
}

func (c *testCatalog) Fetch(_ context.Context, baseURL string, selection localfoodmarketplace.Selection) ([]ai.InputIngredient, error) {
	c.baseURL = baseURL
	c.selection = selection
	return []ai.InputIngredient{c.item}, c.err
}

func TestStaplesRouteToStoreCatalog(t *testing.T) {
	catalog := &testCatalog{item: ai.InputIngredient{ProductID: "tomato", Description: "Tomato", Size: "1 lb", PriceRegular: new(float32(3))}}
	provider := staplesProvider{client: catalog}
	for id, baseURL := range map[string]string{
		"localfoodmarektplace_localyokels": "https://localyokels.localfoodmarketplace.com",
		"lfm_highcountryfoodhub":           "https://highcountryfoodhub.localfoodmarketplace.com",
		"lfm_redhills":                     "https://www.rhomarket.com",
	} {
		catalog.err = nil
		routed := recipes.NewStaplesProvider([]recipes.StaplesBackend{provider})
		items, err := routed.FetchStaples(t.Context(), id)
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, baseURL, catalog.baseURL)
		assert.Equal(t, catalog.item.ProductID, items[0].ProductID)
		assert.Equal(t, localfoodmarketplace.Selection{}, catalog.selection)
		catalog.err = errors.New("catalog unavailable")
		items, err = provider.FetchStaples(t.Context(), id)
		require.ErrorIs(t, err, catalog.err)
		assert.ErrorContains(t, err, id)
		assert.Nil(t, items)
	}
	for _, id := range []string{"lfm_farmstandlocalfoods", "lfm_unknown"} {
		_, err := provider.FetchStaples(t.Context(), id)
		require.ErrorContains(t, err, id)
		_, err = provider.FetchWines(t.Context(), id, nil)
		require.ErrorContains(t, err, id)
	}
}

func TestStoreWineCategories(t *testing.T) {
	catalog := &testCatalog{item: ai.InputIngredient{ProductID: "sparkling", Description: "Sparkling rosé"}}
	provider := staplesProvider{client: catalog}
	for id, want := range map[string]localfoodmarketplace.Selection{
		"localfoodmarektplace_localyokels": {CategoryIDs: []int{1220}},
		"lfm_wfm2go":                       {SubcategoryIDs: []int{275}},
	} {
		got, err := provider.FetchWines(t.Context(), id, []string{"red"})
		require.NoError(t, err)
		assert.Equal(t, []ai.InputIngredient{catalog.item}, got)
		assert.Equal(t, want, catalog.selection)
	}
}

func TestLivePublicCatalogs(t *testing.T) {
	if os.Getenv("LFM_LIVE") != "1" {
		t.Skip("set LFM_LIVE=1 to fetch the known public LFM catalogs")
	}
	provider := NewStaplesProvider(http.DefaultClient)
	for _, store := range knownStores {
		if !store.publicInventory {
			continue
		}
		t.Run(store.id, func(t *testing.T) {
			items, err := provider.FetchStaples(t.Context(), store.id)
			require.NoError(t, err)
			require.NotEmpty(t, items)
			for _, item := range items {
				require.NotEmpty(t, item.ProductID)
				require.NotEmpty(t, item.VariantID)
				require.NotNil(t, item.PriceRegular)
			}
			drinks, err := provider.FetchWines(t.Context(), store.id, nil)
			require.NoError(t, err)
			t.Logf("%d staples and %d beverage candidates", len(items), len(drinks))
		})
	}
}
