package providerregistry

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	ordertypes "careme/internal/orders/types"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/config"
	locationtypes "careme/internal/locations/types"
	"careme/internal/routing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func orderingTestOptions() OrderOptions {
	return OrderOptions{
		Cache: cache.NewInMemoryCache(), Auth: auth.DefaultMock(),
	}
}

func TestRegisterOrdersDisabled(t *testing.T) {
	routes := http.NewServeMux()
	err := NewFactory(&config.Config{}).RegisterOrders(routes, orderingTestOptions())
	require.NoError(t, err)
	for _, path := range []string{"/kroger/order-transfers", "/kroger/callback", "/mock/order-transfers/list", "/mnfoodclub/order-transfers"} {
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		assert.Equal(t, http.StatusNotFound, response.Code)
	}
}

func TestMockOrderProviderHandlesEveryLocation(t *testing.T) {
	factory := NewFactory(&config.Config{Mocks: config.MockConfig{Enable: true}, Kroger: config.KrogerConfig{CartTokenKey: "unused-invalid-key"}})
	options := orderingTestOptions()
	routes := http.NewServeMux()
	require.NoError(t, factory.RegisterOrders(routes, options))
	for _, id := range []string{"70500874", "walmart_123", "mnfoodclub_1", "unknown"} {
		view, err := factory.NewOrderViewBuilder(options.Cache).OrderView(t.Context(), ordertypes.OrderViewInput{UserID: "viewer", ListKey: "list", Location: locationtypes.Location{ID: id}})
		require.NoError(t, err)
		require.NotNil(t, view)
		assert.Equal(t, "/mock/order-transfers", view.TransferURL)
		assert.Equal(t, "Add to mock cart", view.TransferLabel)
	}
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/mock/order-transfers", nil))
	assert.Equal(t, http.StatusBadRequest, response.Code, "mock route is installed without credentials")
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/kroger/callback", nil))
	assert.Equal(t, http.StatusNotFound, response.Code, "real ordering is not registered in mock mode")
}

func TestRegisterOrdersInvalidKrogerConfig(t *testing.T) {
	validKey := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	for _, tt := range []struct {
		name string
		cfg  config.KrogerConfig
		want string
	}{
		{"missing client ID", config.KrogerConfig{ClientSecret: "secret", CartTokenKey: validKey}, "requires client ID and secret"},
		{"missing secret", config.KrogerConfig{ClientID: "client", CartTokenKey: validKey}, "requires client ID and secret"},
		{"invalid base64", config.KrogerConfig{ClientID: "client", ClientSecret: "secret", CartTokenKey: "!"}, "base64-encoded 32-byte key"},
		{"wrong key length", config.KrogerConfig{ClientID: "client", ClientSecret: "secret", CartTokenKey: base64.StdEncoding.EncodeToString([]byte("short"))}, "base64-encoded 32-byte key"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			routes := http.NewServeMux()
			err := NewFactory(&config.Config{Kroger: tt.cfg}).RegisterOrders(routes, orderingTestOptions())
			require.ErrorContains(t, err, tt.want)
			response := httptest.NewRecorder()
			routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/kroger/callback", nil))
			assert.Equal(t, http.StatusNotFound, response.Code)
		})
	}
}

func TestRegisterOrdersHTTPRoutes(t *testing.T) {
	routes := http.NewServeMux()
	appRoutes := routing.Wrap(routes, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Order-Middleware", "applied")
			next.ServeHTTP(w, r)
		})
	})
	err := NewFactory(&config.Config{PublicOrigin: "https://careme.test", Kroger: config.KrogerConfig{ClientID: "client", ClientSecret: "secret", CartTokenKey: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))}}).RegisterOrders(appRoutes, orderingTestOptions())
	require.NoError(t, err)
	legacy := httptest.NewRecorder()
	routes.ServeHTTP(legacy, httptest.NewRequest(http.MethodPost, "/kroger/cart-transfers", nil))
	assert.Equal(t, http.StatusNotFound, legacy.Code)
	form := url.Values{"idempotency_key": {"list"}, "transfer_request": {`{"location":{"id":"70500874","name":"QFC","chain":"QFC"},"return_url":"/recipes?h=list","items":[{"id":"milk","name":"Milk"}]}`}}
	request := httptest.NewRequest(http.MethodPost, "/kroger/order-transfers", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	require.Equal(t, http.StatusSeeOther, response.Code)
	assert.Equal(t, "applied", response.Header().Get("X-Order-Middleware"))
	destination, err := url.Parse(response.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "client", destination.Query().Get("client_id"))
	assert.Equal(t, "https://careme.test/kroger/callback", destination.Query().Get("redirect_uri"))
	assert.Equal(t, "qfc", destination.Query().Get("banner"))
	callback := httptest.NewRecorder()
	routes.ServeHTTP(callback, httptest.NewRequest(http.MethodGet, "/kroger/callback", nil))
	assert.Equal(t, http.StatusBadRequest, callback.Code)
	assert.Equal(t, "applied", callback.Header().Get("X-Order-Middleware"))
}

