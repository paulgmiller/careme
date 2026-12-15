package locations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"careme/internal/auth"
	cachepkg "careme/internal/cache"
	"careme/internal/config"
	"careme/internal/guest"
	"careme/internal/providers/mnfoodclub"
	"careme/internal/templates"

	"github.com/stretchr/testify/assert"
)

type fakeProduceScoreLookup struct {
	scores map[string]*int
}

func (f fakeProduceScoreLookup) ProduceScore(_ context.Context, loc Location) *int {
	return f.scores[loc.ID]
}

type recordingProduceScoreLookup struct {
	mu     sync.Mutex
	calls  []string
	scores map[string]*int
}

func testRequestedLocation() Location {
	lat := 40.7128
	lon := -74.006
	return Location{ID: "publix_123", Name: "Publix 123", Lat: &lat, Lon: &lon}
}

func (r *recordingProduceScoreLookup) ProduceScore(_ context.Context, loc Location) *int {
	r.mu.Lock()
	r.calls = append(r.calls, loc.ID)
	r.mu.Unlock()

	return r.scores[loc.ID]
}

func (r *recordingProduceScoreLookup) callIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func TestRequestStoreWritesRequestBlob(t *testing.T) {
	mustInitLocationTemplates(t)

	fc := cachepkg.NewInMemoryCache()
	client := newFakeLocationClient()
	client.setDetailResponse("publix_123", testRequestedLocation())
	client.setHasInventory("publix_123", false)
	storage := newTestLocationServerWithBackendsAndCache([]LocationBackend{client}, fc)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodPost, "/locations/request-store", strings.NewReader("store_id=publix_123"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	if rr.Header().Get("Location") != "" {
		t.Fatalf("expected no redirect location, got %q", rr.Header().Get("Location"))
	}
	if body := rr.Body.String(); !strings.Contains(body, "Request sent") {
		t.Fatalf("expected success fragment, got %q", body)
	}

	raw := requireEventuallyCached(t, fc, storeRequestPrefix+"publix_123")
	var payload locationRequest
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("failed to decode request blob: %v", err)
	}
	if payload.StoreID != "publix_123" {
		t.Fatalf("unexpected store id %q", payload.StoreID)
	}
	if payload.RequestedAt.IsZero() {
		t.Fatal("expected requested_at to be set")
	}
}

func TestRequestStoreIsIdempotent(t *testing.T) {
	mustInitLocationTemplates(t)

	fc := cachepkg.NewInMemoryCache()
	client := newFakeLocationClient()
	client.setDetailResponse("publix_123", testRequestedLocation())
	client.setHasInventory("publix_123", false)
	storage := newTestLocationServerWithBackendsAndCache([]LocationBackend{client}, fc)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	for i := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/locations/request-store", strings.NewReader("store_id=publix_123"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want %d; body=%q", i+1, rr.Code, http.StatusOK, rr.Body.String())
		}
	}
}

func TestRequestStoreRejectsSupportedStore(t *testing.T) {
	mustInitLocationTemplates(t)

	fc := cachepkg.NewInMemoryCache()
	client := newFakeLocationClient()
	client.setDetailResponse("publix_123", testRequestedLocation())
	client.setHasInventory("publix_123", true)
	storage := newTestLocationServerWithBackendsAndCache([]LocationBackend{client}, fc)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodPost, "/locations/request-store", strings.NewReader("store_id=publix_123"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusBadRequest, rr.Body.String())
	}
}

func TestLocationsPageDoesNotInitializeGuestShoppingListCookie(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	client.setListResponse("10001", []Location{{
		ID:      "12345678",
		Name:    "Kroger Test",
		Address: "1 Market St",
		ZipCode: "10001",
	}})
	storage := newTestLocationServer(client)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?zip=10001", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusOK, rr.Body.String())
	}
	assert.Contains(t, rr.Body.String(), "Want your grocery chain supported?")
	assert.Contains(t, rr.Body.String(), "Submit it here")
	cookie := findResponseCookie(rr, guest.ShoppingListCookieName)
	assert.Nil(t, cookie)
}

func TestLocationsPageSearchesWithProvidedCoordinates(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	storage := newTestLocationServer(client)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?lat=47.6097&lon=-122.3331", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusOK, rr.Body.String())
	}
	if len(client.search) != 1 {
		t.Fatalf("search count = %d, want 1", len(client.search))
	}
	if got := client.search[0]; got.Lat != 47.6097 || got.Lon != -122.3331 {
		t.Fatalf("search coordinates = %+v", got)
	}
	if !strings.Contains(rr.Body.String(), "Showing results near your location") {
		t.Fatalf("expected coordinate location copy, body=%q", rr.Body.String())
	}
}

