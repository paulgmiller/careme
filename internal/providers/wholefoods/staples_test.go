package wholefoods

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"careme/internal/ingredients/cachekey"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIdentityProviderHashForStoreIncludesStapleDefinitions(t *testing.T) {
	t.Parallel()
	date := time.Date(2025, 9, 17, 9, 0, 0, 0, time.UTC)
	const locationID = "wholefoods_10216"
	raw, err := json.Marshal(defaultStaples())
	require.NoError(t, err)
	signature := string(raw)
	want := cachekey.NewHash(locationID, date, signature).Sum(nil)
	assert.Equal(t, want, NewIdentityProvider().HashForStore(locationID, date).Sum(nil))
}

func TestProductSizes(t *testing.T) {
	for _, tc := range []struct{ name, uom, want string }{
		{"Ground Beef, 16 Ounce", "", ""},
		{"Beef Steak, 12 OZ", "each", "each"},
		{"Ground Beef", " lb ", "lb"},
		{"Ground Beef", "1 lb", "1 lb"},
		{"Ground Beef", "KG", "KG"},
		{"Bananas", "each", "each"},
		{"Apples", "", ""},
	} {
		t.Run(tc.name+tc.uom, func(t *testing.T) {
			got := productToIngredient(product{Name: tc.name, UOM: tc.uom}, "meat")
			assert.Equal(t, tc.want, got.Size)
			assert.Equal(t, tc.name, got.Description)
		})
	}
}

func TestBeefCatalogSizes(t *testing.T) {
	body, err := os.ReadFile("beef.json")
	require.NoError(t, err)
	var catalog categoryResponse
	require.NoError(t, json.Unmarshal(body, &catalog))
	require.NotEmpty(t, catalog.Results)
	for _, product := range catalog.Results {
		ingredient := productToIngredient(product, "beef")
		assert.Equal(t, strings.TrimSpace(product.UOM), ingredient.Size, product.Name)
	}
}

type stubCategoryClient struct {
	results map[string][]product
	errs    map[string]error
	mu      sync.Mutex
	calls   []string
}

func (s *stubCategoryClient) Category(_ context.Context, queryterm, store string) ([]product, error) {
	s.mu.Lock()
	s.calls = append(s.calls, store+":"+queryterm)
	s.mu.Unlock()
	if err := s.errs[queryterm]; err != nil {
		return nil, err
	}
	return slices.Clone(s.results[queryterm]), nil
}

func (s *stubCategoryClient) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *stubCategoryClient) hasCall(want string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.calls, want)
}

func TestStaplesProvider_MapsProductsToIngredients(t *testing.T) {
	client := &stubCategoryClient{
		results: map[string][]product{
			"fresh-vegetables": {
				{
					Name:         "Organic Asparagus",
					Slug:         "organic-asparagus",
					Brand:        "Whole Foods Market",
					Store:        10216,
					UOM:          "1 lb",
					RegularPrice: 5.99,
					SalePrice:    4.49,
				},
			},
		},
	}
	provider := NewStaplesProvider(client)

	got, err := provider.FetchStaples(t.Context(), "wholefoods_10216")
	if err != nil {
		t.Fatalf("FetchStaples returned error: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected ingredients, got none")
	}

	ingredient := got[0]
	if ingredient.Size != "1 lb" {
		t.Fatalf("unexpected size: %q", ingredient.Size)
	}
	if ingredient.Description != "Organic Asparagus" {
		t.Fatalf("unexpected description: %+v", ingredient.Description)
	}
	if ingredient.Brand != "Whole Foods Market" {
		t.Fatalf("unexpected brand: %+v", ingredient.Brand)
	}
	if ingredient.ProductID != "odQxPA" {
		t.Fatalf("unexpected product id: %+v", ingredient.ProductID)
	}
	if ingredient.AisleNumber != "fresh-vegetables" {
		t.Fatalf("unexpected aisle number: %+v", ingredient.AisleNumber)
	}
	if ingredient.PriceRegular == nil || *ingredient.PriceRegular != float32(5.99) {
		t.Fatalf("unexpected regular price: %+v", ingredient.PriceRegular)
	}
	if ingredient.PriceSale == nil || *ingredient.PriceSale != float32(4.49) {
		t.Fatalf("unexpected sale price: %+v", ingredient.PriceSale)
	}
	if got, want := client.callCount(), len(defaultStaples()); got != want {
		t.Fatalf("expected %d category calls, got %d", want, got)
	}
}

