package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/config"
	"careme/internal/httpx"
	"careme/internal/locations"
	"careme/internal/recipes"
	"careme/internal/recipes/status"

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
	if scenario == "journey" {
		srv, path = newTestServer(t), "/"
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

func newShoppingPollServer(t *testing.T, name string) (*httptest.Server, string) {
	t.Helper()
	scenarios := map[string]struct{ completeOnPoll, freshOnPoll int32 }{
		"session-valid":           {completeOnPoll: 1, freshOnPoll: 1},
		"session-after-final":     {completeOnPoll: 1, freshOnPoll: 2},
		"session-during-progress": {completeOnPoll: 2, freshOnPoll: 2},
		"guest":                   {completeOnPoll: 1},
		"session-after-retry":     {completeOnPoll: 2, freshOnPoll: 4},
	}
	scenario, ok := scenarios[name]
	require.True(t, ok, "unknown shopping poll scenario %q", name)

	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	cfg.Clerk.PublishableKey = "pk_test_shopping"
	store := cache.NewInMemoryCache()
	mux := newTestWebMux(t, cfg, store, shoppingSessionAuth{auth.Mock(cfg), scenario.freshOnPoll > 0})
	params := recipes.DefaultParams(&locations.Location{ID: "70000123", Name: "Test Store"}, time.Now())
	hash := params.Hash()
	recipe := ai.Recipe{Title: "Braised beans", Instructions: []string{"Simmer the beans."}, OriginHash: hash}
	recipeStore := recipes.IO(store)
	require.NoError(t, recipeStore.SaveParams(t.Context(), params))
	require.NoError(t, recipeStore.SaveRecipe(t.Context(), recipe))
	generation := status.NewStore(store)
	require.NoError(t, generation.Start(t.Context(), hash, status.InitialMessage))
	require.NoError(t, generation.Plan(t.Context(), hash, []ai.RecipePlan{{DishFormat: "stew"}}))

	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/recipes" {
			var poll int32 // The initial document precedes poll 1.
			if httpx.IsHTMX(r) {
				poll = polls.Add(1)
				var err error
				switch {
				case poll < scenario.completeOnPoll:
					err = generation.RecipeReady(r.Context(), hash, 0, recipe.ComputeHash())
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
