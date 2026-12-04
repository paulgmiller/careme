package main

import (
	"context"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/campaigns"
	"careme/internal/config"
	"careme/internal/farmersmarket"
	"careme/internal/locations"
	"careme/internal/providerregistry"
	"careme/internal/recipes"
	"careme/internal/recipes/critique"
	"careme/internal/recipes/status"
	"careme/internal/routing"
	"careme/internal/static"
	"careme/internal/templates"
	"careme/internal/users"

	"golang.org/x/net/html"
)

type fakeProduceScorer struct{}

type cartTestShoppingMerger struct{}

func (cartTestShoppingMerger) MergeShoppingQuantities(_ context.Context, ingredients []ai.Ingredient, _ []ai.InputIngredient) ([]ai.ShoppingItem, error) {
	// The mock recipes contain pantry ingredients only. Include a matched product
	// explicitly so this end-to-end test exercises the native cart form too.
	items := []ai.ShoppingItem{{ProductID: "test-groceries", Name: "Test groceries", Buy: new(float64(1))}}
	for _, ingredient := range ingredients {
		items = append(items, ai.ShoppingItem{Name: ingredient.Name, Needed: ingredient.Quantity})
	}
	return items, nil
}

func (fakeProduceScorer) ProduceScore(_ context.Context, loc locations.Location) *int {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(loc.ID))
	score := int(hash.Sum32()%99) + 1
	return &score
}

func TestMockServerReady(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()

	resp := mustGet(t, srv.Client(), srv.URL+"/ready")
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected /ready to return 200 OK, got %d", resp.StatusCode)
	}
}

func TestHomeShowsFavoriteStoreChefNotesEvenWhenNameLookupFails(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()

	client := newTestClient(t)
	_ = mustPostFormBody(t, client, srv.URL+"/user", url.Values{
		"favorite_store": {"70500874"},
	})

	body := mustGetBody(t, client, srv.URL+"/")
	if !strings.Contains(body, "Favorite store") {
		t.Fatalf("expected favorite store card on home page, got body: %s", body)
	}
	if !strings.Contains(body, `method="POST" action="/recipes"`) ||
		!strings.Contains(body, `name="location" value="70500874"`) {
		t.Fatalf("expected home page recipe form for favorite store, got body: %s", body)
	}
	if !strings.Contains(body, "Chef notes") {
		t.Fatalf("expected chef notes toggle on home page, got body: %s", body)
	}
	if !strings.Contains(body, `name="instructions"`) {
		t.Fatalf("expected home page chef notes form, got body: %s", body)
	}
}

func TestHomeRoutesAreExplicit(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()

	client := newTestClient(t)

	for _, path := range []string{"/", "/index.html", "/index.htm"} {
		resp := mustGet(t, client, srv.URL+path)
		body := readAll(t, resp.Body)
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d: %s", path, resp.StatusCode, body)
		}
		requireValidHTML(t, path, resp.Header.Get("Content-Type"), body)
	}

	resp := mustGet(t, client, srv.URL+"/foobar")
	body := readAll(t, resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("failed to close response body: %v", err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /foobar expected 404, got %d: %s", resp.StatusCode, body)
	}
}

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()

	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	return httptest.NewServer(newTestWebMux(t, cfg, cache.NewInMemoryCache(), auth.Mock(cfg)))
}

