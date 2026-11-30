package recipes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"careme/internal/config"
	"careme/internal/locations"
	"careme/internal/static"
	"careme/internal/templates"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShoppingPollRecoversSession(t *testing.T) {
	chrome, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("browser regression test requires Google Chrome")
	}
	cfg := &config.Config{}
	cfg.Clerk.PublishableKey = "pk_test_shopping"
	require.NoError(t, templates.Init(cfg))
	t.Cleanup(func() { require.NoError(t, templates.Init(&config.Config{})) })

	for _, tc := range []struct {
		name          string
		clerkSignedIn bool
		acceptCookie  bool
		clerkDelayMS  int
		guestProgress bool
		wantPolls     int32
	}{
		{name: "signed in", clerkSignedIn: true, acceptCookie: true, wantPolls: 2},
		{name: "Clerk loads after final poll", clerkSignedIn: true, acceptCookie: true, clerkDelayMS: 1500, wantPolls: 2},
		{name: "session recovers during progress", clerkSignedIn: true, acceptCookie: true, guestProgress: true, wantPolls: 2},
		{name: "guest", wantPolls: 1},
		{name: "server still sees guest", clerkSignedIn: true, guestProgress: true, wantPolls: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := DefaultParams(&locations.Location{ID: "70000123", Name: "Test Store"}, time.Now())
			var pages, polls atomic.Int32
			mux := http.NewServeMux()
			static.Register(mux)
			mux.HandleFunc("/test-clerk/", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/javascript")
				_, err := fmt.Fprintf(w, `window.Clerk = {
					isSignedIn: %t,
					load: () => new Promise(resolve => setTimeout(resolve, %d)),
					session: { getToken: async ({skipCache}) => {
						if (!skipCache) throw new Error("expected a fresh token");
						const page = document.documentElement.dataset;
						page.refreshes = Number(page.refreshes || 0) + 1;
						document.cookie = "test-session=fresh; path=/";
						return "fresh";
					} }
				};`, tc.clerkSignedIn, tc.clerkDelayMS)
				assert.NoError(t, err)
			})
			mux.HandleFunc("/recipes", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("h") != params.Hash() {
					http.Error(w, "lost shopping list hash", http.StatusBadRequest)
					return
				}
				fragment := isShoppingPoll(r)
				generating := !fragment
				signedIn := tc.clerkSignedIn
				if fragment {
					generating = polls.Add(1) == 1 && tc.guestProgress
					cookie, err := r.Cookie("test-session")
					signedIn = tc.acceptCookie && err == nil && cookie.Value == "fresh"
				} else {
					pages.Add(1)
				}
				page := httptest.NewRecorder()
				writeShoppingListPage(r.Context(), page, shoppingListViewInput{
					params: params, hash: params.Hash(), list: list, currentUser: renderTestUser(signedIn),
					progress: shoppingProgress{Generating: generating, Fragment: fragment},
				})
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(page.Code)
				_, err := fmt.Fprint(w, strings.Replace(page.Body.String(), "https://cdn.jsdelivr.net/npm/@clerk/", "/test-clerk/", 1))
				assert.NoError(t, err)
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)

			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			dom, err := exec.CommandContext(ctx, chrome, "--headless", "--no-sandbox", "--disable-gpu",
				"--user-data-dir="+t.TempDir(), "--dump-dom", "--virtual-time-budget=5000",
				srv.URL+"/recipes?h="+params.Hash()).Output()
			require.NoError(t, err)
			assert.EqualValues(t, 1, pages.Load(), "recovery must preserve the open document")
			assert.Equal(t, tc.wantPolls, polls.Load())
			if tc.clerkSignedIn {
				assert.Contains(t, string(dom), `data-refreshes="1"`)
			} else {
				assert.NotContains(t, string(dom), `data-refreshes=`)
			}
			assert.Contains(t, string(dom), `hx-post="/recipe/`+list.Recipes[0].ComputeHash()+`/save"`)
			assert.Equal(t, tc.acceptCookie, strings.Contains(string(dom), `hx-post="/recipe/`+list.Recipes[0].ComputeHash()+`/dismiss"`))
		})
	}
}