func TestLocationsPageRendersEmptyStateForUnsupportedCoordinates(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	rr := requestLocationsPage(t, t.Context(), client)

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), "No nearby stores found.")
	assert.Contains(t, rr.Body.String(), "Careme mostly supports stores in the United States right now.")
	assert.Contains(t, rr.Body.String(), "Want your grocery chain supported?")
	assert.Contains(t, rr.Body.String(), "Submit it here")
	assert.NotContains(t, rr.Body.String(), "Failed to render locations page.")
}

func TestLocationsPageReturnsServerErrorWhenBackendsFail(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	client.err = errors.New("backend unavailable")
	rr := requestLocationsPage(t, t.Context(), client)

	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Contains(t, rr.Body.String(), "Failed to render locations page.")
	assert.NotContains(t, rr.Body.String(), "No nearby stores found.")
}

func TestLocationsPageCancellation(t *testing.T) {
	client := newFakeLocationClient()
	client.err = context.Canceled

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rr := requestLocationsPage(t, ctx, client)
	assert.Equal(t, 499, rr.Code)
	assert.Empty(t, rr.Body.String())

	rr = requestLocationsPage(t, t.Context(), client)
	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Contains(t, rr.Body.String(), "Failed to render locations page.")
}

func requestLocationsPage(t *testing.T, ctx context.Context, client *fakeLocationClient) *httptest.ResponseRecorder {
	t.Helper()

	server := NewServer(newTestLocationServer(client), LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/locations?lat=38.712187&lon=-9.298469", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	return rr
}

func TestLocationsPageRejectsNonFiniteCoordinatesBeforeSearching(t *testing.T) {
	client := newFakeLocationClient()
	server := NewServer(newTestLocationServer(client), LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})
	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?lat=NaN&lon=NaN", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Empty(t, client.search)
	assert.Contains(t, rr.Body.String(), "latitude must be finite")
}

func TestLocationsPageRejectsMixedLocationInputs(t *testing.T) {
	server := NewServer(newTestLocationServer(newFakeLocationClient()), LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})
	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?zip=10001&lat=47.6&lon=-122.3", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusBadRequest, rr.Body.String())
	}
}

func TestLocationsPagePreservesValidGuestShoppingListCookie(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	client.setListResponse("10001", []Location{{
		ID:      "12345678",
		Name:    "Kroger Test",
		Address: "1 Market St",
		ZipCode: "10001",
	}})
	storage := newTestLocationServer(client)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?zip=10001", nil)
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "1"})
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusOK, rr.Body.String())
	}
	if cookie := findResponseCookie(rr, guest.ShoppingListCookieName); cookie != nil {
		t.Fatalf("expected valid guest cookie to be preserved without resetting, got %#v", cookie)
	}
}

func TestLocationsPageDoesNotResetInvalidGuestShoppingListCookie(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	client.setListResponse("10001", []Location{{
		ID:      "12345678",
		Name:    "Kroger Test",
		Address: "1 Market St",
		ZipCode: "10001",
	}})
	storage := newTestLocationServer(client)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?zip=10001", nil)
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "wat"})
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusOK, rr.Body.String())
	}
	cookie := findResponseCookie(rr, guest.ShoppingListCookieName)
	assert.Nil(t, cookie)
}

func TestLocationsPageShowsCachedProduceScoreBadge(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	client.setListResponse("10001", []Location{{
		ID:      "12345678",
		Name:    "Kroger Test",
		Address: "1 Market St",
		ZipCode: "10001",
	}})
	client.setHasInventory("12345678", true)
	storage := newTestLocationServer(client)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{
		scores: map[string]*int{
			"12345678": new(27),
		},
	})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?zip=10001", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusOK, rr.Body.String())
	}
	if body := rr.Body.String(); !strings.Contains(body, "score 27") {
		t.Fatalf("expected produce score badge, got %q", body)
	}
}

func TestLocationsPageOmitsMissingProduceScoreBadge(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	client.setListResponse("10001", []Location{{
		ID:      "12345678",
		Name:    "Kroger Test",
		Address: "1 Market St",
		ZipCode: "10001",
	}})
	storage := newTestLocationServer(client)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{
		scores: map[string]*int{},
	})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?zip=10001", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusOK, rr.Body.String())
	}
	if body := rr.Body.String(); strings.Contains(body, "score ") {
		t.Fatalf("expected no produce score badge, got %q", body)
	}
}

