package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"strings"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/responses"
)

const shoppingMergeModel = openai.ChatModelGPT6Luna

// ShoppingItem separates the recipe amount from a numeric multiple of catalog size.
// Buy is nil for pantry items, missing sizes, and uncertain conversions.
type ShoppingItem struct {
	// VariantID comes from the selected catalog product, not the quantity model.
	VariantID string   `json:"variant_id,omitempty" jsonschema:"-"`
	ProductID string   `json:"id"`
	Name      string   `json:"name"`
	Needed    string   `json:"needed"`
	Buy       *float64 `json:"buy" jsonschema:"anyof_type=number;null"`
}

// PackageQuantity rounds Buy up to whole packages. An absent Buy means no purchase.
func (s ShoppingItem) PackageQuantity() int {
	if s.Buy == nil {
		return 0
	}
	if math.IsNaN(*s.Buy) || *s.Buy <= 0 || *s.Buy > math.MaxInt32 {
		slog.Error("invalid shopping item package quantity; using one", "product_id", s.ProductID, "item_name", s.Name, "buy", fmt.Sprint(*s.Buy))
		return 1
	}
	return int(math.Ceil(*s.Buy))
}

type shoppingIngredientsResponse struct {
	Items []struct {
		MergedIDs []string `json:"merged_ids"`
		ShoppingItem
	} `json:"items"`
}

const shoppingPurchaseInstructions = `Merge the recipe ingredients using the supplied matching catalog.
Combine entries with the same nonempty product id into one row. Convert compatible units only when unambiguous; preserve distinct amounts in needed when conversion is uncertain. Combine equivalent pantry foods without ids separately. Always return id="" and buy=null for every pantry row. Never combine pantry amounts with purchases.
Account for every nonempty ingredient id exactly once, preserving leading zeros and wine ids, even when buy is null. Use the first ingredient name for the selected id. Return merged_ids=[] unless combining interchangeable products as described below.
Combine different ids only when both products have the same nonempty catalog aisle (number) and are the same ingredient differing only by package or brand. Compare descriptions for variety, form and organic status. For meat, also match cut, bone, skin and lean percentage where applicable. Keep uncertain matches separate. Choose one supplied id that covers the total, preferring products sold by weight when quantities are weights. Put the other ids only in that row's merged_ids.
For each purchase row, sum only quantities belonging to its id and merged_ids. Calculate buy from that row's needed amount and the selected product's size. Never include quantities from another row, even when names match.
needed is the combined recipe amount with units, before rounding for purchases. Usage notes such as "divided" do not add quantities. Remove or update approximate count annotations when merging changes their amount.
buy is a JSON number giving the multiple of the matching catalog product's size to buy. It must have no units or words. For fixed-size products, round up to the smallest whole multiple that covers needed: 40 oz needed with a 16 oz size means needed="40 oz", buy=3; 24 oz needed with a 32 oz size means buy=1. For count-based sizes, 10 eggs needed with a 6-egg size means buy=2.
For fixed packages, decide how many packages cover needed even when recipe and catalog units differ. Use a typical weight for the specific food and preparation to estimate volume-to-weight conversions when the package count is clear. For example, a cup of all-purpose flour weighs about 120 g and a one-pound bag contains about 454 g. Keep needed in recipe units. Do not treat fluid ounces as ounces of weight or use one density for all foods.
For matched wine bottles, always use the bottle count as buy, regardless of the volume printed on the bottle. For example, 1 bottle with size 750 ml means buy=1, and 2 bottles means buy=2.
For products sold by weight, buy may be fractional: 8 oz needed for a product priced per 1 lb means buy=0.5. A size of "lb" means a price per pound. Divide the entire combined weight in ounces by 16. For example, 6 oz plus 4 oz from two equivalent listings needs 10 oz, so buy=0.625 for the loose lb listing. Only use fractional buying when the catalog indicates sale by weight. Never invent a size or assume weight per clove or bunch.
Set buy to null for pantry items, missing catalog products, empty sizes, or when conversion uncertainty could change the purchase quantity. Retain needed for all items. Return every item in items.`