func TestStaplesProvider_InvalidLocationID(t *testing.T) {
	provider := NewStaplesProvider(&stubCategoryClient{})

	_, err := provider.FetchStaples(t.Context(), "10216")
	if err == nil {
		t.Fatal("expected invalid location error")
	}
	if got, want := err.Error(), `invalid whole foods location id "10216"`; got != want {
		t.Fatalf("unexpected error: got %q want %q", got, want)
	}
}

func TestStaplesProvider_LogsCategoryFailureAsFinalError(t *testing.T) {
	var logs bytes.Buffer
	originalLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(originalLogger)
	})

	client := &stubCategoryClient{
		errs: map[string]error{
			"fresh-fruit": errors.New("giving up after 1 attempt(s): context deadline exceeded"),
		},
	}
	provider := NewStaplesProvider(client)

	_, err := provider.FetchStaples(t.Context(), "wholefoods_10216")
	if err == nil {
		t.Fatal("expected category failure")
	}

	got := logs.String()
	if !strings.Contains(got, `level=ERROR`) {
		t.Fatalf("expected final category failure to be logged as error, got logs:\n%s", got)
	}
	if !strings.Contains(got, `msg="Failed to fetch category"`) {
		t.Fatalf("expected category failure log, got logs:\n%s", got)
	}
	if !strings.Contains(got, `category=fresh-fruit`) {
		t.Fatalf("expected failed category attribute, got logs:\n%s", got)
	}
}

func TestStaplesProvider_FetchWines_UsesHardcodedWineCategories(t *testing.T) {
	client := &stubCategoryClient{
		results: map[string][]product{
			"red-wine": {
				{Name: "Red Blend", Slug: "red-blend", Brand: "WFM", Store: 10216},
			},
			"white-wine": {
				{Name: "Sauvignon Blanc", Slug: "sauvignon-blanc", Brand: "WFM", Store: 10216},
			},
			"sparkling": {
				{Name: "Brut", Slug: "brut", Brand: "WFM", Store: 10216},
			},
		},
	}
	provider := NewStaplesProvider(client)

	got, err := provider.FetchWines(t.Context(), "wholefoods_10216", []string{"Pinot Noir"})
	if err != nil {
		t.Fatalf("FetchWines returned error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 wines, got %d", len(got))
	}
	for _, category := range defaultWineCategories() {
		if !client.hasCall("10216:" + category) {
			t.Fatalf("missing expected wine category call %q", category)
		}
	}
	aisles := []string{got[0].AisleNumber, got[1].AisleNumber, got[2].AisleNumber}
	slices.Sort(aisles)
	if !slices.Equal(aisles, []string{"red-wine", "sparkling", "white-wine"}) {
		t.Fatalf("unexpected wine aisles: %+v", aisles)
	}
}

func TestDairyStaples(t *testing.T) {
	client := &stubCategoryClient{results: map[string][]product{
		"dairy-eggs": {
			{Name: "Heavy cream", Slug: "cream"},
			{Name: "Plain yogurt", Slug: "yogurt"},
			{Name: "Unsalted butter", Slug: "butter"},
			{Name: "Parmesan", Slug: "parmesan"},
		},
	}}
	got, err := NewStaplesProvider(client).FetchStaples(t.Context(), "wholefoods_10216")
	require.NoError(t, err)
	assert.False(t, client.hasCall("10216:milk-cream"))
	assert.False(t, client.hasCall("10216:yogurt"))
	var names []string
	for _, item := range got {
		assert.Equal(t, "dairy-eggs", item.AisleNumber)
		names = append(names, item.Description)
	}
	assert.ElementsMatch(t, []string{"Heavy cream", "Plain yogurt", "Unsalted butter", "Parmesan"}, names)
}
