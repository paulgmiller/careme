package main

import (
	"context"
	"encoding/json"
	"hash/fnv"
	stdhtml "html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/campaigns"
	"careme/internal/config"
	"careme/internal/farmersmarket"
	"careme/internal/locations"
	ordertypes "careme/internal/orders/types"
	"careme/internal/providerregistry"
	"careme/internal/recipes"
	"careme/internal/recipes/critique"
	"careme/internal/recipes/status"
	"careme/internal/routing"
	"careme/internal/static"
	"careme/internal/templates"
	"careme/internal/users"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

// Hold review until both menus have been published so the test cannot race
// the mock generator's completion.
type gatedReview struct {
	*status.Store
	release <-chan struct{}
}

func (g gatedReview) RecipeReady(ctx context.Context, id, hash string) error {
	if g.release != nil {
		<-g.release
	}
	return g.Store.RecipeReady(ctx, id, hash)
}

func TestWebHideAndRegenerateDuringGeneration(t *testing.T) {
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	srv := newTestServerWithReviewGate(t, gate)
	defer srv.Close()
	client := newTestClient(t)
	location := extractLocationID(t, mustGetBody(t, client, srv.URL+"/locations?zip=90005"))
	initial := mustStartRecipeGeneration(t, client, srv.URL+"/recipes", url.Values{"location": {location}})

	// Wait for the actual Hide buttons and chef form, before any reviewed recipes.
	waitForMenu := func(target string, generating bool) string {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			body := mustGetBody(t, client, target)
			if isGenerationProgress(body) == generating && strings.Contains(body, `id="regenerateForm"`) {
				return body
			}
			require.True(t, time.Now().Before(deadline), "timed out waiting for the chef form")
			time.Sleep(25 * time.Millisecond)
		}
	}

	body := waitForMenu(initial, true)
	hash, original := extractRecipesHash(t, body), hideMealIDs(body)
	require.Len(t, original, 3)
	hidden := mustPostFormBodyHTMX(t, client, srv.URL+hideActions.FindStringSubmatch(body)[1], nil)
	require.Contains(t, hidden, "/recipes/"+original[0]+"/restore?h="+hash)
	require.True(t, isGenerationProgress(hidden))
	redirect := mustPostFormRedirectHTMX(t, client, srv.URL+"/recipes/"+hash+"/regenerate", url.Values{"instructions": {"make it vegetarian"}})
	next := waitForMenu(srv.URL+redirect, true)
	nextHash, pending := extractRecipesHash(t, next), hideMealIDs(next)
	require.NotEqual(t, hash, nextHash)
	require.Len(t, pending, 3)
	require.NotContains(t, pending, original[0])
	require.Subset(t, pending, original[1:])

	release()
	finished := waitForMenu(srv.URL+redirect, false)
	require.ElementsMatch(t, pending, hideMealIDs(finished))
	require.Len(t, extractRecipeHashes(t, finished), 3)
}

var hideActions = regexp.MustCompile(`hx-post="(/recipes/([^/"]+)/hide[?]h=[^"]+)"`)

func hideMealIDs(body string) []string {
	matches := hideActions.FindAllStringSubmatch(body, -1)
	ids := make([]string, len(matches))
	for i, match := range matches {
		ids[i] = match[2]
	}
	return ids
}

