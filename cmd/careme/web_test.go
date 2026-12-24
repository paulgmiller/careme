package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"careme/internal/cache"
	"careme/internal/config"
	"careme/internal/templates"

	"github.com/stretchr/testify/require"
)

func TestRunServerStartupErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	// Cache selection uses LookupEnv, so even an empty value enables Azure.
	t.Setenv("AZURE_STORAGE_ACCOUNT_NAME", "")
	require.NoError(t, os.Unsetenv("AZURE_STORAGE_ACCOUNT_NAME"))

	const missingPort = "127.0.0.1"
	err := runServer(&config.Config{}, missingPort)
	require.ErrorContains(t, err, "failed to create auth client")

	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	require.NoError(t, templates.Init(cfg))
	err = runServer(cfg, missingPort)
	var addrErr *net.AddrError
	require.ErrorAs(t, err, &addrErr)
}

func TestWebRoutes(t *testing.T) {
	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	require.NoError(t, templates.Init(cfg))
	handler, waiters, err := newWebHandler(cfg, cache.NewInMemoryCache(), cache.NewInMemoryCache(), cache.NewInMemoryCache())
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, w := range waiters {
			w.Wait()
		}
	})

	for _, tc := range []struct {
		path    string
		body    string
		session bool
	}{
		{"/ready", "OK", false},
		{"/about", "<title>About Careme", true},
		{"/privacy", "<title>Privacy Policy", true},
		{"/temperature-guide", "<title>Heat and Doneness", true},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Body.String(), tc.body)
			require.Equal(t, tc.session, w.Header().Get("Set-Cookie") != "")
		})
	}

	t.Run("admin users require authentication", func(t *testing.T) {
		for _, guest := range []bool{false, true} {
			r := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
			want := http.StatusOK
			if guest {
				r.Header.Set("X-Mock-Guest", "1")
				want = http.StatusNotFound
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			require.Equal(t, want, w.Code, "guest=%t", guest)
		}
	})
}
