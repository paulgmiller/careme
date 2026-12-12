package recipes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"careme/internal/config"
	"careme/internal/httpx"
	"careme/internal/locations"
	"careme/internal/static"
	"careme/internal/templates"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShoppingPollWaitsForClerkCookie(t *testing.T) {
	chrome, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("requires Google Chrome")
	}

	cfg := &config.Config{}
	cfg.Clerk.PublishableKey = "pk_test_poll"
	require.NoError(t, templates.Init(cfg))
	t.Cleanup(func() { require.NoError(t, templates.Init(&config.Config{})) })

	for _, tc := range []struct {
		name     string
		signedIn bool
		session  string
		wantPoll bool
	}{
		{"renewed cookie", true, `{getToken: async () => "renewed"}`, true},
		{"signed out during generation", true, "null", false},
		{"refresh unavailable", true, `{getToken: async () => { throw new Error("offline"); }}`, false},
		{"guest page", false, "null", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultParams(&locations.Location{ID: "70000123", Name: "Test Store"}, time.Now())
			input := shoppingListViewInput{params: p, hash: p.Hash(), currentUser: renderTestUser(tc.signedIn)}
			input.progress = shoppingProgress{Generating: true, StatusMessage: "Preparing your recipes…"}
			page := httptest.NewRecorder()
			writeShoppingListPage(t.Context(), page, input)
			require.Equal(t, http.StatusOK, page.Code)
			document := strings.Replace(page.Body.String(), "https://cdn.jsdelivr.net/npm/@clerk/", "/test-clerk/", 1)
			var polls atomic.Int32
			mux := http.NewServeMux()
			static.Register(mux)
			mux.HandleFunc("/test-clerk/", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/javascript")
				_, _ = w.Write([]byte(`window.Clerk = { loaded: false, session: ` + tc.session + `,
					load: async function() { this.loaded = true; } };
					if (Clerk.session) setTimeout(() => { document.cookie = "__session=renewed; path=/"; }, 2500);`))
			})
			mux.HandleFunc("/recipes", func(w http.ResponseWriter, r *http.Request) {
				if !httpx.IsHTMX(r) {
					_, _ = w.Write([]byte(document))
					return
				}
				poll := polls.Add(1)
				cookie, err := r.Cookie("__session")
				authenticated := err == nil && cookie.Value == "renewed"
				assert.Equal(t, tc.signedIn, authenticated, "cookie on the actual HTMX poll")
				if poll == 1 {
					progress := input
					progress.progress.Fragment = true
					writeShoppingListPage(r.Context(), w, progress)
					return
				}
				complete := input
				complete.currentUser = renderTestUser(authenticated)
				complete.list = list
				complete.progress = shoppingProgress{Fragment: true}
				writeShoppingListPage(r.Context(), w, complete)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			dom, err := exec.CommandContext(ctx, chrome, "--headless", "--no-sandbox", "--disable-gpu",
				"--user-data-dir="+t.TempDir(), "--dump-dom", "--virtual-time-budget=6000", srv.URL+"/recipes?h="+p.Hash()).Output()
			require.NoError(t, err)
			if tc.wantPoll {
				assert.EqualValues(t, 2, polls.Load())
				assert.Equal(t, tc.signedIn, strings.Contains(string(dom), `/dismiss"`))
			} else {
				assert.Zero(t, polls.Load())
				assert.Contains(t, string(dom), `id="shopping-poll-session" role="status"`)
				assert.Equal(t, tc.session == "null", strings.Contains(string(dom), `<a href="/sign-in?return_to_b64=`))
			}
		})
	}
}