func TestWebEndToEndFlowWithMocks(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()

	client := newTestClient(t)
	resp := mustGet(t, client, srv.URL+"/ready") // our readiness probe works even with mocks?
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected /ready to return 200 OK, got %d", resp.StatusCode)
	}

	// Step 1: query locations for 90005 and find a recipe-generation form.
	locationsBody := mustGetBody(t, client, srv.URL+"/locations?zip=90005")
	locationID := extractLocationID(t, locationsBody)

	// Step 2: start generation with POST and follow its GET status page until recipes render.
	initialRecipesURL := mustStartRecipeGeneration(t, client, srv.URL+"/recipes", url.Values{
		"location": {locationID},
	})
	_, recipesBody := followUntilRecipes(t, client, initialRecipesURL, true /*expectProgress*/)

	// Step 3: choose one recipe to keep.
	recipesHash := extractRecipesHash(t, recipesBody)
	recipeHashes := extractRecipeHashes(t, recipesBody)
	if len(recipeHashes) < 3 {
		t.Fatalf("expected at least 3 recipes, got %d", len(recipeHashes))
	}

	savedHash := recipeHashes[0]
	// Step 2b: load a shared recipe page directly.
	_ = mustGetBody(t, client, srv.URL+"/recipe/"+url.PathEscape(savedHash))
	dismissedHashes := recipeHashes[1:3]

	// Step 4: use the menu's Hide actions. Profile Save is independent.
	hide := hideActions.FindAllStringSubmatch(recipesBody, -1)
	if len(hide) != len(recipeHashes) {
		t.Fatalf("expected one Hide action per recipe, got %d", len(hide))
	}
	for _, action := range hide[1:] {
		_ = mustPostFormBodyHTMX(t, client, srv.URL+action[1], url.Values{})
	}

	// Step 5: finalize using server-side selection.
	finalizeURL := srv.URL + "/recipes/" + url.PathEscape(recipesHash) + "/finalize"
	finalizeRedirect := mustPostFormRedirectHTMX(t, client, finalizeURL, url.Values{})
	if !strings.HasPrefix(finalizeRedirect, "/recipes?") {
		t.Fatalf("expected finalize redirect to /recipes, got %q", finalizeRedirect)
	}
	_, finalizedBody := followUntilRecipes(t, client, srv.URL+finalizeRedirect, false /*expectProgress*/)
	recipeHashes = extractRecipeHashes(t, finalizedBody)
	if len(recipeHashes) != 1 {
		t.Fatalf("expected finalized page to show 1 recipe, got %d", len(recipeHashes))
	}
	if recipeHashes[0] != savedHash {
		t.Fatalf("expected finalized recipe to be %s, got %s", savedHash, recipeHashes[0])
	}
	savedTitle := extractRecipeTitleForHash(t, finalizedBody, savedHash)
	for _, dismissed := range dismissedHashes {
		if recipeHashes[0] == dismissed {
			t.Fatalf("finalized recipe %s was in dismissed list", dismissed)
		}
	}

	// Submit the native form and follow the redirect to the mock cart.
	form := url.Values{
		"idempotency_key":  {stdhtml.UnescapeString(extractHiddenValue(t, finalizedBody, "idempotency_key"))},
		"transfer_request": {stdhtml.UnescapeString(extractHiddenValue(t, finalizedBody, "transfer_request"))},
	}
	postCart := func() ordertypes.Transfer {
		t.Helper()
		response, err := client.PostForm(srv.URL+"/mock/order-transfers", form)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("mock cart returned %d", response.StatusCode)
		}
		var result ordertypes.Transfer
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	transfer := postCart()
	transferredBody := mustGetBody(t, client, srv.URL+finalizeRedirect)
	if !strings.Contains(transferredBody, "Review cart") || strings.Contains(transferredBody, `name="transfer_request"`) {
		t.Fatalf("expected saved cart link to replace transfer form: %s", transferredBody)
	}
	var input ordertypes.TransferRequest
	if err := json.Unmarshal([]byte(form.Get("transfer_request")), &input); err != nil {
		t.Fatal(err)
	}
	if transfer.Status != ordertypes.TransferApplied || len(transfer.Items) != len(input.Items) {
		t.Fatalf("unexpected mock cart: %+v", transfer)
	}
	for i, item := range transfer.Items {
		if item.ProductID != input.Items[i].ProductID || item.AcceptedQuantity != 1 || item.RejectedQuantity != 0 {
			t.Fatalf("unexpected mock item result: %+v", item)
		}
	}
	// Reposting the native form reuses its result.
	repeated := postCart()
	if !reflect.DeepEqual(transfer, repeated) {
		t.Fatalf("duplicate submission changed mock cart: %+v", repeated)
	}

	// Step 6: ask a question on the finalized single recipe page.
	question := "Can I use skirt steak instead?"
	responseID := extractHiddenValue(t, mustGetBody(t, client, srv.URL+"/recipe/"+url.PathEscape(savedHash)), "response_id")
	questionURL := srv.URL + "/recipe/" + url.PathEscape(savedHash) + "/question"
	questionBody := mustPostFormBodyHTMX(t, client, questionURL, url.Values{
		"response_id":  {responseID},
		"question":     {question},
		"recipe_title": {savedTitle},
	})
	if !strings.Contains(questionBody, question) {
		t.Fatalf("expected question thread to include question %q", question)
	}
	expectedPrompt := "Regarding " + savedTitle + ": " + question
	if !strings.Contains(questionBody, "Mock answer: "+expectedPrompt) {
		t.Fatalf("expected question thread to include mock answer for %q", expectedPrompt)
	}

	// Step 7: submit cooked feedback and ensure it persists on the recipe page.
	feedbackURL := srv.URL + "/recipe/" + url.PathEscape(savedHash) + "/feedback"
	feedbackComment := "Turned out great. Next time add more lime."
	feedbackBody := mustPostFormBodyHTMX(t, client, feedbackURL, url.Values{
		"cooked":   {"true"},
		"stars":    {"4"},
		"feedback": {feedbackComment},
	})
	if !strings.Contains(feedbackBody, "Saved") {
		t.Fatalf("expected feedback response to include saved confirmation, got: %s", feedbackBody)
	}

	recipeBody := mustGetBody(t, client, srv.URL+"/recipe/"+url.PathEscape(savedHash))
	if !strings.Contains(recipeBody, feedbackComment) {
		t.Fatalf("expected recipe page to contain saved feedback comment %q", feedbackComment)
	}
	if !strings.Contains(recipeBody, `data-initial-stars="4"`) {
		t.Fatalf("expected recipe page to persist stars value, got body: %s", recipeBody)
	}

	// Step 8: change cooking preferences, then regenerate from the finalized page.
	// The redirect must use the same hash as the generation started with those preferences.
	_ = mustPostFormBody(t, client, srv.URL+"/user", url.Values{
		"directive": {"No shellfish"},
	})
	finalizedBody = mustGetBody(t, client, srv.URL+finalizeRedirect)
	regenerateHash := extractRecipesHash(t, finalizedBody)
	regenerateURL := srv.URL + "/recipes/" + url.PathEscape(regenerateHash) + "/regenerate"
	regenerateRedirect := mustPostFormRedirectHTMX(t, client, regenerateURL, url.Values{
		"instructions": {"make it vegetarian"},
	})
	redirectURL, err := url.Parse(regenerateRedirect)
	if err != nil {
		t.Fatalf("invalid regeneration redirect %q: %v", regenerateRedirect, err)
	}
	newHash := redirectURL.Query().Get("h")
	if newHash == "" || newHash == regenerateHash {
		t.Fatalf("expected regeneration redirect with a new hash, got %q", regenerateRedirect)
	}
	// The chef form is already usable during generation. Wait for polling to end.
	_, regenerated := followUntilRecipes(t, client, srv.URL+regenerateRedirect, true)
	if hashes := extractRecipeHashes(t, regenerated); len(hashes) != 2 || !slices.Contains(hashes, savedHash) {
		t.Fatalf("expected the saved recipe and one new meal, got %v", hashes)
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

func TestChefNotesReturnToStoreForm(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()
	client := srv.Client()
	search := "/locations?zip=90005"
	store := extractLocationID(t, mustGetBody(t, client, srv.URL+search))
	mustPostFormBody(t, client, srv.URL+"/user", url.Values{"favorite_store": {store}})
	draft := url.Values{"location": {store}, "chef_notes": {"Use beans & rice."}, "zip": {"90005"}, "instructions": {"Cook for two."}}
	for _, path := range []string{"/", "/locations"} {
		body := mustGetBody(t, client, srv.URL+path+"?"+draft.Encode())
		require.Contains(t, body, `id="chef-notes-`+store+`"`)
		assert.Equal(t, 1, strings.Count(body, "Use beans &amp; rice.</textarea>"))
		assert.Regexp(t, `type="checkbox"[^>]* checked`, body)
		assert.Contains(t, body, `method="POST" action="/recipes"`)
		if path == "/locations" {
			// Each store has two quick-build forms and an editable Chef notes form.
			assert.Equal(t, 2, strings.Count(body, `name="instructions" value="Use beans &amp; rice."`))
			assert.Equal(t, 2, strings.Count(body, `name="instructions" value="Cook for two."`))
			assert.Equal(t, 1, strings.Count(body, "Cook for two.</textarea>"))
		}
	}
	mustPostFormBody(t, client, srv.URL+"/user", url.Values{"favorite_store": {"70500874"}})
	resp := mustGet(t, client, srv.URL+"/?"+draft.Encode())
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	require.Equal(t, "/", resp.Request.URL.Path)
	body := readAll(t, resp.Body)
	assert.Contains(t, body, `id="chef-notes-70500874"`)
	assert.Contains(t, body, "Use beans &amp; rice.</textarea>")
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
	return newTestServerWithReviewGate(t, nil)
}

func newTestServerWithReviewGate(t *testing.T, release <-chan struct{}) *httptest.Server {
	t.Helper()

	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	mockAuth := auth.Mock(cfg)
	cacheStore := cache.NewInMemoryCache()
	err := templates.Init(cfg) // initialize templates so they don't hit the file system during tests
	if err != nil {
		t.Fatalf("failed to create templates %v", err)
	}

	userStorage := users.NewStorage(cacheStore)
	postJobs := recipes.PostRecipeJobs{recipes.NewRecipeImageGenerator(recipes.NewImageStore(cacheStore), recipes.NewMockImageGen()), recipes.NewMockWineGenerator(cacheStore)}

	backgroundJobs := postJobs.Background()
	t.Cleanup(backgroundJobs.Wait)
	generator := recipes.NewMockGenerator(recipes.IO(cacheStore), critique.NewMock(cacheStore), gatedReview{status.NewStore(cacheStore), release}, backgroundJobs)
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
	appRoutes := routing.Wrap(rootMux, updateSessionCookie)
	infraRoutes := rootMux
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
	campaigns.Register(appRoutes, userStorage, mockAuth, locationStorage, recipes.IO(cacheStore))
	home{userStorage, locationStorage, mockAuth}.register(appRoutes)

	ro := &readyOnce{}
	ro.add(locationServer)

	infraRoutes.Handle("/ready", ro)

	return httptest.NewServer(rootMiddleware(mockAuth, rootMux))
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

func mustPostFormBodyHTMX(t *testing.T, client *http.Client, targetURL string, data url.Values) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(data.Encode()))
	if err != nil {
		t.Fatalf("POST %s failed to build request: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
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
	return readAll(t, resp.Body)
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

func mustStartRecipeGeneration(t *testing.T, client *http.Client, targetURL string, data url.Values) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(data.Encode()))
	if err != nil {
		t.Fatalf("POST %s failed to build request: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	noRedirectClient := *client
	noRedirectClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", targetURL, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusSeeOther {
		body := readAll(t, resp.Body)
		t.Fatalf("POST %s expected %d, got %d: %s", targetURL, http.StatusSeeOther, resp.StatusCode, body)
	}
	location, err := resp.Location()
	if err != nil {
		t.Fatalf("POST %s returned an invalid redirect: %v", targetURL, err)
	}
	return location.String()
}

func mustPostFormRedirectHTMX(t *testing.T, client *http.Client, targetURL string, data url.Values) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(data.Encode()))
	if err != nil {
		t.Fatalf("POST %s failed to build request: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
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
	redirect := resp.Header.Get("HX-Redirect")
	if redirect == "" {
		t.Fatalf("POST %s expected HX-Redirect header", targetURL)
	}
	return redirect
}

func followUntilRecipes(t *testing.T, client *http.Client, startURL string, expectProgress bool) (string, string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	current := startURL
	sawProgress := false
	for {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for recipes page starting at %s", startURL)
		}

		resp := mustGet(t, client, current)

		body := readAll(t, resp.Body)
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}

		if isGenerationProgress(body) {
			sawProgress = true
			time.Sleep(100 * time.Millisecond)
			continue
		}

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected recipes page 200, got %d: %s", resp.StatusCode, body)
		}

		if sawProgress != expectProgress {
			t.Fatal("expected generation progress but never got it")
		}

		return current, body
	}
}

func isGenerationProgress(body string) bool {
	return strings.Contains(body, `hx-trigger="every 1s"`)
}

func extractLocationID(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`name="location" value="([^"]+)"`)
	match := re.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("expected locations page to include a recipe generation form")
	}
	return match[1]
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

func extractRecipeHashes(t *testing.T, body string) []string {
	t.Helper()
	re := regexp.MustCompile(`<a href="/recipe/([^"]+)"`)
	matches := re.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		t.Fatalf("expected recipe links in page")
	}
	seen := make(map[string]struct{})
	var hashes []string
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		if _, ok := seen[match[1]]; ok {
			continue
		}
		seen[match[1]] = struct{}{}
		hashes = append(hashes, match[1])
	}
	return hashes
}

func extractRecipeTitleForHash(t *testing.T, body, hash string) string {
	t.Helper()
	re := regexp.MustCompile(`<a href="/recipe/` + regexp.QuoteMeta(hash) + `"[^>]*>\s*([^<]+)\s*</a>`)
	match := re.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("expected finalized page to include title link for hash %q", hash)
	}
	return strings.TrimSpace(match[1])
}

func extractRecipesHash(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`/recipes/([^"/?]+)/regenerate`)
	match := re.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("expected recipes page to include regenerate form action hash")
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
