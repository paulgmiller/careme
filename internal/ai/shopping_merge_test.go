package ai

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"careme/internal/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShoppingItemPackageQuantity(t *testing.T) {
	for _, tc := range []struct {
		name string
		buy  *float64
		want int
	}{
		{name: "no purchase quantity", want: 0},
		{name: "whole packages", buy: new(float64(3)), want: 3},
		{name: "fraction of a package", buy: new(float64(0.5)), want: 1},
		{name: "round up", buy: new(float64(2.2)), want: 3},
		{name: "maximum", buy: new(float64(math.MaxInt32)), want: math.MaxInt32},
		{name: "round up to maximum", buy: new(float64(math.MaxInt32) - 0.5), want: math.MaxInt32},
		{name: "zero", buy: new(float64(0)), want: 1},
		{name: "negative", buy: new(float64(-1)), want: 1},
		{name: "not a number", buy: new(math.NaN()), want: 1},
		{name: "positive infinity", buy: new(math.Inf(1)), want: 1},
		{name: "negative infinity", buy: new(math.Inf(-1)), want: 1},
		{name: "too large", buy: new(float64(math.MaxInt32) + 0.5), want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quantity := (ShoppingItem{Name: "Milk", Buy: tc.buy}).PackageQuantity()
			assert.Equal(t, tc.want, quantity)
		})
	}
}

func TestMergeShoppingQuantitiesSendsIngredientsAndCatalog(t *testing.T) {
	ingredients := []Ingredient{{ProductID: "pork", Name: "Ground pork", Quantity: "8 oz"}, {ProductID: "pork", Name: "Ground pork", Quantity: "16 oz"}, {ProductID: "garlic", Name: "Garlic", Quantity: "3 cloves"}}
	price := float32(6)
	catalog := []InputIngredient{{ProductID: "pork", Description: "Ground pork", Size: "32 oz", AisleNumber: "Meat", PriceRegular: &price, Grade: &IngredientGrade{Score: 10}, Embedding: IngredientEmbedding{1, 2}}, {ProductID: "garlic", Description: "Garlic", Size: "1 bulb"}}
	output := `{"items":[{"id":"pork","name":"Ground pork","needed":"24 oz","buy":1},{"id":"garlic","name":"Garlic","needed":"3 cloves","buy":null}]}`
	client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Model        string `json:"model"`
			Instructions string `json:"instructions"`
			Reasoning    struct {
				Effort string `json:"effort"`
			} `json:"reasoning"`
			Text struct {
				Format map[string]any `json:"format"`
			} `json:"text"`
			Input []struct {
				Content string `json:"content"`
			} `json:"input"`
		}
		require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
		assert.Equal(t, "gpt-6-luna", body.Model)
		assert.Equal(t, "low", body.Reasoning.Effort)
		assert.Contains(t, body.Instructions, "JSON number")
		assert.Contains(t, body.Instructions, "conversion is uncertain")
		assert.Equal(t, "json_schema", body.Text.Format["type"])
		assert.Equal(t, true, body.Text.Format["strict"])
		schema := schemaObject(t, body.Text.Format["schema"])
		assert.Equal(t, []string{"items"}, schemaRequired(t, schema))
		item := schemaObject(t, schemaObject(t, schemaProperties(t, schema)["items"])["items"])
		assert.ElementsMatch(t, []string{"id", "name", "needed", "buy", "merged_ids"}, schemaRequired(t, item))
		assert.JSONEq(t, `{"anyOf":[{"type":"number"},{"type":"null"}]}`, mustJSON(t, schemaProperties(t, item)["buy"]))
		assert.NotContains(t, schemaProperties(t, item), "aisle_number")
		assert.NotContains(t, schemaProperties(t, item), "price")
		assert.NotContains(t, schemaProperties(t, item), "variant_id", "the selected catalog variant is attached by the server")
		require.Len(t, body.Input, 1)
		var input struct {
			Ingredients []Ingredient      `json:"ingredients"`
			Catalog     []InputIngredient `json:"catalog"`
		}
		require.NoError(t, json.Unmarshal([]byte(body.Input[0].Content), &input))
		assert.Equal(t, ingredients, input.Ingredients)
		expected := append([]InputIngredient{}, catalog...)
		expected[0].Grade = nil
		expected[0].Embedding = nil
		assert.Equal(t, expected, input.Catalog)
		return shoppingMergeHTTPResponse(req, output), nil
	})}, nil)
	got, err := client.MergeShoppingQuantities(t.Context(), ingredients, catalog)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, ShoppingItem{ProductID: "pork", Name: "Ground pork", Needed: "24 oz", Buy: new(float64(1))}, got[0])
	assert.Equal(t, ShoppingItem{ProductID: "garlic", Name: "Garlic", Needed: "3 cloves"}, got[1])
	assert.NotNil(t, catalog[0].Grade)
	assert.Equal(t, IngredientEmbedding{1, 2}, catalog[0].Embedding)
}

