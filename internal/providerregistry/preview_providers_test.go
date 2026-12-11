package providerregistry

import (
	"context"
	"net/http"
	"testing"
	"testing/fstest"
	"time"

	"careme/internal/brightdata"
	"careme/internal/config"
	"careme/internal/locations"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLFMUsesDirectCatalogClient(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("BRIGHTDATA_BROWSER_WS_ENDPOINT", "wss://test:test@browser.test")
	// Only the direct client can read this storefront, even with Bright Data configured.
	previous := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = previous })
	http.DefaultClient = &http.Client{Transport: http.NewFileTransportFS(fstest.MapFS{
		"Products":                   {Data: []byte(`<input id="selectedSubId" value="1"><input id="currentLocId" value="2">`)},
		"api/ProductApi/getProducts": {Data: []byte(`{"standard":[{"uniqueId":"a","productName":"Apple","parentCat":"Fruit","units":[{"puId":1,"unitName":"lb","unitPrice":"$1.00","remaining":3}]}]}`)},
	})}
	factory := NewFactory(&config.Config{
		PublicOrigin:    "http://localhost:8080",
		BrightDataProxy: brightdata.ProxyConfig{Host: "127.0.0.1", Port: "1", Username: "test", Password: "test"},
		Kroger:          config.KrogerConfig{ClientID: "test", ClientSecret: "test"},
		MNFoodClub:      config.MNFoodClubConfig{APIPath: "https://catalog.test", AccessToken: "test"},
	})
	backends, err := factory.NewStaplesBackends()
	require.NoError(t, err)
	const store = "lfm_redhills"
	for _, backend := range backends {
		if backend.IsID(store) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			items, err := backend.FetchStaples(ctx, store)
			require.NoError(t, err)
			require.Len(t, items, 1)
			assert.Equal(t, "Apple", items[0].Description)
			return
		}
	}
	t.Fatal("LFM staples backend missing")
}

func TestPublicOriginControlsPreviewProviders(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("AZURE_STORAGE_ACCOUNT_NAME", "")
	t.Setenv("AZURE_STORAGE_PRIMARY_ACCOUNT_KEY", "")
	t.Setenv("BRIGHTDATA_BROWSER_WS_ENDPOINT", "wss://test:test@browser.test")
	for _, tt := range []struct {
		origin  string
		enabled bool
	}{
		{"https://careme.cooking", false},
		{"https://careme.cooking/", false},
		{"https://test.careme.cooking", true},
		{"http://localhost:8080", true},
		{"", true},
	} {
		t.Run(tt.origin, func(t *testing.T) {
			cfg := &config.Config{
				PublicOrigin: tt.origin,
				Kroger:       config.KrogerConfig{ClientID: "test", ClientSecret: "test"},
				MNFoodClub:   config.MNFoodClubConfig{APIPath: "https://catalog.test", AccessToken: "test"},
			}
			factory := NewFactory(cfg)
			locationBackends, err := factory.NewLocationBackends(locations.LoadCentroids())
			require.NoError(t, err)
			staples, err := factory.NewStaplesBackends()
			require.NoError(t, err)
			for id, want := range map[string]struct{ location, staples bool }{
				"boxofgood_demo":                   {tt.enabled, tt.enabled},
				"lfm_redhills":                     {tt.enabled, tt.enabled},
				"lfm_highcountryfoodhub":           {tt.enabled, tt.enabled},
				"lfm_farmstandlocalfoods":          {tt.enabled, false},
				"imperfectfoods_demo":              {tt.enabled, tt.enabled},
				"localfoodmarektplace_localyokels": {tt.enabled, tt.enabled},
				"70500874":                         {true, true},
			} {
				var hasLocation, hasStaples bool
				for _, backend := range locationBackends {
					hasLocation = hasLocation || backend.IsID(id)
				}
				for _, backend := range staples {
					hasStaples = hasStaples || backend.IsID(id)
				}
				assert.Equal(t, want.location, hasLocation, "location %s", id)
				assert.Equal(t, want.staples, hasStaples, "staples %s", id)
			}
		})
	}
}