func newTestWebMux(t *testing.T, cfg *config.Config, cacheStore cache.ListCache, mockAuth auth.AuthClient) *http.ServeMux {
	t.Helper()
	err := templates.Init(cfg) // initialize templates so they don't hit the file system during tests
	if err != nil {
		t.Fatalf("failed to create templates %v", err)
	}

	userStorage := users.NewStorage(cacheStore)
	postJobs := recipes.PostRecipeJobs{recipes.NewRecipeImageGenerator(recipes.NewImageStore(cacheStore), recipes.NewMockImageGen()), recipes.NewMockWineGenerator(cacheStore)}

	backgroundJobs := postJobs.Background()
	t.Cleanup(backgroundJobs.Wait)
	generator := recipes.NewMockGenerator(recipes.IO(cacheStore), critique.NewMock(cacheStore), status.NewStore(cacheStore), backgroundJobs)
	centroids := locations.LoadCentroids()
	locationBackends, err := providerregistry.NewFactory(cfg).NewLocationBackends(centroids)
	if err != nil {
		t.Fatalf("failed to create location server: %v", err)
	}
	locationStorage, err := locations.New(cacheStore, centroids, locationBackends)
	if err != nil {
		t.Fatalf("failed to create location server: %v", err)
	}

	rootMux := http.NewServeMux()
	appRoutes := routing.Wrap(rootMux, func(h http.Handler) http.Handler {
		return mockAuth.WithAuthHTTP(appMiddleware(h))
	})
	infraRoutes := routing.Wrap(rootMux, baseMiddleware)
	static.Register(infraRoutes)
	locationServer := locations.NewServer(locationStorage, centroids, userStorage, fakeProduceScorer{})
	locationServer.Register(appRoutes, mockAuth)
	utfactory := users.FakeUnsubscribeTokenFactory()
	users.NewHandler(userStorage, locationStorage, mockAuth, utfactory, "http://example.com").Register(appRoutes)
	recipeHandler, err := recipes.NewHandler(cfg, userStorage, generator, locationStorage, cacheStore, recipes.NewImageStore(cacheStore), recipes.NewMockImageGen(), mockAuth, cartTestShoppingMerger{}, providerregistry.NewFactory(cfg).NewOrderViewBuilder(cacheStore))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(recipeHandler.Wait)
	recipeHandler.Register(appRoutes)
	if err := providerregistry.NewFactory(cfg).RegisterOrders(appRoutes, providerregistry.OrderOptions{Cache: cacheStore, Auth: mockAuth}); err != nil {
		t.Fatal(err)
	}
	farmersMarketStore := farmersmarket.NewStore(cacheStore)
	farmersMarketUploader := farmersmarket.NewUploader(farmersMarketStore)
	farmersmarket.NewHandler(farmersMarketUploader, cacheStore, mockAuth, farmersmarket.MockExtractor{}).Register(appRoutes)
	campaigns.Register(appRoutes, userStorage, mockAuth)
	home{userStorage, locationStorage, mockAuth}.register(appRoutes)

	ro := &readyOnce{}
	ro.add(locationServer)

	infraRoutes.Handle("/ready", ro)

	return rootMux
}

func newTestClient(t *testing.T) *http.Client {
	return &http.Client{}
}

func mustGet(t *testing.T, client *http.Client, url string) *http.Response {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s failed: %v", url, err)
	}
	return resp
}

func mustGetBody(t *testing.T, client *http.Client, url string) string {
	t.Helper()
	resp := mustGet(t, client, url)
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body := readAll(t, resp.Body)
		t.Fatalf("GET %s expected 200, got %d: %s", url, resp.StatusCode, body)
	}
	body := readAll(t, resp.Body)
	requireValidHTML(t, url, resp.Header.Get("Content-Type"), body)
	return body
}

func mustPostFormBody(t *testing.T, client *http.Client, targetURL string, data url.Values) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(data.Encode()))
	if err != nil {
		t.Fatalf("POST %s failed to build request: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", targetURL, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body := readAll(t, resp.Body)
		t.Fatalf("POST %s expected 200, got %d: %s", targetURL, resp.StatusCode, body)
	}
	body := readAll(t, resp.Body)
	requireValidHTML(t, targetURL, resp.Header.Get("Content-Type"), body)
	return body
}

func extractHiddenValue(t *testing.T, body, name string) string {
	t.Helper()
	re := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`)
	match := re.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("expected hidden input %q in page", name)
	}
	return match[1]
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("failed to read response body: %v", err)
	}
	return string(data)
}

func requireValidHTML(t *testing.T, url, contentType, body string) {
	t.Helper()
	if strings.TrimSpace(body) == "" {
		t.Fatalf("GET %s returned empty body", url)
	}
	if contentType != "" && !strings.Contains(strings.ToLower(contentType), "text/html") {
		t.Fatalf("GET %s expected HTML content-type, got %q", url, contentType)
	}
	if !strings.Contains(strings.ToLower(body), "<html") {
		t.Fatalf("GET %s expected HTML body, missing <html> tag", url)
	}
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("GET %s returned invalid HTML: %v", url, err)
	}
	if !hasElement(doc, "body") {
		t.Fatalf("GET %s expected HTML body element", url)
	}
}

func hasElement(n *html.Node, name string) bool {
	if n.Type == html.ElementNode && n.Data == name {
		return true
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if hasElement(child, name) {
			return true
		}
	}
	return false
}