func TestLocationsPageSkipsNilProduceScores(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	client.setListResponse("10001", []Location{{
		ID:      "12345678",
		Name:    "Kroger Test",
		Address: "1 Market St",
		ZipCode: "10001",
	}})
	storage := newTestLocationServer(client)
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?zip=10001", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusOK, rr.Body.String())
	}
	if body := rr.Body.String(); strings.Contains(body, "score ") {
		t.Fatalf("expected no produce score badge for nil score, got %q", body)
	}
}

func TestLocationsPageScoresOnlyTopTenSupportedStoresAndRendersAllLocations(t *testing.T) {
	mustInitLocationTemplates(t)

	client := newFakeLocationClient()
	locations := make([]Location, 0, 13)
	scores := make(map[string]*int)
	// 10 will get cut off
	for i := range 11 {
		id := "store-" + strconv.Itoa(i)
		locations = append(locations, Location{
			ID:      id,
			Name:    "Store " + strconv.Itoa(i),
			Address: strconv.Itoa(i) + " Market St",
			ZipCode: "10001",
		})
		client.setHasInventory(id, i != 0)
		scores[id] = &i
	}
	client.setListResponse("10001", locations)

	client2 := newFakeLocationClient()
	locations = make([]Location, 0, 13)
	for i := 10; i < 15; i++ {
		id := "store-" + strconv.Itoa(i)
		locations = append(locations, Location{
			ID:      id,
			Name:    "Store " + strconv.Itoa(i),
			Address: strconv.Itoa(i) + " Market St",
			ZipCode: "10001",
		})
		client2.setHasInventory(id, true)
		scores[id] = &i
	}
	client2.setListResponse("10001", locations)

	scoreLookup := &recordingProduceScoreLookup{scores: scores}
	storage := newTestLocationServerWithBackends([]LocationBackend{client, client2})
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, scoreLookup)

	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	req := httptest.NewRequest(http.MethodGet, "/locations?zip=10001", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%q", rr.Code, http.StatusOK, rr.Body.String())
	}

	body := rr.Body.String()
	if !strings.Contains(body, "Store 12") {
		t.Fatalf("expected all locations to render, got %q", body)
	}
	if strings.Contains(body, "score 11") || strings.Contains(body, "score 12") {
		t.Fatalf("expected scores only for first 10 supported stores, got %q", body)
	}

	gotCalls := scoreLookup.callIDs()
	if len(gotCalls) != 10 {
		t.Fatalf("expected 10 score lookups, got %d: %v", len(gotCalls), gotCalls)
	}
	for _, id := range gotCalls {
		if id == "store-0" || id == "store-11" || id == "store-12" {
			t.Fatalf("unexpected score lookup for %s; calls=%v", id, gotCalls)
		}
	}
}

func TestLocationsPageShowsAllMNFoodClubStorefronts(t *testing.T) {
	mustInitLocationTemplates(t)
	storage := newTestLocationServerWithBackends([]LocationBackend{mnfoodclub.NewLocationBackend()})
	server := NewServer(storage, LoadCentroids(), fakeUserLookup{}, fakeProduceScoreLookup{})
	mux := http.NewServeMux()
	server.Register(mux, auth.DefaultMock())

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/locations?lat=44.98&lon=-93.27", nil))
	assert.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	assert.Equal(t, 3, strings.Count(body, `<li class=`))
	for _, store := range []struct{ id, name string }{
		{"mnfoodclub_delivery", "MN Food Club delivery"},
		{"tcfarm_delivery", "TC Farm delivery"},
		{"nelsongrassfarm_delivery", "Nelson Grass Farm delivery"},
	} {
		assert.Contains(t, body, "<span>"+store.name+"</span>")
		assert.Contains(t, body, `<input type="hidden" name="location" value="`+store.id+`" />`)
	}
	assert.NotContains(t, body, "Not available yet for recipe building.")
	for _, url := range []string{"https://mnfood.club/", "https://tc.farm/", "https://nelsongrassfarm.com/"} {
		assert.Contains(t, body, url)
	}
	assert.NotContains(t, body, "Home delivery")
}

func mustInitLocationTemplates(t *testing.T) {
	t.Helper()
	if err := templates.Init(&config.Config{}); err != nil {
		t.Fatalf("failed to init templates: %v", err)
	}
}

func findResponseCookie(rr *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, cookie := range rr.Result().Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}
