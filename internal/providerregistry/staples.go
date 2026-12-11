package providerregistry

import (
	"fmt"
	"net/http"

	"careme/internal/brightdata"
	"careme/internal/farmersmarket"
	"careme/internal/providers/albertsons"
	"careme/internal/providers/aldi"
	"careme/internal/providers/boxofgood"
	"careme/internal/providers/fullcircle"
	"careme/internal/providers/heb"
	"careme/internal/providers/imperfectfoods"
	"careme/internal/providers/kroger"
	"careme/internal/providers/lfm"
	"careme/internal/providers/mnfoodclub"
	"careme/internal/providers/publix"
	"careme/internal/providers/smithbrothersfarms"
	"careme/internal/providers/walmart"
	"careme/internal/providers/wholefoods"
	"careme/internal/recipes"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

type userAgentTransport struct {
	base http.RoundTripper
}

func (t userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, supplied := req.Header["User-Agent"]; !supplied {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", "Careme")
	}
	return t.base.RoundTrip(req)
}

// NewStaplesBackends assembles grocery integrations in routing order.
func (f Factory) NewStaplesBackends() ([]recipes.StaplesBackend, error) {
	return f.newStaplesBackends(http.DefaultTransport)
}

func (f Factory) newStaplesBackends(directTransport http.RoundTripper) ([]recipes.StaplesBackend, error) {
	cfg := f.config
	// Should this be per request so proxies can vary per user?
	brightdataClient, err := brightdata.NewProxyAwareHTTPClient(cfg.BrightDataProxy)
	if err != nil {
		return nil, fmt.Errorf("create bright data proxy-aware client: %w", err)
	}
	brightdataClient.Transport = otelhttp.NewTransport(brightdataClient.Transport)

	albertsonsProvider, err := albertsons.NewStaplesProvider(cfg.Albertsons, brightdataClient)
	if err != nil {
		return nil, fmt.Errorf("create albertsons staples provider: %w", err)
	}
	publixProvider, err := publix.NewStaplesProvider(cfg.Publix, brightdataClient)
	if err != nil {
		return nil, fmt.Errorf("create publix staples provider: %w", err)
	}
	hebProvider, err := heb.NewStaplesProvider(brightdataClient)
	if err != nil {
		return nil, fmt.Errorf("create heb staples provider: %w", err)
	}
	aldiProvider, err := aldi.NewStaplesProvider(brightdataClient)
	if err != nil {
		return nil, fmt.Errorf("create ALDI staples provider: %w", err)
	}

	staplesTransport := userAgentTransport{base: directTransport}
	httpClient := &http.Client{Transport: otelhttp.NewTransport(staplesTransport)}
	krogerBackend, err := kroger.NewStaplesProvider(cfg, httpClient)
	if err != nil {
		return nil, fmt.Errorf("create kroger staples provider: %w", err)
	}
	farmersMarketProvider, err := farmersmarket.NewStaplesProvider()
	if err != nil {
		return nil, fmt.Errorf("create farmers market staples provider: %w", err)
	}
	mnfoodclubClient, err := mnfoodclub.NewClient(cfg.MNFoodClub, httpClient)
	if err != nil {
		return nil, fmt.Errorf("create MNFoodClub catalog client: %w", err)
	}

	backends := []recipes.StaplesBackend{
		albertsonsProvider,
		hebProvider,
		aldiProvider,
		krogerBackend,
		publixProvider,
		farmersMarketProvider,
		mnfoodclub.NewStaplesProvider(mnfoodclubClient),
		smithbrothersfarms.NewStaplesProvider(smithbrothersfarms.NewClient(brightdataClient)),
		walmart.NewStaplesProvider(),
		wholefoods.NewStaplesProvider(wholefoods.NewClient(brightdataClient)),
	}
	if f.previewProvidersEnabled() {
		backends = append([]recipes.StaplesBackend{
			boxofgood.NewStaplesProvider(boxofgood.NewClient(brightdataClient)),
			imperfectfoods.NewStaplesProvider(),
			// LFM adds tracing and retries around the supplied transport.
			lfm.NewStaplesProvider(&http.Client{Transport: staplesTransport}),
			fullcircle.NewStaplesProvider(fullcircle.NewClient(brightdataClient)),
		}, backends...)
	}
	return backends, nil
}