func TestMergeShoppingPurchaseResults(t *testing.T) {
	for _, tc := range []struct {
		name, output, size, wantErr string
		pantry                      bool
		buy                         *float64
	}{
		{name: "whole size multiple", output: `{"items":[{"id":"pork","name":"Pork","needed":"40 oz","buy":3}]}`, size: "16 oz", buy: new(float64(3))},
		{name: "weight fraction", output: `{"items":[{"id":"pork","name":"Pork","needed":"8 oz","buy":0.5}]}`, size: "1 lb", buy: new(0.5)},
		{name: "pantry", pantry: true, output: `{"items":[{"id":"","name":"Saffron","needed":"1 pinch","buy":null}]}`},
		{name: "uncertain conversion", output: `{"items":[{"id":"pork","name":"Pork","needed":"1 cup","buy":null}]}`, size: "16 oz"},
		{name: "unknown product", output: `{"items":[{"id":"invented","name":"Pork","needed":"24 oz","buy":1}]}`, wantErr: "unknown product"},
		{name: "pantry cannot buy", pantry: true, output: `{"items":[{"id":"","name":"Saffron","needed":"1 pinch","buy":1}]}`, wantErr: `buy quantity for pantry item "Saffron"`},
		{name: "missing size", output: `{"items":[{"id":"pork","name":"Pork","needed":"24 oz","buy":1}]}`, buy: new(float64(1))},
		{name: "zero buy", output: `{"items":[{"id":"pork","name":"Pork","needed":"24 oz","buy":0}]}`, size: "16 oz", wantErr: "must be positive"},
		{name: "negative buy", output: `{"items":[{"id":"pork","name":"Pork","needed":"24 oz","buy":-1}]}`, size: "16 oz", wantErr: "must be positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) { return shoppingMergeHTTPResponse(req, tc.output), nil })}, nil)
			ingredient := Ingredient{ProductID: "pork", Name: "Pork", Quantity: "24 oz"}
			if tc.pantry {
				ingredient = Ingredient{Name: "Saffron", Quantity: "1 pinch"}
			}
			got, err := client.MergeShoppingQuantities(t.Context(), []Ingredient{ingredient}, []InputIngredient{{ProductID: "pork", Description: "Pork", Size: tc.size}})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, tc.buy, got[0].Buy)
		})
	}
}

func TestShoppingMergeContinuesAfterPantryItem(t *testing.T) {
	ingredients := []Ingredient{{Name: "Salt", Quantity: "1 pinch"}, {ProductID: "pork", Name: "Pork", Quantity: "1 lb"}}
	client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return shoppingMergeHTTPResponse(req, `{"items":[{"id":"","name":"Salt","needed":"1 pinch","buy":null},{"id":"pork","name":"Pork","needed":"1 lb","buy":1}]}`), nil
	})}, nil)

	got, err := client.MergeShoppingQuantities(t.Context(), ingredients, []InputIngredient{{ProductID: "pork", Size: "lb"}})
	require.NoError(t, err)
	assert.Equal(t, []ShoppingItem{
		{Name: "Salt", Needed: "1 pinch"},
		{ProductID: "pork", Name: "Pork", Needed: "1 lb", Buy: new(1.0)},
	}, got)

	got, err = client.MergeShoppingQuantities(t.Context(), ingredients, []InputIngredient{})
	require.ErrorContains(t, err, "requires a catalog product")
	assert.Nil(t, got)
}

func TestMergeShoppingQuantitiesRejectsLostWineID(t *testing.T) {
	client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return shoppingMergeHTTPResponse(req, `{"items":[{"id":"","name":"Riesling","needed":"1 bottle","buy":null}]}`), nil
	})}, nil)
	got, err := client.MergeShoppingQuantities(t.Context(), []Ingredient{{ProductID: "0089955210227", Name: "Riesling", Quantity: "1 bottle"}}, []InputIngredient{{ProductID: "0089955210227", Description: "Riesling", Size: "750 ml"}})
	require.ErrorContains(t, err, "omitted product")
	assert.Nil(t, got)
}

func TestMergeShoppingQuantitiesDecodeFailure(t *testing.T) {
	for _, output := range []string{`invalid`, `[]`, `{"items":[{"id":"","name":"","needed":3,"buy":null}]}`, `{"items":"invalid"}`, `{"items":[{"id":"","name":"Oil","needed":"4 tbsp","buy":"1 lb"}]}`} {
		t.Run(output, func(t *testing.T) {
			client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return shoppingMergeHTTPResponse(req, output), nil
			})}, nil)
			got, err := client.MergeShoppingQuantities(t.Context(), []Ingredient{{Name: "Garlic", Quantity: "1 clove"}}, []InputIngredient{})
			require.ErrorContains(t, err, "decode shopping ingredients")
			assert.Nil(t, got)
		})
	}
}

