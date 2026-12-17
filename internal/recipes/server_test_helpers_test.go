package recipes

import (
	"context"
	"path/filepath"
	"testing"

	ordertypes "careme/internal/orders/types"

	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/recipes/critique"
	"careme/internal/users"
)

type testServerConfig struct {
	cache      cache.ListCache
	imageCache cache.Cache
	storage    *users.Storage
	generator  Generator
	imagegen   ImageGen
	locServer  locationByID
	clerk      auth.AuthClient
}

type testServerOption func(*testServerConfig)

func newTestServer(t testing.TB, opts ...testServerOption) *server {
	t.Helper()

	cfg := testServerConfig{
		cache: cache.NewFileCache(filepath.Join(t.TempDir(), "cache")),
		clerk: auth.DefaultMock(),
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.imageCache == nil {
		cfg.imageCache = cfg.cache
	}
	if cfg.storage == nil {
		cfg.storage = users.NewStorage(cfg.cache)
	}
	if cfg.generator == nil {
		cfg.generator = NewMockGenerator(IO(cfg.cache), critique.NewMock(cfg.cache), noopstatuswriter{}, noopRecipeImages{})
	}

	if cfg.imagegen == nil {
		cfg.imagegen = mock{}
	}

	s, err := NewHandler(cfg.storage, cfg.generator, cfg.locServer, cfg.cache, NewImageStore(cfg.imageCache), cfg.imagegen, cfg.clerk, SimpleShoppingQuantityMerger{}, orderViewBuilderFunc(func(ordertypes.OrderViewInput) (*ordertypes.OrderView, error) { return nil, nil }))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func withTestCache(c cache.ListCache) testServerOption {
	return func(cfg *testServerConfig) {
		cfg.cache = c
	}
}

func withTestStorage(storage *users.Storage) testServerOption {
	return func(cfg *testServerConfig) {
		cfg.storage = storage
	}
}

func withTestGenerator(g Generator) testServerOption {
	return func(cfg *testServerConfig) {
		cfg.generator = g
	}
}

func withImageGenerator(g ImageGen) testServerOption {
	return func(cfg *testServerConfig) {
		cfg.imagegen = g
	}
}

func withTestLocationServer(ls locationByID) testServerOption {
	return func(cfg *testServerConfig) {
		cfg.locServer = ls
	}
}

func withTestClerk(clerk auth.AuthClient) testServerOption {
	return func(cfg *testServerConfig) {
		cfg.clerk = clerk
	}
}

// orderViewBuilderFunc lets tests supply one operation while exercising the interface.
type orderViewBuilderFunc func(ordertypes.OrderViewInput) (*ordertypes.OrderView, error)

func (f orderViewBuilderFunc) OrderView(_ context.Context, input ordertypes.OrderViewInput) (*ordertypes.OrderView, error) {
	return f(input)
}