// MergeShoppingQuantities returns shopping amounts using a pre-matched catalog.
func (c *client) MergeShoppingQuantities(ctx context.Context, ingredients []Ingredient, catalog []InputIngredient) ([]ShoppingItem, error) {
	if len(ingredients) == 0 {
		return []ShoppingItem{}, nil
	}
	products := make([]InputIngredient, len(catalog))
	byID := make(map[string]InputIngredient, len(catalog))
	for i, product := range catalog {
		product.Grade = nil
		product.Embedding = nil
		products[i] = product
		byID[product.ProductID] = product
	}
	input, err := json.Marshal(struct {
		Ingredients []Ingredient      `json:"ingredients"`
		Catalog     []InputIngredient `json:"catalog"`
	}{ingredients, products})
	if err != nil {
		return nil, fmt.Errorf("marshal shopping ingredients: %w", err)
	}
	text := scheme(c.shoppingSchema)
	text.Format.OfJSONSchema.Name = "shopping_ingredients"
	text.Format.OfJSONSchema.Strict = openai.Bool(true)
	resp, err := c.newResponse(ctx, responses.ResponseNewParams{
		Model:        shoppingMergeModel,
		Reasoning:    responses.ReasoningParam{Effort: responses.ReasoningEffortLow},
		ServiceTier:  c.serviceTier,
		Instructions: openai.String(shoppingPurchaseInstructions),
		Text:         text,
		Input:        responses.ResponseNewParamsInputUnion{OfInputItemList: []responses.ResponseInputItemUnionParam{user(string(input))}},
	})
	if err != nil {
		return nil, fmt.Errorf("merge shopping quantities: %w", err)
	}

	slog.InfoContext(ctx, "API usage", "ai_category", aiCategoryShoppingMerge, "model", shoppingMergeModel, responseUsageLogAttr(shoppingMergeModel, resp.Usage, string(resp.ServiceTier)))
	answer, err := structuredOutputText(resp)
	if err != nil {
		return nil, err
	}
	var merged shoppingIngredientsResponse
	if err := json.Unmarshal([]byte(answer), &merged); err != nil {
		return nil, fmt.Errorf("decode shopping ingredients: %w", err)
	}
	return merged.validatedItems(ingredients, byID)
}

func (merged shoppingIngredientsResponse) validatedItems(ingredients []Ingredient, byID map[string]InputIngredient) ([]ShoppingItem, error) {
	// Each input product must appear exactly once, as a selected ID or a merged ID.
	seen := make(map[string]bool, len(ingredients))
	for _, ingredient := range ingredients {
		if ingredient.ProductID != "" {
			seen[ingredient.ProductID] = false
		}
	}
	accountForProduct := func(id string) error {
		alreadySeen, known := seen[id]
		if !known {
			return fmt.Errorf("shopping merge returned unknown product %q", id)
		}
		if alreadySeen {
			return fmt.Errorf("shopping merge repeated product %q", id)
		}
		seen[id] = true
		return nil
	}

	items := make([]ShoppingItem, 0, len(merged.Items))
	for _, item := range merged.Items {
		if item.ProductID == "" {
			if len(item.MergedIDs) > 0 {
				return nil, fmt.Errorf("shopping merge cannot merge products %q into pantry item %q", item.MergedIDs, item.Name)
			}
			if item.Buy != nil {
				return nil, fmt.Errorf("shopping merge returned a buy quantity for pantry item %q", item.Name)
			}
			items = append(items, item.ShoppingItem)
			continue
		}
		if err := accountForProduct(item.ProductID); err != nil {
			return nil, err
		}
		product, inCatalog := byID[item.ProductID]
		for _, id := range item.MergedIDs {
			if err := accountForProduct(id); err != nil {
				return nil, fmt.Errorf("merging into %q: %w", item.ProductID, err)
			}
			if strings.TrimSpace(product.AisleNumber) == "" {
				return nil, fmt.Errorf("shopping merge missing aisle for product %q", item.ProductID)
			}
			aisle := byID[id].AisleNumber
			if strings.TrimSpace(aisle) == "" {
				return nil, fmt.Errorf("shopping merge missing aisle for product %q", id)
			}
			if aisle != product.AisleNumber {
				return nil, fmt.Errorf("shopping merge crossed aisles: product %q in %q into %q in %q", id, aisle, item.ProductID, product.AisleNumber)
			}
		}
		if item.Buy != nil {
			// TODO: Restore the product.Size == "" check after MNFoodClub / TC Farm,
			// Whole Foods, HEB, and farmers market providers populate Size.
			if !inCatalog {
				return nil, fmt.Errorf("shopping buy quantity requires a catalog product for %q", item.Name)
			}
			if *item.Buy <= 0 {
				return nil, fmt.Errorf("shopping buy quantity must be positive for %q", item.Name)
			}
		}
		items = append(items, item.ShoppingItem)
	}
	for id, accountedFor := range seen {
		if !accountedFor {
			return nil, fmt.Errorf("shopping merge omitted product %q", id)
		}
	}
	return items, nil
}