func TestMergeShoppingQuantitiesAPIFailure(t *testing.T) {
	client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"invalid request","type":"invalid_request_error"}}`)), Request: req}, nil
	})}, nil)
	got, err := client.MergeShoppingQuantities(t.Context(), []Ingredient{{Name: "Garlic", Quantity: "1 clove"}}, []InputIngredient{})
	require.ErrorContains(t, err, "merge shopping quantities")
	assert.Nil(t, got)
}

func TestMergeShoppingQuantitiesEmptyInput(t *testing.T) {
	client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("empty ingredients should not call AI")
		return nil, nil
	})}, nil)
	got, err := client.MergeShoppingQuantities(t.Context(), []Ingredient{}, []InputIngredient{})
	require.NoError(t, err)
	assert.Empty(t, got)
}

func shoppingMergeHTTPResponse(req *http.Request, output string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{
		"id":"resp-merge","object":"response","created_at":1778529600,"status":"completed","model":%q,
		"output":[{"id":"msg-merge","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]}],
		"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":2}
	}`, shoppingMergeModel, output))), Request: req}
}

func TestShoppingMergeRequiresSameKnownAisle(t *testing.T) {
	ingredients := []Ingredient{
		{ProductID: "counter", Name: "Ground beef", Quantity: "8 oz"},
		{ProductID: "tray", Name: "Ground beef", Quantity: "12 oz"},
	}
	for _, tc := range []struct {
		name, aisle string
		wantErr     bool
	}{
		{"meat", "beef", false},
		{"numeric aisle", "353", false},
		{"missing aisle", "", true},
		{"blank aisle", " ", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return shoppingMergeHTTPResponse(req, `{"items":[{"id":"counter","name":"Ground beef","needed":"20 oz","buy":1.25,"merged_ids":["tray"]}]}`), nil
			})}, nil)
			got, err := client.MergeShoppingQuantities(t.Context(), ingredients, []InputIngredient{
				{ProductID: "counter", AisleNumber: tc.aisle, Size: "lb"},
				{ProductID: "tray", AisleNumber: tc.aisle, Size: "16 oz"},
			})
			if tc.wantErr {
				require.ErrorContains(t, err, `missing aisle for product "counter"`)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []ShoppingItem{{ProductID: "counter", Name: "Ground beef", Needed: "20 oz", Buy: new(1.25)}}, got)
		})
	}
}

func TestShoppingMergeAccountsForCombinedProduce(t *testing.T) {
	ingredients := []Ingredient{
		{ProductID: "loose", Name: "Carrots", Quantity: "4 ounces"},
		{ProductID: "bag", Name: "Carrots", Quantity: "8 ounces"},
	}
	for _, tc := range []struct {
		name, aisle, output, wantErr string
	}{
		{"loose and bagged", "fresh-vegetables", `{"items":[{"id":"loose","name":"Carrots","needed":"12 ounces","buy":0.75,"merged_ids":["bag"]}]}`, ""},
		{"omission", "fresh-vegetables", `{"items":[{"id":"loose","merged_ids":[]}]}`, "omitted product"},
		{"invented", "fresh-vegetables", `{"items":[{"id":"loose","merged_ids":["other"]}]}`, `unknown product "other"`},
		{"repeated merged id", "fresh-vegetables", `{"items":[{"id":"loose","merged_ids":["bag","bag"]}]}`, `repeated product "bag"`},
		{"missing source aisle", "", `{"items":[{"id":"loose","merged_ids":["bag"]}]}`, `missing aisle for product "bag"`},
		{"another aisle", "red-wine", `{"items":[{"id":"loose","merged_ids":["bag"]}]}`, `crossed aisles: product "bag" in "red-wine" into "loose" in "fresh-vegetables"`},
		{"pantry", "fresh-vegetables", `{"items":[{"id":"","name":"Carrots","merged_ids":["bag","loose"]}]}`, `into pantry item "Carrots"`},
		{"double count", "fresh-vegetables", `{"items":[{"id":"loose","merged_ids":["bag"]},{"id":"bag","merged_ids":[]}]}`, "repeated product"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(testAIConfig(config.DefaultRecipeModel), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return shoppingMergeHTTPResponse(req, tc.output), nil
			})}, nil)
			got, err := client.MergeShoppingQuantities(t.Context(), ingredients, []InputIngredient{
				{ProductID: "loose", AisleNumber: "fresh-vegetables", Size: "lb"},
				{ProductID: "bag", AisleNumber: tc.aisle},
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []ShoppingItem{{ProductID: "loose", Name: "Carrots", Needed: "12 ounces", Buy: new(0.75)}}, got)
		})
	}
}
