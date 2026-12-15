package wholefoods

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash"
	"hash/fnv"
	"log/slog"
	"strings"
	"time"

	"careme/internal/ai"
	"careme/internal/ingredients/cachekey"
	"careme/internal/parallelism"

	"github.com/samber/lo"
)

var defaultStaplesSignature = lo.Must(json.Marshal(defaultStaples()))

type categoryClient interface {
	Category(ctx context.Context, queryterm, store string) ([]product, error)
}

type identityProvider struct{}

func (p identityProvider) HashForStore(locationID string, date time.Time) hash.Hash {
	date = cachekey.StoreDay(date)
	return cachekey.NewHash(locationID, date, string(defaultStaplesSignature))
}

type staplesProvider struct {
	identityProvider
	client categoryClient
}

func NewStaplesProvider(client categoryClient) staplesProvider {
	return staplesProvider{client: client}
}

func NewIdentityProvider() identityProvider {
	return identityProvider{}
}

func (p identityProvider) IsID(locationID string) bool {
	_, ok := parseLocationID(locationID)
	return ok
}

func (p staplesProvider) FetchStaples(ctx context.Context, locationID string) ([]ai.InputIngredient, error) {
	if p.client == nil {
		return nil, fmt.Errorf("whole foods client is required")
	}

	// should identity provider do this?
	storeID := strings.TrimPrefix(locationID, locationIDPrefix)
	if storeID == locationID || storeID == "" {
		return nil, fmt.Errorf("invalid whole foods location id %q", locationID)
	}

	return parallelism.Flatten(defaultStaples(), func(category string) ([]ai.InputIngredient, error) {
		resp, err := p.client.Category(ctx, category, storeID)
		if err != nil {
			slog.ErrorContext(ctx, "Failed to fetch category", "category", category, "location", locationID, "error", err)
			return nil, err
		}

		ingredients := lo.Map(resp, func(p product, _ int) ai.InputIngredient {
			return productToIngredient(p, category)
		})
		slog.InfoContext(ctx, "Found ingredients for category", "count", len(ingredients), "category", category, "location", locationID)

		return ingredients, nil
	})
}

func (p staplesProvider) FetchWines(ctx context.Context, locationID string, _ []string) ([]ai.InputIngredient, error) {
	if p.client == nil {
		return nil, fmt.Errorf("whole foods client is required")
	}

	storeID := strings.TrimPrefix(locationID, locationIDPrefix)
	if storeID == locationID || storeID == "" {
		return nil, fmt.Errorf("invalid whole foods location id %q", locationID)
	}

	return parallelism.Flatten(defaultWineCategories(), func(category string) ([]ai.InputIngredient, error) {
		resp, err := p.client.Category(ctx, category, storeID)
		if err != nil {
			return nil, err
		}
		return lo.Map(resp, func(p product, _ int) ai.InputIngredient {
			return productToIngredient(p, category)
		}), nil
	})
}

func defaultStaples() []string {
	return []string{
		"fresh-vegetables",
		"fresh-herbs",
		"fresh-fruit",
		"beef",
		"chicken",
		"fish",
		"pork",
		"shellfish",
		"goat-lamb-veal",
		"game-meats",
		"rice-grains",
		"pasta-noodles",
	}
}

func defaultWineCategories() []string {
	return []string{"red-wine", "white-wine", "sparkling"}
}

func productToIngredient(product product, category string) ai.InputIngredient {
	var regularPrice *float32
	if product.RegularPrice > 0 {
		price := float32(product.RegularPrice)
		regularPrice = &price
	}

	var salePrice *float32
	if product.SalePrice > 0 {
		price := float32(product.SalePrice)
		salePrice = &price
	}

	hasher := fnv.New32a()
	// dupes for different units of measure?
	_ = lo.Must(hasher.Write([]byte(product.Slug)))
	productId := base64.RawURLEncoding.EncodeToString(hasher.Sum(nil))
	// The category feed uses a bare price unit. A size such as "1 lb" can be a fixed pack.
	var soldBy string
	switch strings.ToLower(strings.TrimSpace(product.UOM)) {
	case "lb", "kg":
		soldBy = "weight"
	case "each":
		soldBy = "unit"
	}
	return ai.NormalizeInputIngredient(ai.InputIngredient{
		ProductID:    productId,
		SoldBy:       soldBy,
		Brand:        strings.TrimSpace(product.Brand),
		Description:  strings.TrimSpace(product.Name),
		Size:         strings.TrimSpace(product.UOM),
		PriceRegular: regularPrice,
		PriceSale:    salePrice,
		AisleNumber:  category, // not as good as an actual aisle but still lets us sort
	})
}