func TestOrderViewMatchesConfiguredLocation(t *testing.T) {
	for _, scenario := range []struct {
		name, key, location string
		want                bool
	}{
		{"Kroger enabled", "configured", "70500874", true},
		{"Kroger disabled", "", "70500874", false},
		{"other provider", "configured", "walmart_123", false},
		{"unknown location", "configured", "unknown", false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			factory := NewFactory(&config.Config{Kroger: config.KrogerConfig{CartTokenKey: scenario.key}})
			view, err := factory.NewOrderViewBuilder(cache.NewInMemoryCache()).OrderView(t.Context(), ordertypes.OrderViewInput{UserID: "viewer", Location: locationtypes.Location{ID: scenario.location, Chain: "QFC"}})
			require.NoError(t, err)
			if scenario.want {
				require.NotNil(t, view)
				assert.Equal(t, "/kroger/order-transfers", view.TransferURL)
				assert.Equal(t, "Add to QFC cart", view.TransferLabel)
			} else {
				assert.Nil(t, view)
			}
		})
	}
}

func TestOrderViewBuilderUsesOrderingCache(t *testing.T) {
	c := cache.NewInMemoryCache()
	require.NoError(t, c.Put(t.Context(), "kroger_order_transfers/viewer/list", `{"status":"applied","cart_url":"https://www.qfc.com/cart"}`, cache.Unconditional()))
	builder := NewFactory(&config.Config{Kroger: config.KrogerConfig{CartTokenKey: "configured"}}).NewOrderViewBuilder(c)
	input := ordertypes.OrderViewInput{UserID: "viewer", ListKey: "list", Location: locationtypes.Location{ID: "70500874"}}
	view, err := builder.OrderView(t.Context(), input)
	require.NoError(t, err)
	assert.Equal(t, "https://www.qfc.com/cart", view.ReviewCartURL)
	input.UserID = "someone-else"
	view, err = builder.OrderView(t.Context(), input)
	require.NoError(t, err)
	assert.Empty(t, view.ReviewCartURL)
}

func TestLFMPreviewMockCart(t *testing.T) {
	options := orderingTestOptions()
	routes := http.NewServeMux()
	factory := NewFactory(&config.Config{PublicOrigin: "https://preview.careme.test"})
	require.NoError(t, factory.RegisterOrders(routes, options))
	builder := factory.NewOrderViewBuilder(options.Cache)
	const path = "/lfm/mock/order-transfers"
	input := ordertypes.OrderViewInput{
		UserID: "mock-clerk-user-id", ListKey: "shopping-list",
		Items:     []ai.ShoppingItem{{ProductID: "apple", Name: "Apples", Buy: new(float64(1.5))}},
		ReturnURL: "/recipes?h=shopping-list",
	}
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"idempotency_key": {input.ListKey}, "transfer_request": {body}}
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}
	for _, id := range []string{"lfm_farmstandlocalfoods", "lfm_unknown", "70500874"} {
		input.Location.ID = id
		view, err := builder.OrderView(t.Context(), input)
		require.NoError(t, err)
		assert.Nil(t, view, id)
		body, err := json.Marshal(ordertypes.TransferRequest{Location: input.Location, Items: input.Items, ReturnURL: input.ReturnURL})
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, post(string(body)).Code, id)
	}
	for _, id := range []string{"localfoodmarektplace_localyokels", "lfm_highcountryfoodhub", "lfm_redhills", "lfm_wfm2go", "lfm_dreamingoutloudwholesale"} {
		input.Location.ID = id
		view, err := builder.OrderView(t.Context(), input)
		require.NoError(t, err)
		require.NotNil(t, view, id)
		assert.Equal(t, path, view.TransferURL)
		assert.Equal(t, "Add to mock cart", view.TransferLabel)
	}
	view, err := builder.OrderView(t.Context(), input)
	require.NoError(t, err)
	result := post(view.TransferRequestJSON)
	require.Equal(t, http.StatusSeeOther, result.Code)
	assert.Equal(t, path+"/shopping-list", result.Header().Get("Location"))
	view, err = builder.OrderView(t.Context(), input)
	require.NoError(t, err)
	require.NotNil(t, view)
	assert.Equal(t, result.Header().Get("Location"), view.ReviewCartURL)
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, httptest.NewRequest(http.MethodGet, view.ReviewCartURL, nil))
	require.Equal(t, http.StatusOK, w.Code)
	var transfer ordertypes.Transfer
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &transfer))
	assert.Equal(t, []ordertypes.TransferItem{{ProductID: "apple", Name: "Apples", AcceptedQuantity: 2}}, transfer.Items)
	// The global mock has separate state even if it shares the same cache.
	global := NewFactory(&config.Config{Mocks: config.MockConfig{Enable: true}})
	view, err = global.NewOrderViewBuilder(options.Cache).OrderView(t.Context(), input)
	require.NoError(t, err)
	assert.Equal(t, "/mock/order-transfers", view.TransferURL)
}

func TestLFMOrderingAbsentInProduction(t *testing.T) {
	factory := NewFactory(&config.Config{PublicOrigin: "https://careme.cooking/"})
	options := orderingTestOptions()
	routes := http.NewServeMux()
	require.NoError(t, factory.RegisterOrders(routes, options))
	input := ordertypes.OrderViewInput{UserID: "viewer", ListKey: "list", Location: locationtypes.Location{ID: "lfm_redhills"}}
	view, err := factory.NewOrderViewBuilder(options.Cache).OrderView(t.Context(), input)
	require.NoError(t, err)
	assert.Nil(t, view)
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/lfm/mock/order-transfers", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)
}
