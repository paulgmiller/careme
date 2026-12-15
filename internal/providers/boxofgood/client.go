package boxofgood

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"time"

	"careme/internal/ai"
	"careme/internal/httpretry"

	retryablehttp "github.com/hashicorp/go-retryablehttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

type client struct {
	http   *retryablehttp.Client
	origin string
}

type pacedTransport struct {
	next http.RoundTripper
	mu   sync.Mutex
	last time.Time
}

func (p *pacedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	if delay := time.Until(p.last.Add(3 * time.Second)); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-req.Context().Done():
			p.mu.Unlock()
			return nil, req.Context().Err()
		case <-timer.C:
		}
	}
	p.last = time.Now()
	p.mu.Unlock()
	return p.next.RoundTrip(req)
}

func NewClient(httpClient *http.Client) *client {
	base := *httpClient
	base.Transport = &pacedTransport{next: otelhttp.NewTransport(base.Transport)}
	if base.Timeout == 0 || base.Timeout > 25*time.Second {
		base.Timeout = 25 * time.Second
	}
	base.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	retries := retryablehttp.NewClient()
	retries.HTTPClient = &base
	retries.Logger = nil
	retries.RetryMax = 2
	retries.RequestLogHook = httpretry.LogRetry("boxofgood")
	retries.ErrorHandler = retryablehttp.PassthroughErrorHandler
	return &client{http: retries, origin: baseURL}
}

var storefrontConfig = regexp.MustCompile(`(?m)var bogCatalogSearch\s*=\s*(\{[^\r\n]+\});`)

func (c *client) fetchStaples(ctx context.Context) ([]ai.InputIngredient, error) {
	page, err := c.get(ctx, c.origin+"/products/", "")
	if err != nil {
		return nil, err
	}
	var cfg struct {
		URL   string `json:"catalogUrl"`
		Nonce string `json:"nonce"`
	}
	match := storefrontConfig.FindSubmatch(page)
	if len(match) != 2 {
		return nil, fmt.Errorf("missing Box of Good storefront catalog configuration")
	}
	if err := json.Unmarshal(match[1], &cfg); err != nil {
		return nil, fmt.Errorf("parse Box of Good storefront configuration: %w", err)
	}
	source, err := url.Parse(cfg.URL)
	origin, _ := url.Parse(c.origin)
	if err != nil || source.Scheme != origin.Scheme || source.Host != origin.Host || source.User != nil || source.Path != "/wp-json/bog/v1/catalog" || cfg.Nonce == "" {
		return nil, fmt.Errorf("invalid Box of Good catalog configuration")
	}
	raw, err := c.get(ctx, source.String(), cfg.Nonce)
	if err != nil {
		return nil, err
	}
	items, err := parseCatalog(raw)
	if err != nil {
		return nil, fmt.Errorf("parse Box of Good grocery catalog: %w", err)
	}
	boxes, err := c.get(ctx, c.origin+"/boxes/", "")
	if err != nil {
		return nil, err
	}
	menu, err := parseFamilyBox(boxes, time.Now())
	if err != nil {
		return nil, fmt.Errorf("parse Box of Good Family menu: %w", err)
	}
	return append(items, menu...), nil
}

func (c *client) get(ctx context.Context, target, nonce string) ([]byte, error) {
	req, err := retryablehttp.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("create Box of Good request: %w", err)
	}
	if nonce != "" {
		req.Header.Set("X-WP-Nonce", nonce)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Referer", c.origin+"/products/")
	}
	const maxBody = 8 << 20
	var body []byte
	req.SetResponseHandler(func(resp *http.Response) error {
		if resp.StatusCode != http.StatusOK {
			return nil
		}
		var readErr error
		body, readErr = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		return readErr
	})
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch Box of Good %s: %w", req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch Box of Good %s: HTTP %d", req.URL.Path, resp.StatusCode)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("oversized Box of Good response from %s", req.URL.Path)
	}
	return body, nil
}
