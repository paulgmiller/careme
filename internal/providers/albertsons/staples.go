package albertsons

import (
	"context"
	"encoding/json"
	"fmt"
	"hash"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/config"
	"careme/internal/ingredients/cachekey"
	"careme/internal/parallelism"
	"careme/internal/providers/albertsons/query"

	"github.com/samber/lo"
)

var defaultStaplesSignature = lo.Must(json.Marshal(struct {
	Categories []string        `json:"categories"`
	Rows       map[string]uint `json:"rows"`
}{
	Categories: query.StapleCategories(),
	Rows:       stapleRows,
}))

type searchClient interface {
	SearchAll(ctx context.Context, storeID, category string, opts query.SearchOptions) ([]query.PathwaySearchProduct, error)
}

type searchClientFactory func(baseURL string) (searchClient, error)

type identityProvider struct{}

func (p identityProvider) HashForStore(locationID string, date time.Time) hash.Hash {
	date = cachekey.StoreDay(date)
	return cachekey.NewHash(locationID, date, string(defaultStaplesSignature))
}

type staplesProvider struct {
	identityProvider
	newClient searchClientFactory
}

func NewIdentityProvider() identityProvider {
	return identityProvider{}
}

func NewStaplesProvider(cfg config.AlbertsonsConfig, httpClient *http.Client) (staplesProvider, error) {
	c, err := cache.EnsureCache(Container)
	if err != nil {
		return staplesProvider{}, fmt.Errorf("create albertsons cache: %w", err)
	}

	return newStaplesProviderWithFactory(func(baseURL string) (searchClient, error) {
		querycfg := query.SearchClientConfig{
			SubscriptionKey: cfg.SearchSubscriptionKey,
			Reese84Provider: func(ctx context.Context) (string, error) {
				// umm we should cache this and rotate on failure?
				cookie, err := LoadLatestReese84(ctx, c)
				return cookie.Cookie, err
			},
			BaseURL:    baseURL,
			HTTPClient: httpClient,
		}
		return query.NewSearchClient(querycfg)
	}), nil
}

// only used for testing
func newStaplesProviderWithFactory(factory searchClientFactory) staplesProvider {
	return staplesProvider{
		newClient: factory,
	}
}

func (p identityProvider) IsID(locationID string) bool {
	return isID(locationID)
}

var stapleRows = map[string]uint{
	query.Category_Vegatables:   240,
	query.Category_Fruit:        180,
	query.Category_Meat:         160,
	query.Category_Seafood:      120,
	query.Category_Pasta_Grains: 160,
}

func (p staplesProvider) FetchStaples(ctx context.Context, locationID string) ([]ai.InputIngredient, error) {
	client, storeID, err := p.clientForLocation(locationID)
	if err != nil {
		return nil, err
	}

	return parallelism.Flatten(query.StapleCategories(), func(category string) ([]ai.InputIngredient, error) {
		products, err := client.SearchAll(ctx, storeID, category, query.SearchOptions{
			// how many rows? different per category? Should we paginate
			Rows: stapleRows[category],
		})
		if err != nil {
			// do we want to retry with different  reese token?
			slog.WarnContext(ctx, "Failed to fetch category", "category", category, "location", locationID, "error", err)
			return nil, err
		}

		ingredients := lo.Map(products, productToIngredient)
		slog.InfoContext(ctx, "found albertsons staples for category", "count", len(ingredients), "category", category, "location", locationID)
		return ingredients, nil
	})
}

func (p staplesProvider) FetchWines(ctx context.Context, locationID string, styles []string) ([]ai.InputIngredient, error) {
	client, storeID, err := p.clientForLocation(locationID)
	if err != nil {
		return nil, err
	}

	return parallelism.Flatten(styles, func(style string) ([]ai.InputIngredient, error) {
		products, err := client.SearchAll(ctx, storeID, query.Category_Wine, query.SearchOptions{
			Query: style, Rows: 100,
		})
		if err != nil {
			return nil, err
		}
		return lo.Map(products, productToIngredient), nil
	})
}

// clientForLocation takes a prefixed store id and looks up chaing base url and returnes unprefixed id.
func (p staplesProvider) clientForLocation(locationID string) (searchClient, string, error) {
	baseURL, storeID, ok := searchBaseURLAndStoreID(locationID)
	if !ok {
		return nil, "", fmt.Errorf("invalid albertsons location id %q", locationID)
	}

	client, err := p.newClient(baseURL)
	if err != nil {
		return nil, "", err
	}
	return client, storeID, nil
}

func searchBaseURLAndStoreID(locationID string) (string, string, bool) {
	locationID = strings.TrimSpace(locationID)
	for _, chain := range defaultChains {
		storeID := strings.TrimPrefix(locationID, chain.IDPrefix)
		if storeID == "" || storeID == locationID {
			continue
		}
		// should we append local elsewhere instead of trimming here?
		host := strings.TrimPrefix(chain.Domain, "local.")
		return "https://www." + host, storeID, true
	}
	return "", "", false
}

func productToIngredient(product query.PathwaySearchProduct, _ int) ai.InputIngredient {
	productID := strings.TrimSpace(product.ID)
	description := strings.TrimSpace(product.Name)
	size, soldBy := purchaseUnit(product)
	regularPrice := float32Ptr(product.BasePrice)
	salePrice := float32Ptr(product.Price)
	// how does shelf relate to aisle?
	categories := lo.Compact([]string{product.DepartmentName, product.ShelfName})

	return ai.NormalizeInputIngredient(ai.InputIngredient{
		ProductID:    productID,
		SoldBy:       soldBy,
		Description:  description,
		Size:         size, // will product id smash this as a dedupe?
		PriceRegular: regularPrice,
		PriceSale:    salePrice,
		Categories:   categories,
		AisleNumber:  product.AisleName, // aisle id was prty wierd string 1 19 3 1, 1 23 2 10
	})
}

func purchaseUnit(product query.PathwaySearchProduct) (size, soldBy string) {
	size = strings.Join(lo.Compact([]string{product.ItemSizeQty, product.UnitOfMeasure}), " ")
	switch product.SellByWeight {
	case "I":
		return size, "unit"
	case "P":
		// P describes pricing. For fixed packs, itemSizeQty can be the
		// price basis (1 LB), while the weight limits describe the pack.
		minimum, minErr := strconv.ParseFloat(product.MinWeight, 64)
		maximum, maxErr := strconv.ParseFloat(product.MaxWeight, 64)
		if minErr == nil && maxErr == nil && minimum > 0 && minimum == maximum {
			if strings.EqualFold(product.UnitOfMeasure, "LB") {
				size = strconv.FormatFloat(minimum, 'f', -1, 64) + " LB"
			}
			return size, "unit"
		}
		if product.DisplayUnitQuantityText != nil {
			switch strings.ToLower(strings.TrimSpace(*product.DisplayUnitQuantityText)) {
			case "ea", "each":
				return size, "unit"
			case "lb", "lbs":
				return size, "weight"
			}
		}
	}
	return size, ""
}

func float32Ptr(value float64) *float32 {
	if value <= 0 {
		return nil
	}
	out := float32(value)
	return &out
}
