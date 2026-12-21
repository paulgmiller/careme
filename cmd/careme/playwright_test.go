package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/campaigns"
	"careme/internal/config"
	"careme/internal/farmersmarket"
	"careme/internal/httpx"
	"careme/internal/locations"
	"careme/internal/logsetup"
	"careme/internal/providerregistry"
	"careme/internal/recipes"
	"careme/internal/recipes/critique"
	"careme/internal/recipes/status"
	"careme/internal/routing"
	"careme/internal/static"
	"careme/internal/templates"
	"careme/internal/users"

	"github.com/stretchr/testify/require"
)

// TestPlaywrightServer is the entry point for the Playwright fixture's child
// process. Closing stdin releases its listener and waits for background jobs.
func TestPlaywrightServer(t *testing.T) {
	scenario := os.Getenv("CAREME_PLAYWRIGHT_SCENARIO")
	if scenario == "" {
		t.Skip("started by the Playwright test fixture")
	}
	var srv *httptest.Server
	var path string
	if scenario == "journey" || scenario == "pending-menu" {
		srv, path = newTestServer(t, scenario), "/"
	} else {
		srv, path = newShoppingPollServer(t, scenario)
	}
	defer srv.Close()
	_, err := fmt.Printf("PLAYWRIGHT_URL=%s%s\n", srv.URL, path)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, os.Stdin)
	require.NoError(t, err)
}

type shoppingSessionAuth struct {
	auth.AuthClient
	signedIn bool
}

func (a shoppingSessionAuth) GetUserIDFromRequest(r *http.Request) (string, bool) {
	if !a.signedIn {
		return "", false
	}
	if httpx.IsHTMX(r) {
		cookie, err := r.Cookie("test-session")
		if err != nil || cookie.Value != "fresh" {
			return "", false
		}
	}
	return a.AuthClient.GetUserIDFromRequest(r)
}

func (a shoppingSessionAuth) WithAuthHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, ok := a.GetUserIDFromRequest(r); ok {
			r = r.WithContext(logsetup.WithUserID(r.Context(), user))
		}
		next.ServeHTTP(w, r)
	})
}

func newShoppingPollServer(t *testing.T, name string) (*httptest.Server, string) {
	t.Helper()
	scenarios := map[string]struct{ completeOnPoll, freshOnPoll int32 }{
		"session-valid":           {completeOnPoll: 1, freshOnPoll: 1},
		"session-after-final":     {completeOnPoll: 1, freshOnPoll: 2},
		"session-during-progress": {completeOnPoll: 2, freshOnPoll: 2},
		"guest":                   {completeOnPoll: 1},
		"stale-during-progress":   {completeOnPoll: 2, freshOnPoll: 3},
	}
	scenario, ok := scenarios[name]
	require.True(t, ok, "unknown shopping poll scenario %q", name)

	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	cfg.Clerk.PublishableKey = "pk_test_shopping"
	store := cache.NewInMemoryCache()
	mux := newPlaywrightHandler(t, cfg, store, shoppingSessionAuth{auth.Mock(cfg), scenario.freshOnPoll > 0}, name)
	params := recipes.DefaultParams(&locations.Location{ID: "70000123", Name: "Test Store"}, time.Now())
	hash := params.Hash()
	mealID := status.ID(hash, "beans")
	recipe := ai.Recipe{GenerationID: mealID, Title: "Braised beans", Instructions: []string{"Simmer the beans."}, OriginHash: hash}
	recipeStore := recipes.IO(store)
	require.NoError(t, recipeStore.SaveParams(t.Context(), params))
	generation := status.NewStore(store)
	require.NoError(t, generation.Start(t.Context(), hash, status.InitialMessage))

	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/recipes" {
			var poll int32 // The initial document precedes poll 1.
			if httpx.IsHTMX(r) {
				poll = polls.Add(1)
				var err error
				switch {
				case poll < scenario.completeOnPoll:
					err = generation.Update(r.Context(), hash, "Preparing recipes")
				case poll == scenario.completeOnPoll:
					err = recipeStore.SaveShoppingList(r.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, hash)
				}
				if err != nil {
					t.Errorf("prepare shopping poll %d: %v", poll, err)
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			// Set-Cookie on this response takes effect on the next browser request.
			if poll+1 == scenario.freshOnPoll {
				http.SetCookie(w, &http.Cookie{Name: "test-session", Value: "fresh", Path: "/"})
			}
		}
		mux.ServeHTTP(w, r)
	}))
	return srv, "/recipes?h=" + hash
}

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

func newTestServer(t *testing.T, scenario string) *httptest.Server {
	t.Helper()

	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	return httptest.NewServer(newPlaywrightHandler(t, cfg, cache.NewInMemoryCache(), auth.Mock(cfg), scenario))
}

// The redirected GET must see generation in progress even if CI delays navigation.
type browserGenerationStatus struct {
	*status.Store
	progressPageServed <-chan struct{}
	reviewReleased     <-chan struct{}
}

func (s browserGenerationStatus) RecipeReady(ctx context.Context, id, hash string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.reviewReleased:
		return s.Store.RecipeReady(ctx, id, hash)
	}
}

func (s browserGenerationStatus) Plan(ctx context.Context, hash string, plans []ai.RecipePlan) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.progressPageServed:
		return s.Store.Plan(ctx, hash, plans)
	}
}

func newPlaywrightHandler(t *testing.T, cfg *config.Config, cacheStore cache.ListCache, mockAuth auth.AuthClient, scenario string) http.Handler {
	t.Helper()
	err := templates.Init(cfg) // initialize templates so they don't hit the file system during tests
	if err != nil {
		t.Fatalf("failed to create templates %v", err)
	}

	userStorage := users.NewStorage(cacheStore)
	postJobs := recipes.PostRecipeJobs{recipes.NewRecipeImageGenerator(recipes.NewImageStore(cacheStore), recipes.NewMockImageGen()), recipes.NewMockWineGenerator(cacheStore)}

	backgroundJobs := postJobs.Background()
	t.Cleanup(backgroundJobs.Wait)
	progressPageServed := make(chan struct{})
	releaseGenerator := sync.OnceFunc(func() { close(progressPageServed) })
	reviewReleased := make(chan struct{})
	releaseReview := sync.OnceFunc(func() { close(reviewReleased) })
	progress := browserGenerationStatus{status.NewStore(cacheStore), progressPageServed, reviewReleased}
	generator := recipes.NewMockGenerator(recipes.IO(cacheStore), critique.NewMock(cacheStore), progress, backgroundJobs)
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

	t.Cleanup(releaseGenerator)
	t.Cleanup(releaseReview)
	if scenario == "pending-menu" {
		rootMux.HandleFunc("POST /test/release-review", func(w http.ResponseWriter, r *http.Request) {
			releaseReview()
			w.WriteHeader(http.StatusNoContent)
		})
	} else {
		releaseReview()
	}
	handler := rootMiddleware(mockAuth, rootMux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
		if r.Method == http.MethodGet && r.URL.Path == "/recipes" && r.URL.Query().Has("h") {
			releaseGenerator()
		}
	})
}
