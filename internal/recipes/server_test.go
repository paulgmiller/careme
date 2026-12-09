package recipes

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/config"
	"careme/internal/guest"
	"careme/internal/locations"
	"careme/internal/recipes/feedback"
	"careme/internal/recipes/status"
	"careme/internal/routing"
	"careme/internal/templates"
	"careme/internal/users"

	utypes "careme/internal/users/types"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedirectToHash(t *testing.T) {
	t.Parallel()
	// Create a ResponseRecorder to record the response
	rr := httptest.NewRecorder()
	// Create a dummy request
	req := httptest.NewRequest("GET", "/dummy", nil)

	hash := "testhash"
	redirectToHash(rr, req, hash)

	// Check the status code
	if status := rr.Code; status != http.StatusSeeOther {
		t.Errorf("handler returned wrong status code: got %v want %v", status, http.StatusSeeOther)
	}

	// Check the Location header
	expectedLocation := fmt.Sprintf("/recipes?h=%s", hash)
	location := rr.Header().Get("Location")
	if location != expectedLocation {
		t.Errorf("handler returned wrong location: got %v want %v", location, expectedLocation)
	}
}

func TestRedirectToHashWithHelpKeepsHelpAsQueryOnly(t *testing.T) {
	t.Parallel()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/recipes?location=store-1&help=Save+two+dinners", nil)

	redirectToHash(rr, req, "testhash", QueryArgHelp)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	location := rr.Header().Get("Location")
	u, err := url.Parse(location)
	require.NoError(t, err)
	assert.Equal(t, "/recipes", u.Path)
	assert.Equal(t, "testhash", u.Query().Get("h"))
	assert.Equal(t, "Save two dinners", u.Query().Get("help"))
}

func TestNotFoundRecentGenerationAttemptShowsShoppingProgress(t *testing.T) {
	t.Parallel()
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	statuses := newFakeStatusStore()
	s := newTestServer(t, withTestGenerator(generator), withTestStatusStore(statuses))
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Test"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	statuses.setProgress(p.Hash(), "Planning your meals…")

	req := httptest.NewRequest(http.MethodGet, "/recipes?h="+p.Hash(), nil)
	req.Header.Set("HX-Request", "true")
	rr := httptest.NewRecorder()

	s.notFound(t.Context(), rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), "Planning your meals…")
	assert.Contains(t, rr.Body.String(), `hx-trigger="every 1s"`)
	assert.NotContains(t, rr.Body.String(), "Try again, chef")
	select {
	case <-generator.called:
		t.Fatal("GET progress page should not restart generation")
	default:
	}
}

func TestNotFoundReportedErrorOrUnknownGenerationShowsExpectedPage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		setup     func(testing.TB, *server, string)
		wantRetry bool
		wantText  string
		wantError string
	}{
		{
			name:      "failed",
			wantRetry: true,
			wantError: "store returned 404",
			setup: func(t testing.TB, s *server, hash string) {
				require.NoError(t, s.generationStatuses.Start(t.Context(), hash, ""))
				require.NoError(t, s.generationStatuses.Fail(t.Context(), hash, errors.New("store returned 404")))
			},
		},
		{name: "status missing", wantRetry: true, setup: func(testing.TB, *server, string) {}},
		{
			name:     "untimed legacy progress",
			wantText: "Planning your meals…",
			setup: func(t testing.TB, s *server, hash string) {
				s.generationStatuses.(*fakeStatusStore).setProgress(hash, "Planning your meals…")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t, withTestStatusStore(newFakeStatusStore()))
			t.Cleanup(s.wg.Wait)
			p := DefaultParams(&locations.Location{ID: "70000123", Name: "Test"}, time.Now())
			require.NoError(t, s.SaveParams(t.Context(), p))
			tt.setup(t, s, p.Hash())

			req := httptest.NewRequest(http.MethodGet, "/recipes?h="+p.Hash(), nil)
			rr := httptest.NewRecorder()
			s.notFound(t.Context(), rr, req)

			require.Equal(t, http.StatusOK, rr.Code)
			if tt.wantRetry {
				assert.Contains(t, rr.Body.String(), `id="spin-page-work"`)
				assert.NotContains(t, rr.Body.String(), `id="shopping-content"`)
				assert.Contains(t, rr.Body.String(), "Try again, chef")
				if tt.wantError != "" {
					assert.Contains(t, rr.Body.String(), tt.wantError)
				}
			} else {
				assert.Contains(t, rr.Body.String(), tt.wantText)
				assert.Contains(t, rr.Body.String(), `hx-trigger="every 1s"`)
				assert.NotContains(t, rr.Body.String(), "Try again, chef")
			}
		})
	}
}

func TestHandleRetryGenerationKicksAndRedirects(t *testing.T) {
	t.Parallel()
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t, withTestGenerator(generator))
	t.Cleanup(s.Wait)
	require.NoError(t, s.storage.Update(&utypes.User{
		ID:          "mock-clerk-user-id",
		Email:       []string{"chef@example.com"},
		ShoppingDay: time.Saturday.String(),
	}))
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Test"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.generationStatuses.Start(t.Context(), p.Hash(), ""))
	require.NoError(t, s.generationStatuses.Fail(t.Context(), p.Hash(), errors.New("first attempt failed")))

	req := httptest.NewRequest(http.MethodPost, "/recipes/"+p.Hash()+"/retry?help=Save+two+dinners", nil)
	req.SetPathValue("hash", p.Hash())
	rr := httptest.NewRecorder()

	s.handleRetryGeneration(rr, req)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	redirect, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, p.Hash(), redirect.Query().Get(queryArgHash))
	assert.Equal(t, "Save two dinners", redirect.Query().Get(QueryArgHelp))
	select {
	case <-generator.called:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for retried generation")
	}
	s.Wait()
	status, err := s.generationStatuses.Load(t.Context(), p.Hash())
	require.NoError(t, err)
	assert.NotContains(t, status.Failed, "first attempt failed")
}

func TestHandleRecipesLocationAsksBeforeInteractiveGeneration(t *testing.T) {
	t.Parallel()
	location := &locations.Location{
		ID:      "70100023",
		Name:    "Test Store",
		ZipCode: "94105",
	}
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestGenerator(generator),
		withTestLocationServer(staticLocationLookup{location: location}),
	)
	p := DefaultParams(location, time.Date(2026, 7, 29, 9, 0, 0, 0, time.UTC))
	require.NoError(t, s.SaveParams(t.Context(), p))

	req := httptest.NewRequest(http.MethodGet, "/recipes?location=70100023&date=2026-07-29&help=Save+two+dinners", nil)
	rr := httptest.NewRecorder()
	s.handleRecipes(rr, req)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	canonical, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "/recipes", canonical.Path)
	assert.Equal(t, p.Hash(), canonical.Query().Get(queryArgHash))
	assert.Equal(t, "Save two dinners", canonical.Query().Get(QueryArgHelp))

	followReq := httptest.NewRequest(http.MethodGet, canonical.String(), nil)
	followRR := httptest.NewRecorder()
	s.handleRecipes(followRR, followReq)

	require.Equal(t, http.StatusOK, followRR.Code)
	assert.Contains(t, followRR.Body.String(), "Try again, chef")
	assert.Contains(t, followRR.Body.String(), `method="POST"`)
	assert.Contains(t, followRR.Body.String(), `action="/recipes/`+p.Hash()+`/retry"`)
	select {
	case <-generator.called:
		t.Fatal("GET must ask before starting interactive generation")
	default:
	}
}

func TestHandleRecipesMNFoodClubReusesMondayListAllWeek(t *testing.T) {
	t.Parallel()
	zone, err := time.LoadLocation("America/Chicago")
	require.NoError(t, err)
	monday := time.Date(2026, 10, 19, 9, 0, 0, 0, zone)
	for _, id := range []string{"mnfoodclub_delivery", "tcfarm_delivery", "nelsongrassfarm_delivery"} {
		t.Run(id, func(t *testing.T) {
			lat, lon := 45.152, -93.194
			location := &locations.Location{ID: id, Name: id + " storefront", Lat: &lat, Lon: &lon}
			generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
			s := newTestServer(t, withTestGenerator(generator), withTestLocationServer(staticLocationLookup{location: location}))
			p := DefaultParams(location, monday)
			require.NoError(t, s.SaveParams(t.Context(), p))
			require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{
				Recipes: []ai.Recipe{{Title: "Monday supper"}},
			}, p.Hash()))
			for day := range 7 {
				target := "/recipes?location=" + id + "&date=" + monday.AddDate(0, 0, day).Format(time.DateOnly)
				rr := httptest.NewRecorder()
				s.handleRecipes(rr, httptest.NewRequest(http.MethodGet, target, nil))
				require.Equal(t, http.StatusSeeOther, rr.Code)
				canonical, err := url.Parse(rr.Header().Get("Location"))
				require.NoError(t, err)
				assert.Equal(t, p.Hash(), canonical.Query().Get(queryArgHash))
				page := httptest.NewRecorder()
				s.handleRecipes(page, httptest.NewRequest(http.MethodGet, canonical.String(), nil))
				require.Equal(t, http.StatusOK, page.Code)
				assert.Contains(t, page.Body.String(), "Monday supper")
				assert.Contains(t, page.Body.String(), "Recipes for "+location.Name)
				assert.NotContains(t, page.Body.String(), "Generate my shopping list")
			}
			select {
			case <-generator.called:
				t.Fatal("weekly lookups should reuse the cached Monday list")
			default:
			}
		})
	}
}

func TestHandleRecipes_ReadySpinnerPollRedirectsToFullPage(t *testing.T) {
	t.Parallel()
	p := DefaultParams(&locations.Location{ID: "70100024", Name: "Test Store"}, time.Now())
	s := newTestServer(t)
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{{Title: "Scrollable supper"}},
	}, p.Hash()))

	target := "/recipes?h=" + url.QueryEscape(p.Hash()) + "&help=Pick+dinner"
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "spin-page-work")
	rr := httptest.NewRecorder()

	s.handleRecipes(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, target, rr.Header().Get("HX-Redirect"))
	assert.Empty(t, rr.Body.String())
}

func legacyRecipeHash(hash string) (string, bool) {
	return currentHashToLegacy(hash, legacyRecipeHashSeed)
}

func currentHashToLegacy(hash string, seed string) (string, bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(hash)
	if err != nil || len(decoded) == 0 {
		return "", false
	}
	seedBytes := []byte(seed)
	if bytes.HasPrefix(decoded, seedBytes) {
		return hash, false
	}
	legacyDecoded := make([]byte, 0, len(seedBytes)+len(decoded))
	legacyDecoded = append(legacyDecoded, seedBytes...)
	legacyDecoded = append(legacyDecoded, decoded...)
	return base64.URLEncoding.EncodeToString(legacyDecoded), true
}

func TestHandleRecipes_RedirectsLegacyHashToCanonicalHash(t *testing.T) {
	t.Parallel()
	p := DefaultParams(&locations.Location{ID: "70000123", Name: "Test"}, time.Date(2026, 1, 25, 0, 0, 0, 0, time.UTC))
	hash := p.Hash()
	legacyHash, ok := legacyRecipeHash(hash)
	if !ok {
		t.Fatal("expected to derive legacy recipe hash")
	}

	req := httptest.NewRequest(http.MethodGet, "/recipes?h="+url.QueryEscape(legacyHash), nil)
	rr := httptest.NewRecorder()

	s := newTestServer(t)
	s.handleRecipes(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected status %d, got %d", http.StatusSeeOther, rr.Code)
	}
	location := rr.Header().Get("Location")
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("failed to parse redirect location %q: %v", location, err)
	}
	if got := u.Query().Get("h"); got != hash {
		t.Fatalf("expected redirect hash %q, got %q", hash, got)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store, no-cache, must-revalidate" {
		t.Fatalf("expected cache control header on recipes page, got %q", got)
	}
}

func TestHandleRecipes_RedirectsLegacyHashAndPreservesQuery(t *testing.T) {
	t.Parallel()
	p := DefaultParams(&locations.Location{ID: "70000456", Name: "Test"}, time.Date(2026, 1, 25, 0, 0, 0, 0, time.UTC))
	hash := p.Hash()
	legacyHash, ok := legacyRecipeHash(hash)
	if !ok {
		t.Fatal("expected to derive legacy recipe hash")
	}

	req := httptest.NewRequest(http.MethodGet, "/recipes?h="+url.QueryEscape(legacyHash)+"&mail=true", nil)
	rr := httptest.NewRecorder()

	s := newTestServer(t)
	s.handleRecipes(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected status %d, got %d", http.StatusSeeOther, rr.Code)
	}
	location := rr.Header().Get("Location")
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("failed to parse redirect location %q: %v", location, err)
	}
	if got := u.Query().Get("h"); got != hash {
		t.Fatalf("expected redirect hash %q, got %q", hash, got)
	}
}

func TestHandleRecipes_MissingShoppingListRefreshesClerkSession(t *testing.T) {
	cfg := &config.Config{}
	cfg.Clerk.PublishableKey = "pk_test_123"
	require.NoError(t, templates.Init(cfg))
	t.Cleanup(func() { require.NoError(t, templates.Init(&config.Config{})) })

	for _, tt := range []struct {
		name     string
		clerk    auth.AuthClient
		signedIn bool
	}{
		{name: "expired server session after Clerk redirect", clerk: noSessionAuth{}},
		{name: "valid server session", clerk: auth.DefaultMock(), signedIn: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
			s := newTestServer(t,
				withTestClerk(tt.clerk),
				withTestGenerator(generator),
				withTestLocationServer(staticLocationLookup{location: &locations.Location{
					ID: "70001001", Name: "Test Store", ZipCode: "94105",
				}}),
			)
			req := httptest.NewRequest(http.MethodGet, "/recipes?location=70001001&date=2026-10-22&instructions=make+it+vegetarian", nil)
			req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "2"})
			rr := httptest.NewRecorder()

			s.handleRecipes(rr, req)

			require.Equal(t, http.StatusOK, rr.Code)
			body := rr.Body.String()
			assert.Contains(t, body, "Let&#39;s get cooking")
			assert.Contains(t, body, `data-clerk-publishable-key="pk_test_123"`)
			assert.Regexp(t, fmt.Sprintf(`const serverSignedIn =\s*%t\s*;`, tt.signedIn), body)
			assert.Contains(t, body, `await Clerk.load()`)
			assert.Contains(t, body, `!serverSignedIn && clerkSignedIn && !sessionStorage.getItem(key)`)
			assert.Contains(t, body, `location.reload()`)
			assert.Contains(t, body, `name="instructions" value="make it vegetarian"`)
			assert.Contains(t, rr.Header().Get("Cache-Control"), "no-store")
			select {
			case <-generator.called:
				t.Fatal("restoring a session must not start generation on GET")
			default:
			}
		})
	}
}

func TestHandleRecipes_DoesNotGenerateFromGET(t *testing.T) {
	t.Parallel()
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t, withTestGenerator(generator))

	req := httptest.NewRequest(http.MethodGet, "/recipes?location=70001001", nil)
	rr := httptest.NewRecorder()

	s.handleRecipes(rr, req)

	require.Equal(t, http.StatusBadRequest, rr.Code)
	select {
	case <-generator.called:
		t.Fatal("GET /recipes must not start recipe generation")
	default:
	}
}

func TestHandleRecipes_UsesSelectionForSavedAndDismissedRenderState(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))

	savedRecipe := ai.Recipe{Title: "Saved Recipe", Description: "Saved"}
	dismissedRecipe := ai.Recipe{Title: "Dismissed Recipe", Description: "Dismissed"}
	saveRecipesForOrigin(t, s, originHash, savedRecipe, dismissedRecipe)
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{savedRecipe, dismissedRecipe},
	}, originHash))

	require.NoError(t, s.saveRecipeSelection(t.Context(), "mock-clerk-user-id", originHash, recipeSelection{
		SavedHashes:     []string{savedRecipe.ComputeHash()},
		DismissedHashes: []string{dismissedRecipe.ComputeHash()},
	}))

	req := httptest.NewRequest(http.MethodGet, "/recipes?h="+url.QueryEscape(originHash), nil)
	rr := httptest.NewRecorder()

	s.handleRecipes(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	require.Contains(t, body, `✓ Added`)
	require.Contains(t, body, `Restore`)
	require.Contains(t, body, `/recipes/`+originHash+`/finalize`)
	require.NotContains(t, body, `Add at least one recipe`)
}

func TestHandleRecipes_GuestSeesSaveButtonButNotHideButton(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore), withTestClerk(noSessionAuth{}))

	p := DefaultParams(&locations.Location{ID: "70004002", Name: "Store"}, time.Now())
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))
	recipe := ai.Recipe{Title: "Guest Recipe", Description: "Visible save action"}
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{recipe},
	}, originHash))

	req := httptest.NewRequest(http.MethodGet, "/recipes?h="+url.QueryEscape(originHash), nil)
	rr := httptest.NewRecorder()

	s.handleRecipes(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	assert.Empty(t, rr.Result().Cookies(), "viewing recipes must not initialize the guest allowance")
	body := rr.Body.String()
	require.Contains(t, body, `hx-post="/recipe/`+recipe.ComputeHash()+`/save"`)
	require.Contains(t, body, `Add`)
	require.NotContains(t, body, `Hide`)
}

func TestHandleGenerate_UsesStoredUserDirectiveInSavedParamsAndHash(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	location := &locations.Location{
		ID:      "70001001",
		Name:    "Test Store",
		ZipCode: "94105",
	}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestLocationServer(staticLocationLookup{location: location}),
	)
	t.Cleanup(s.Wait)

	form := url.Values{
		"location":     {"70001001"},
		"date":         {"2026-03-06"},
		"instructions": {"make it vegetarian"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipes", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	currentUser, err := storage.FromRequest(t.Context(), req, auth.DefaultMock())
	if err != nil {
		t.Fatalf("failed to seed user: %v", err)
	}
	currentUser.Directive = "No shellfish. Prefer high-protein dinners."
	if err := storage.Update(currentUser); err != nil {
		t.Fatalf("failed to save user directive: %v", err)
	}

	expectedParams, err := parseGenerationForm(t.Context(), req, staticLocationLookup{location: location})
	if err != nil {
		t.Fatalf("failed to build expected params: %v", err)
	}
	baselineHash := expectedParams.Hash()
	expectedParams.Directive = currentUser.Directive
	expectedHash := expectedParams.Hash()
	if expectedHash == baselineHash {
		t.Fatal("expected stored directive to change params hash")
	}

	rr := httptest.NewRecorder()
	s.handleGenerate(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected status %d, got %d", http.StatusSeeOther, rr.Code)
	}

	locationHeader := rr.Header().Get("Location")
	if locationHeader == "" {
		t.Fatal("expected redirect location")
	}
	redirectURL, err := url.Parse(locationHeader)
	if err != nil {
		t.Fatalf("failed to parse redirect location %q: %v", locationHeader, err)
	}
	if got := redirectURL.Query().Get("h"); got != expectedHash {
		t.Fatalf("expected redirect hash %q, got %q", expectedHash, got)
	}
	if got := redirectURL.Query().Get("h"); got == baselineHash {
		t.Fatalf("expected redirect hash not to use empty-directive hash %q", baselineHash)
	}

	savedParams, err := s.ParamsFromCache(t.Context(), expectedHash)
	if err != nil {
		t.Fatalf("failed to load saved params: %v", err)
	}
	if got, want := savedParams.Directive, currentUser.Directive; got != want {
		t.Fatalf("expected saved directive %q, got %q", want, got)
	}
	if got, want := savedParams.Hash(), expectedHash; got != want {
		t.Fatalf("expected saved params hash %q, got %q", want, got)
	}
}

func TestHandleGenerate_SetsEmptyFavoriteStoreFromGeneratedLocation(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	location := &locations.Location{
		ID:      "wholefoods_70001002",
		Name:    "Test Store",
		ZipCode: "94105",
	}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestLocationServer(staticLocationLookup{location: location}),
	)
	t.Cleanup(s.Wait)

	req := httptest.NewRequest(http.MethodPost, "/recipes?location=wholefoods_70001002&date=2026-03-06", nil)
	currentUser, err := storage.FromRequest(t.Context(), req, auth.DefaultMock())
	require.NoError(t, err)
	require.Empty(t, currentUser.FavoriteStore)

	rr := httptest.NewRecorder()
	s.handleGenerate(rr, req)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	updated, err := storage.GetByID(currentUser.ID)
	require.NoError(t, err)
	require.Equal(t, "wholefoods_70001002", updated.FavoriteStore)
	require.False(t, updated.MailOptIn)
}

func TestHandleGenerate_DoesNotOverwriteExistingFavoriteStore(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	location := &locations.Location{
		ID:      "70001003",
		Name:    "Test Store",
		ZipCode: "94105",
	}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestLocationServer(staticLocationLookup{location: location}),
	)
	t.Cleanup(s.Wait)

	req := httptest.NewRequest(http.MethodPost, "/recipes?location=70001003&date=2026-03-06", nil)
	currentUser, err := storage.FromRequest(t.Context(), req, auth.DefaultMock())
	require.NoError(t, err)
	currentUser.FavoriteStore = "70009999"
	require.NoError(t, storage.Update(currentUser))

	rr := httptest.NewRecorder()
	s.handleGenerate(rr, req)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	updated, err := storage.GetByID(currentUser.ID)
	require.NoError(t, err)
	require.Equal(t, "70009999", updated.FavoriteStore)
}

func TestHandleGenerate_GuestCanGenerateWhenUnderCookieLimit(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
		withTestGenerator(generator),
		withTestLocationServer(staticLocationLookup{location: &locations.Location{
			ID:      "70001001",
			Name:    "Test Store",
			ZipCode: "94105",
		}}),
	)
	t.Cleanup(s.Wait)

	req := httptest.NewRequest(http.MethodPost, "/recipes?location=70001001&date=2026-03-06&instructions=make+it+vegetarian", nil)
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "1"})
	rr := httptest.NewRecorder()

	s.handleGenerate(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected status %d, got %d", http.StatusSeeOther, rr.Code)
	}
	location := rr.Header().Get("Location")
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("failed to parse redirect location %q: %v", location, err)
	}
	if u.Path != "/recipes" || u.Query().Get("h") == "" || u.Query().Get(queryArgConversion) != "recipe_generation" {
		t.Fatalf("expected redirect to started recipe generation, got %q", location)
	}
	cookies := rr.Result().Cookies()
	var guestCookie *http.Cookie
	for _, cookie := range cookies {
		if cookie.Name == guest.ShoppingListCookieName {
			guestCookie = cookie
			break
		}
	}
	if guestCookie == nil || guestCookie.Value != "2" {
		t.Fatalf("expected guest shopping list cookie value 2, got %#v", guestCookie)
	}
	select {
	case <-generator.called:
	case <-time.After(time.Second):
		t.Fatal("expected guest generation to start")
	}
	captured := generator.LastParams()
	if captured == nil {
		t.Fatal("expected captured generation params")
	}
	if len(captured.LastRecipes) != 0 {
		t.Fatalf("expected guest generation without last recipes, got %#v", captured.LastRecipes)
	}
}

func TestHandleGenerate_GuestStartsAllowanceWhenShoppingListCookieMissing(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
		withTestGenerator(generator),
		withTestLocationServer(staticLocationLookup{location: &locations.Location{
			ID:      "70001001",
			Name:    "Test Store",
			ZipCode: "94105",
		}}),
	)

	req := httptest.NewRequest(http.MethodPost, "/recipes?location=70001001&date=2026-03-06&instructions=make+it+vegetarian", nil)
	req.AddCookie(&http.Cookie{Name: "some_other_cookie", Value: "present"})
	rr := httptest.NewRecorder()

	s.handleGenerate(rr, req)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	target, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/recipes", target.Path)
	require.NotEmpty(t, target.Query().Get(queryArgHash))
	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, guest.ShoppingListCookieName, cookies[0].Name)
	assert.Equal(t, "1", cookies[0].Value)
	select {
	case <-generator.called:
	case <-time.After(5 * time.Second):
		t.Fatal("expected first guest generation to start")
	}
	_, err = s.ParamsFromCache(t.Context(), target.Query().Get(queryArgHash))
	require.NoError(t, err)
}

func TestHandleGenerate_GuestResetsAllowanceWhenCookieInvalid(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
		withTestGenerator(generator),
		withTestLocationServer(staticLocationLookup{location: &locations.Location{
			ID:      "70001001",
			Name:    "Test Store",
			ZipCode: "94105",
		}}),
	)
	t.Cleanup(s.Wait)

	req := httptest.NewRequest(http.MethodPost, "/recipes?location=70001001&instructions=make+it+vegetarian", nil)
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "wat"})
	rr := httptest.NewRecorder()

	s.handleGenerate(rr, req)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	target, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "/recipes", target.Path)
	assert.NotEmpty(t, target.Query().Get(queryArgHash))
	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, guest.ShoppingListCookieName, cookies[0].Name)
	assert.Equal(t, "1", cookies[0].Value)
	select {
	case <-generator.called:
	case <-time.After(5 * time.Second):
		t.Fatal("expected guest generation to start after resetting invalid cookie")
	}
}

func TestHandleGenerate_GuestRedirectsToSignInWhenCookieLimitReached(t *testing.T) {
	// 8 AM in San Francisco still belongs to the previous shopping day.
	withNow(t, time.Date(2026, time.December, 9, 16, 0, 0, 0, time.UTC))
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
		withTestLocationServer(staticLocationLookup{location: &locations.Location{
			ID:      "70001001",
			Name:    "Test Store",
			ZipCode: "94105", Lat: new(37.8), Lon: new(-122.4),
		}}),
	)

	const notes = "Skip peanuts & sesame.\nUse <basil> + crème."
	for _, tc := range []struct{ referrer, notes, path, search string }{
		{"http://example.com/locations?zip=94105", "", "/locations", "zip=94105"},
		{"http://example.com/locations?zip=94105&location=old&chef_notes=old", "", "/locations", "zip=94105"},
		{"", "", "/locations", "lat=37.8&lon=-122.4"},
		{"http://example.com/locations?lat=37.8&lon=-122.4&instructions=seasonal", notes, "/locations", "lat=37.8&lon=-122.4&instructions=seasonal"},
		{"http://example.com/?campaign=abc", notes, "/", "campaign=abc"},
		{"http://example.com/index.html?campaign=abc", notes, "/index.html", "campaign=abc"},
		{"", notes, "/locations", "lat=37.8&lon=-122.4"},
		{"https://other.example/locations?zip=10001", notes, "/locations", "lat=37.8&lon=-122.4"},
	} {
		form := url.Values{"location": {"70001001"}, "instructions": {tc.notes}}
		req := httptest.NewRequest(http.MethodPost, "/recipes", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Referer", tc.referrer)
		req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "2"})
		rr := httptest.NewRecorder()
		s.handleGenerate(rr, req)

		require.Equal(t, http.StatusSeeOther, rr.Code)
		query, err := url.ParseQuery(tc.search)
		require.NoError(t, err)
		target := url.URL{Path: tc.path}
		query.Set("location", "70001001")
		query.Set("date", "2026-12-08")
		if tc.notes != "" {
			query.Set("chef_notes", notes)
			target.Fragment = "chef-notes-70001001"
		}
		target.RawQuery = query.Encode()
		require.Equal(t, auth.AccountRequiredPath(auth.AccountRequiredGenerationLimit, target.String()), rr.Header().Get("Location"))
	}
}

func TestHandleGenerate_GuestRedirectsToCachedHashWhenCacheHits(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
		withTestLocationServer(staticLocationLookup{location: &locations.Location{
			ID:      "70001001",
			Name:    "Test Store",
			ZipCode: "94105",
		}}),
	)

	p := DefaultParams(&locations.Location{ID: "70001001", Name: "Test Store", ZipCode: "94105"}, time.Date(2026, 3, 6, 9, 0, 0, 0, time.FixedZone("PST", -8*60*60)))
	p.Instructions = "make it vegetarian"
	hash := p.Hash()
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{{Title: "Cached Recipe", Description: "Already made"}},
	}, hash); err != nil {
		t.Fatalf("failed to seed shopping list: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/recipes?location=70001001&date=2026-03-06&instructions=make+it+vegetarian", nil)
	rr := httptest.NewRecorder()

	s.handleGenerate(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected status %d, got %d", http.StatusSeeOther, rr.Code)
	}
	location := rr.Header().Get("Location")
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("failed to parse redirect location %q: %v", location, err)
	}
	if got := u.Query().Get("h"); got != hash {
		t.Fatalf("expected redirect hash %q, got %q", hash, got)
	}
}

func TestHandleGenerate_SameRequestDifferentDirectivesProduceDifferentHashes(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	location := &locations.Location{
		ID:      "70001001",
		Name:    "Test Store",
		ZipCode: "94105",
	}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestLocationServer(staticLocationLookup{location: location}),
	)
	t.Cleanup(s.Wait)

	req := httptest.NewRequest(http.MethodPost, "/recipes?location=70001001&date=2026-03-06&instructions=make+it+vegetarian", nil)
	currentUser, err := storage.FromRequest(t.Context(), req, auth.DefaultMock())
	if err != nil {
		t.Fatalf("failed to seed user: %v", err)
	}

	runRequest := func(t *testing.T, directive string) string {
		t.Helper()

		currentUser.Directive = directive
		if err := storage.Update(currentUser); err != nil {
			t.Fatalf("failed to save user directive %q: %v", directive, err)
		}

		rr := httptest.NewRecorder()
		s.handleGenerate(rr, req.Clone(t.Context()))

		if rr.Code != http.StatusSeeOther {
			t.Fatalf("expected status %d, got %d", http.StatusSeeOther, rr.Code)
		}

		locationHeader := rr.Header().Get("Location")
		if locationHeader == "" {
			t.Fatal("expected redirect location")
		}
		redirectURL, err := url.Parse(locationHeader)
		if err != nil {
			t.Fatalf("failed to parse redirect location %q: %v", locationHeader, err)
		}
		hash := redirectURL.Query().Get("h")
		if hash == "" {
			t.Fatalf("expected redirect hash in %q", locationHeader)
		}

		savedParams, err := s.ParamsFromCache(t.Context(), hash)
		if err != nil {
			t.Fatalf("failed to load saved params for hash %q: %v", hash, err)
		}
		if got := savedParams.Directive; got != directive {
			t.Fatalf("expected saved directive %q, got %q", directive, got)
		}

		return hash
	}

	hash1 := runRequest(t, "No shellfish. Prefer high-protein dinners.")
	hash2 := runRequest(t, "Vegetarian meals only. Avoid mushrooms.")

	if hash1 == hash2 {
		t.Fatalf("expected different hashes for different directives, got %q", hash1)
	}
}

func TestHandleSingle_NormalizesLegacyOriginHashToCanonicalHash(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	p := DefaultParams(
		&locations.Location{ID: "70002001", Name: "Canonical Test Store"},
		time.Date(2026, 1, 25, 0, 0, 0, 0, time.UTC),
	)
	canonicalHash := p.Hash()
	legacyHash, ok := legacyRecipeHash(canonicalHash)
	if !ok {
		t.Fatal("expected to derive legacy recipe hash")
	}

	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save canonical params: %v", err)
	}

	recipe := ai.Recipe{
		Title:        "Sheet Pan Salmon",
		Description:  "Simple weeknight salmon dinner.",
		Ingredients:  []ai.Ingredient{{Name: "salmon", Quantity: "1 lb", Price: "$12"}},
		Instructions: []string{"Roast salmon and vegetables until done."},
		Health:       "High protein",
		DrinkPairing: "Pinot Noir",
		OriginHash:   legacyHash,
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, legacyHash, recipe)

	req := httptest.NewRequest(http.MethodGet, "/recipe/"+recipeHash, nil)
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSingle(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}

	body := rr.Body.String()
	if !strings.Contains(body, "/recipes?h="+canonicalHash) {
		t.Fatalf("expected recipe page to link to canonical hash %q; body: %s", canonicalHash, body)
	}
	if strings.Contains(body, "/recipes?h="+legacyHash) {
		t.Fatalf("expected recipe page not to link to legacy hash %q; body: %s", legacyHash, body)
	}
	if !strings.Contains(body, "Canonical Test Store") {
		t.Fatalf("expected canonical params location to render, body: %s", body)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store, no-cache, must-revalidate" {
		t.Fatalf("expected cache control header on recipe page, got %q", got)
	}
}

func TestHandleSingle_LegacyOriginHashFailWhenParamsMissing(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	p := DefaultParams(
		&locations.Location{ID: "70002002", Name: "Ignored"},
		time.Date(2026, 1, 25, 0, 0, 0, 0, time.UTC),
	)
	canonicalHash := p.Hash()
	legacyHash, ok := legacyRecipeHash(canonicalHash)
	if !ok {
		t.Fatal("expected to derive legacy recipe hash")
	}

	recipe := ai.Recipe{
		Title:        "Legacy Hash Recipe",
		Description:  "Recipe with legacy origin hash and no params record.",
		Ingredients:  []ai.Ingredient{{Name: "chicken", Quantity: "1 lb", Price: "$8"}},
		Instructions: []string{"Cook chicken until done."},
		Health:       "Protein rich",
		DrinkPairing: "Sparkling water",
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, legacyHash, recipe)

	req := httptest.NewRequest(http.MethodGet, "/recipe/"+recipeHash, nil)
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSingle(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("expected status %d, got %d", http.StatusInternalServerError, rr.Code)
	}
}

func TestHandleSingle_IncludesCachedWineRecommendation(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	p := DefaultParams(
		&locations.Location{ID: "70003001", Name: "Wine Store"},
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
	)
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}

	recipe := ai.Recipe{
		OriginHash:   originHash,
		ResponseID:   "resp-wine-single",
		Title:        "Roast Chicken",
		Description:  "Crisp skin and herbs.",
		Ingredients:  []ai.Ingredient{{Name: "chicken", Quantity: "1", Price: "$12"}},
		Instructions: []string{"Roast until done."},
		Health:       "High protein",
		DrinkPairing: "Pinot noir",
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	if err := s.saveWine(t.Context(), recipeHash, &ai.WineSelection{
		Wines: []ai.Ingredient{
			{Name: "Light Pinot Noir", Price: "$13.99"},
		},
		Commentary: "Balances the rich chicken skin.",
	}); err != nil {
		t.Fatalf("failed to save wine recommendation: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/recipe/"+recipeHash, nil)
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSingle(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d, body: %s", http.StatusOK, rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, "Light Pinot Noir") || !strings.Contains(body, "$13.99") {
		t.Fatalf("expected cached wine picks in response, got body: %s", body)
	}
	if !strings.Contains(body, "Balances the rich chicken skin.") {
		t.Fatalf("expected cached wine commentary in response, got body: %s", body)
	}
	if strings.Contains(body, "Choose a wine") {
		t.Fatalf("expected cached recommendation to replace the wine picker, got body: %s", body)
	}
}

func TestHandleSingle_UsesUserProfileForSavedState(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	p := DefaultParams(
		&locations.Location{ID: "70003002", Name: "Single Store"},
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
	)
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))

	recipe := ai.Recipe{
		OriginHash:   originHash,
		Title:        "Saved Single Recipe",
		Description:  "Saved from the list page.",
		Ingredients:  []ai.Ingredient{{Name: "chicken", Quantity: "1", Price: "$12"}},
		Instructions: []string{"Roast until done."},
		Health:       "High protein",
		DrinkPairing: "Pinot noir",
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	require.NoError(t, s.storage.Update(&utypes.User{
		ID:          "mock-clerk-user-id",
		Email:       []string{"you@careme.cooking"},
		CreatedAt:   time.Now(),
		ShoppingDay: time.Saturday.String(),
		LastRecipes: []utypes.Recipe{{
			Title:     recipe.Title,
			Hash:      recipeHash,
			CreatedAt: time.Now(),
		}},
	}))

	req := httptest.NewRequest(http.MethodGet, "/recipe/"+recipeHash, nil)
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSingle(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	require.Contains(t, body, `Dismiss`)
	require.NotContains(t, body, `>Save</button>`)
}

func TestHandleSingle_GuestSeesSaveButton(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore), withTestClerk(noSessionAuth{}))

	p := DefaultParams(
		&locations.Location{ID: "70003003", Name: "Single Store"},
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
	)
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))

	recipe := ai.Recipe{
		OriginHash:   originHash,
		Title:        "Guest Single Recipe",
		Description:  "Guests can see save.",
		Ingredients:  []ai.Ingredient{{Name: "beans", Quantity: "1 can"}},
		Instructions: []string{"Warm gently."},
		Health:       "Fiber rich",
		DrinkPairing: "Sparkling water",
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)

	req := httptest.NewRequest(http.MethodGet, "/recipe/"+recipeHash, nil)
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSingle(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	require.Contains(t, body, `hx-post="/recipe/`+recipeHash+`/save"`)
	require.Contains(t, body, `Save`)
	require.NotContains(t, body, `Dismiss`)
}

type noSessionAuth struct{}

func (n noSessionAuth) GetUserEmail(ctx context.Context, clerkUserID string) (string, error) {
	return "", nil
}

func (n noSessionAuth) GetUserIDFromRequest(r *http.Request) (string, bool) {
	return "", false
}

func (n noSessionAuth) WithAuthHTTP(handler http.Handler) http.Handler {
	return handler
}

func (n noSessionAuth) Register(mux routing.Registrar) {}

func TestHandleQuestion_RequiresSignedInUser(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore), withTestClerk(noSessionAuth{}))

	form := url.Values{
		"response_id":      {"resp-test"},
		"prompt_cache_key": {"careme:store-day:v1:test"},
		"question":         {"Can I swap the protein?"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/hash/question", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", "hash")
	rr := httptest.NewRecorder()

	s.handleQuestion(rr, req)

	require.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestHandleQuestion_RejectsNonHTMXRequest(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	form := url.Values{
		"response_id":      {"resp-test"},
		"prompt_cache_key": {"careme:store-day:v1:test"},
		"question":         {"Can I swap the protein?"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/hash/question", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("hash", "hash")
	rr := httptest.NewRecorder()

	s.handleQuestion(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected status %d, got %d", http.StatusBadRequest, rr.Code)
	}
}

func TestHandleRegenerateSingleRecipe_NoSession(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, withTestClerk(noSessionAuth{}))
	for _, tc := range []struct {
		hxRequest string
		status    int
		location  string
	}{
		{"", http.StatusSeeOther, signInPath("/recipe/hash")},
		{"true", http.StatusBadRequest, ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "/recipe/hash/regenerate", nil)
		req.Header.Set("HX-Request", tc.hxRequest)
		req.SetPathValue("hash", "hash")
		rr := httptest.NewRecorder()

		s.handleRegenerateSingleRecipe(rr, req)

		require.Equal(t, tc.status, rr.Code)
		require.Equal(t, tc.location, rr.Header().Get("Location"))
		require.Empty(t, rr.Header().Get("HX-Redirect"))
	}
}

func TestHandleRegenerateSingleRecipe_ReplacesSavedRecipeWithoutChangingShoppingList(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	generator := &captureQuestionGenerator{}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestGenerator(generator),
	)

	now := time.Now()
	params := DefaultParams(&locations.Location{ID: "70001001", Name: "Store"}, now)
	shoppingListHash := params.Hash()
	original := ai.Recipe{
		Title:        "Original Steak Dinner",
		Description:  "Original.",
		Ingredients:  []ai.Ingredient{{Name: "Steak", Quantity: "1 lb"}},
		Instructions: []string{"Cook steak.", "Serve."},
		OriginHash:   shoppingListHash,
		ResponseID:   "resp-original",
	}
	originalHash := original.ComputeHash()
	require.NoError(t, s.SaveParams(t.Context(), params))
	require.NoError(t, s.SaveRecipe(t.Context(), original))
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{original}}, shoppingListHash))
	require.NoError(t, s.saveThread(t.Context(), originalHash, []RecipeThreadEntry{{
		Question:   "Can I use skirt steak?",
		Answer:     "Yes.",
		ResponseID: "resp-question",
		CreatedAt:  now,
	}}))
	user := &utypes.User{
		ID:          "mock-clerk-user-id",
		Email:       []string{"you@careme.cooking"},
		CreatedAt:   now,
		ShoppingDay: time.Saturday.String(),
		LastRecipes: []utypes.Recipe{{Title: original.Title, Hash: originalHash, CreatedAt: now}},
	}
	require.NoError(t, storage.Update(user))

	req := httptest.NewRequest(http.MethodPost, "/recipe/"+url.PathEscape(originalHash)+"/regenerate", nil)
	req.SetPathValue("hash", originalHash)
	rr := httptest.NewRecorder()

	s.handleRegenerateSingleRecipe(rr, req)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	spinLocation := rr.Header().Get("Location")
	jobID := status.ID(originalHash, "resp-question")
	require.Equal(t, "/recipe/"+url.PathEscape(originalHash)+"/regen/"+jobID, spinLocation)
	require.NotContains(t, spinLocation, "resp-question")

	require.Eventually(t, func() bool {
		payload, loadErr := s.generationStatuses.Load(t.Context(), jobID)
		return loadErr == nil && payload.Redirect != ""
	}, time.Second, 10*time.Millisecond)
	payload, err := s.generationStatuses.Load(t.Context(), jobID)
	require.NoError(t, err)
	assert.NotEmpty(t, payload.Redirect)
	assert.Empty(t, payload.Failed)
	pollServer := newTestServer(t, withTestCache(cacheStore))

	htmxSpinReq := httptest.NewRequest(http.MethodGet, spinLocation, nil)
	htmxSpinReq.Header.Set("HX-Request", "true")
	htmxSpinReq.SetPathValue("hash", originalHash)
	htmxSpinReq.SetPathValue("jobID", jobID)
	htmxSpinRR := httptest.NewRecorder()
	pollServer.handleSingleRecipeRegeneration(htmxSpinRR, htmxSpinReq)
	require.Equal(t, http.StatusOK, htmxSpinRR.Code)
	htmxLocation := htmxSpinRR.Header().Get("HX-Redirect")
	require.Contains(t, htmxLocation, "/recipe/")
	require.NotContains(t, htmxLocation, "start=")

	spinReq := httptest.NewRequest(http.MethodGet, spinLocation, nil)
	spinReq.SetPathValue("hash", originalHash)
	spinReq.SetPathValue("jobID", jobID)
	spinRR := httptest.NewRecorder()
	pollServer.handleSingleRecipeRegeneration(spinRR, spinReq)
	require.Equal(t, http.StatusSeeOther, spinRR.Code)
	newLocation := spinRR.Header().Get("Location")
	require.Equal(t, newLocation, htmxLocation)
	require.Contains(t, newLocation, "/recipe/")
	newHash, err := url.PathUnescape(strings.TrimPrefix(newLocation, "/recipe/"))
	require.NoError(t, err)
	require.NotEqual(t, originalHash, newHash)

	updatedUser, err := storage.GetByID("mock-clerk-user-id")
	require.NoError(t, err)
	require.Len(t, updatedUser.LastRecipes, 1)
	assert.Equal(t, newHash, updatedUser.LastRecipes[0].Hash)
	assert.Equal(t, "Updated Skirt Steak Dinner", updatedUser.LastRecipes[0].Title)

	updatedRecipe, err := s.SingleFromCache(t.Context(), newHash)
	require.NoError(t, err)
	assert.Equal(t, originalHash, updatedRecipe.ParentHash)
	assert.Equal(t, shoppingListHash, updatedRecipe.OriginHash)

	shoppingList, err := s.FromCache(t.Context(), shoppingListHash)
	require.NoError(t, err)
	require.Len(t, shoppingList.Recipes, 1)
	assert.Equal(t, originalHash, shoppingList.Recipes[0].ComputeHash())

	duplicateRR := httptest.NewRecorder()
	s.handleRegenerateSingleRecipe(duplicateRR, req)
	require.Equal(t, http.StatusSeeOther, duplicateRR.Code)
	assert.Equal(t, spinLocation, duplicateRR.Header().Get("Location"))
	assert.Equal(t, 1, generator.regenerateCalls)

	require.NoError(t, s.generationStatuses.Start(t.Context(), jobID, ""))
	require.NoError(t, s.generationStatuses.Fail(t.Context(), jobID, fmt.Errorf("timed out")))
	timedOutReq := httptest.NewRequest(http.MethodGet, spinLocation, nil)
	timedOutReq.Header.Set("HX-Request", "true")
	timedOutReq.SetPathValue("hash", originalHash)
	timedOutReq.SetPathValue("jobID", jobID)
	timedOutRR := httptest.NewRecorder()
	s.handleSingleRecipeRegeneration(timedOutRR, timedOutReq)
	require.Equal(t, http.StatusOK, timedOutRR.Code)
	retryPath := "/recipe/" + url.PathEscape(originalHash) + "/regenerate"
	assert.Contains(t, timedOutRR.Body.String(), retryPath)
	assert.Contains(t, timedOutRR.Body.String(), "Try again, chef")

	retryReq := httptest.NewRequest(http.MethodPost, retryPath, nil)
	retryReq.SetPathValue("hash", originalHash)
	retryRR := httptest.NewRecorder()
	s.handleRegenerateSingleRecipe(retryRR, retryReq)
	require.Equal(t, http.StatusSeeOther, retryRR.Code)
	assert.Equal(t, spinLocation, retryRR.Header().Get("Location"))
	require.Eventually(t, func() bool {
		payload, loadErr := s.generationStatuses.Load(t.Context(), jobID)
		return loadErr == nil && payload.Redirect != ""
	}, time.Second, 10*time.Millisecond)
	assert.Equal(t, 2, generator.regenerateCalls)
	assert.Equal(t, "resp-question", generator.lastResponse.ID)
}

type failShoppingListCache struct {
	cache.ListCache
}

func (c *failShoppingListCache) Put(ctx context.Context, key, value string, opts cache.PutOptions) error {
	if strings.HasPrefix(key, ShoppingListCachePrefix) {
		return errors.New("shopping list save exploded")
	}
	return c.ListCache.Put(ctx, key, value, opts)
}

type captureKickgenerationGenerator struct {
	mu           sync.Mutex
	last         *generatorParams
	err          error
	called       chan struct{}
	shoppingList *ai.ShoppingList
}

func (c *captureKickgenerationGenerator) GenerateRecipes(ctx context.Context, p *generatorParams) (*ai.ShoppingList, error) {
	c.mu.Lock()
	clone := *p
	clone.LastRecipes = append([]string(nil), p.LastRecipes...)
	clone.PriorSavedHashes = append([]string(nil), p.PriorSavedHashes...)
	clone.Saved = append([]ai.Recipe(nil), p.Saved...)
	clone.Dismissed = append([]ai.Recipe(nil), p.Dismissed...)
	c.last = &clone
	c.mu.Unlock()
	if c.called != nil {
		select {
		case c.called <- struct{}{}:
		default:
		}
	}
	if c.err != nil {
		return nil, c.err
	}
	if c.shoppingList != nil {
		return c.shoppingList, nil
	}
	return &ai.ShoppingList{}, nil
}

func (c *captureKickgenerationGenerator) RegenerateRecipe(ctx context.Context, params *generatorParams, instructions []string, previous ai.ResponseRef) (*ai.Recipe, error) {
	panic("unexpected call to RegenerateRecipe")
}

func (c *captureKickgenerationGenerator) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	panic("unexpected call to AskQuestion")
}

func (c *captureKickgenerationGenerator) GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error) {
	panic("unexpected call to GenerateRecipeImage")
}

func (c *captureKickgenerationGenerator) Ready(ctx context.Context) error {
	return nil
}

func (c *captureKickgenerationGenerator) LastParams() *generatorParams {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		return nil
	}
	clone := *c.last
	clone.LastRecipes = append([]string(nil), c.last.LastRecipes...)
	clone.PriorSavedHashes = append([]string(nil), c.last.PriorSavedHashes...)
	clone.Saved = append([]ai.Recipe(nil), c.last.Saved...)
	clone.Dismissed = append([]ai.Recipe(nil), c.last.Dismissed...)
	return &clone
}

func TestKickgeneration_AvoidsRecentlyCookedAndSavedRecipes(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestGenerator(generator),
	)
	t.Cleanup(s.Wait)

	now := time.Now()
	cookedRecent := utypes.Recipe{Title: "Cooked Recently", Hash: "hash-cooked-recent", CreatedAt: now.Add(-48 * time.Hour)}
	notCookedRecent := utypes.Recipe{Title: "Only Saved", Hash: "hash-saved-recent", CreatedAt: now.Add(-24 * time.Hour)}
	tooOldCooked := utypes.Recipe{Title: "Cooked Too Old", Hash: "hash-cooked-old", CreatedAt: now.Add(-15 * 24 * time.Hour)}

	if err := s.SaveFeedback(t.Context(), cookedRecent.Hash, feedback.Feedback{Cooked: true, UpdatedAt: now}); err != nil {
		t.Fatalf("failed to seed cooked feedback: %v", err)
	}
	if err := s.SaveFeedback(t.Context(), notCookedRecent.Hash, feedback.Feedback{Cooked: false, UpdatedAt: now}); err != nil {
		t.Fatalf("failed to seed uncooked feedback: %v", err)
	}
	if err := s.SaveFeedback(t.Context(), tooOldCooked.Hash, feedback.Feedback{Cooked: true, UpdatedAt: now}); err != nil {
		t.Fatalf("failed to seed old cooked feedback: %v", err)
	}

	params := DefaultParams(&locations.Location{ID: "70001001", Name: "Store"}, now)
	AugmentParamsFromUser(t.Context(), utypes.User{LastRecipes: []utypes.Recipe{cookedRecent, notCookedRecent, tooOldCooked}}, s.FeedbackIO, params)
	require.NoError(t, s.kickgeneration(t.Context(), params, guestUser.ID))

	select {
	case <-generator.called:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for generator call")
	}

	captured := generator.LastParams()
	require.NotNil(t, captured)
	if got, want := captured.LastRecipes, []string{"Cooked Recently", "Only Saved"}; !slices.Equal(got, want) {
		t.Fatalf("expected recently cooked and saved recipes in avoid list, got %v", got)
	}
}

func TestKickgeneration_WritesGeneratorErrorsToStatus(t *testing.T) {
	t.Parallel()
	generator := &captureKickgenerationGenerator{err: errors.New("plan exploded")}
	statuses := newFakeStatusStore()
	s := newTestServer(t,
		withTestGenerator(generator),
		withTestStatusStore(statuses),
	)

	params := DefaultParams(&locations.Location{ID: "70001001", Name: "Store"}, time.Now())
	require.NoError(t, s.kickgeneration(t.Context(), params, guestUser.ID))
	s.Wait()

	require.EqualError(t, statuses.failure(params.Hash()), "plan exploded")
	progress, err := statuses.Load(t.Context(), params.Hash())
	require.NoError(t, err)
	assert.Equal(t, status.InitialMessage, progress.Message)
}

func TestKickgeneration_RecordsCompletedShoppingListForUser(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	require.NoError(t, storage.Update(&utypes.User{
		ID:          "shopping-list-user",
		Email:       []string{"chef@example.com"},
		ShoppingDay: time.Saturday.String(),
	}))
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestGenerator(&captureKickgenerationGenerator{}),
	)

	params := DefaultParams(&locations.Location{ID: "70001001", Name: "Neighborhood Market", Address: "1 Main St"}, time.Now())
	require.NoError(t, s.kickgeneration(t.Context(), params, "shopping-list-user"))
	s.Wait()

	user, err := storage.GetByID("shopping-list-user")
	require.NoError(t, err)
	require.Len(t, user.ShoppingLists, 1)
	assert.Equal(t, params.Hash(), user.ShoppingLists[0].Hash)
	assert.Equal(t, "Neighborhood Market", user.ShoppingLists[0].Name)
}

func TestKickgeneration_FailsWhenCompletedShoppingListCannotBeRecordedForUser(t *testing.T) {
	t.Parallel()
	statuses := newFakeStatusStore()
	s := newTestServer(t,
		withTestGenerator(&captureKickgenerationGenerator{}),
		withTestStatusStore(statuses),
	)
	params := DefaultParams(&locations.Location{ID: "70001001", Name: "Neighborhood Market"}, time.Now())

	require.NoError(t, s.kickgeneration(t.Context(), params, "missing-user"))
	s.Wait()

	err := statuses.failure(params.Hash())
	require.Error(t, err)
	assert.ErrorContains(t, err, "remember shopping list")
	assert.ErrorContains(t, err, "user not found")
}

func TestKickgeneration_WritesShoppingListSaveErrorsToStatus(t *testing.T) {
	t.Parallel()
	cacheStore := &failShoppingListCache{ListCache: cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))}
	statuses := newFakeStatusStore()
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestGenerator(&captureKickgenerationGenerator{}),
		withTestStatusStore(statuses),
	)

	params := DefaultParams(&locations.Location{ID: "70001001", Name: "Store"}, time.Now())
	require.NoError(t, s.kickgeneration(t.Context(), params, guestUser.ID))
	s.Wait()

	require.ErrorContains(t, statuses.failure(params.Hash()), "shopping list save exploded")
}

func TestSpinRendersGenerationProgress(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		htmx bool
		want string
	}{
		{name: "page", want: `hx-get="/recipes?h=spinner-hash"`},
		{name: "HTMX fragment", htmx: true, want: `hx-trigger="load delay:10s"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/recipes?h=spinner-hash", nil)
			if tt.htmx {
				req.Header.Set("HX-Request", "true")
			}

			spin(t.Context(), rr, req, "Still chopping")

			require.Equal(t, http.StatusOK, rr.Code)
			assert.Contains(t, rr.Body.String(), "Still chopping")
			assert.Contains(t, rr.Body.String(), tt.want)
			assert.Equal(t, tt.htmx, !strings.Contains(rr.Body.String(), "<!doctype html>"))
		})
	}
}

type captureQuestionGenerator struct {
	lastQuestion    string
	lastResponseID  string
	lastResponse    ai.ResponseRef
	regenerateCalls int
}

func (c *captureQuestionGenerator) GenerateRecipes(ctx context.Context, p *generatorParams) (*ai.ShoppingList, error) {
	return &ai.ShoppingList{}, nil
}

func (c *captureQuestionGenerator) RegenerateRecipe(ctx context.Context, params *generatorParams, instructions []string, previous ai.ResponseRef) (*ai.Recipe, error) {
	c.regenerateCalls++
	c.lastResponse = previous
	recipe := ai.Recipe{
		Title:        "Updated Skirt Steak Dinner",
		Description:  "Updated after questions.",
		Ingredients:  []ai.Ingredient{{Name: "Skirt steak", Quantity: "1 lb"}},
		Instructions: []string{"Cook the steak.", "Serve."},
		ResponseID:   "resp-regenerated",
	}
	return &recipe, nil
}

func (c *captureQuestionGenerator) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	c.lastQuestion = question
	c.lastResponseID = previous.ID
	c.lastResponse = previous
	return &ai.QuestionResponse{
		Answer:     "Try chicken thighs at the same cook time.",
		ResponseID: "resp-next",
	}, nil
}

func (c *captureQuestionGenerator) Ready(ctx context.Context) error {
	return nil
}

type countingImageGenerator struct {
	imageCalls   int
	panicOnImage bool
	imageBody    []byte
}

func (c *countingImageGenerator) GenerateStepImage(ctx context.Context, recipe ai.Recipe, step int) (*ai.GeneratedImage, error) {
	return c.GenerateRecipeImage(ctx, recipe)
}

func (c *countingImageGenerator) GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error) {
	if c.panicOnImage {
		panic("unexpected call to GenerateRecipeImage")
	}
	_ = ctx
	_ = recipe
	c.imageCalls++
	body := c.imageBody
	if len(body) == 0 {
		body = []byte("webp-bytes")
	}
	return &ai.GeneratedImage{
		Body: bytes.NewReader(body),
	}, nil
}

func seedQuestionConversation(t *testing.T, s *server, responseID string) string {
	t.Helper()

	p := DefaultParams(&locations.Location{ID: "70003002", Name: "Question Test Store"}, time.Now())
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}
	recipe := ai.Recipe{
		OriginHash:     originHash,
		PromptCacheKey: "careme:store-day:v1:test",
		Title:          "Roast Chicken",
		Description:    "Crisp skin and herbs.",
		Ingredients:    []ai.Ingredient{{Name: "chicken", Quantity: "1", Price: "$12"}},
		Instructions:   []string{"Roast until done."},
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{recipe},
	}, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}
	return recipeHash
}

func TestHandleQuestion_HTMXReturnsThreadFragment(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestGenerator(&captureQuestionGenerator{}),
	)

	recipeHash := seedQuestionConversation(t, s, "resp-test")

	form := url.Values{
		"response_id":      {"resp-test"},
		"prompt_cache_key": {"careme:store-day:v1:test"},
		"question":         {"Can I swap the protein?"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/question", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleQuestion(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	if got := rr.Header().Get("Location"); got != "" {
		t.Fatalf("expected no redirect location for HTMX request, got %q", got)
	}
	body := rr.Body.String()
	if !strings.Contains(body, `id="question-thread"`) {
		t.Fatalf("expected thread fragment in response, got body: %s", body)
	}
	if !strings.Contains(body, "Can I swap the protein?") {
		t.Fatalf("expected question in response, got body: %s", body)
	}
	if !strings.Contains(body, "Try chicken thighs at the same cook time.") {
		t.Fatalf("expected answer in response, got body: %s", body)
	}
	if got, want := s.generator.(*captureQuestionGenerator).lastResponseID, "resp-test"; got != want {
		t.Fatalf("expected generator response ID %q, got %q", want, got)
	}
	if got, want := s.generator.(*captureQuestionGenerator).lastResponse.PromptCacheKey, "careme:store-day:v1:test"; got != want {
		t.Fatalf("expected generator prompt cache key %q, got %q", want, got)
	}
	if !strings.Contains(body, `name="response_id" value="resp-next"`) {
		t.Fatalf("expected updated response id in thread fragment, got body: %s", body)
	}
	if !strings.Contains(body, `name="prompt_cache_key" value="careme:store-day:v1:test"`) {
		t.Fatalf("expected prompt cache key in thread fragment, got body: %s", body)
	}
	if !strings.Contains(body, `action="/recipe/`+recipeHash+`/regenerate"`) || !strings.Contains(body, "Tweak it, chef") {
		t.Fatalf("expected regenerate action after first question, got body: %s", body)
	}
	if !strings.Contains(body, `button.textContent='Tweaking...'; button.disabled=true;`) {
		t.Fatalf("expected regenerate action to show its pending state, got body: %s", body)
	}
}

func TestHandleQuestion_NoSessionHTMXSetsRedirectHeader(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore), withTestClerk(noSessionAuth{}))

	signedIn := newTestServer(t, withTestCache(cacheStore))
	hash := seedQuestionConversation(t, signedIn, "resp-test")
	form := url.Values{
		"response_id": {"resp-test"},
		"question":    {"Swap tofu & crème?\nWhat about <beans> + rice?"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+hash+"/question", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", hash)
	rr := httptest.NewRecorder()

	s.handleQuestion(rr, req)

	require.Equal(t, http.StatusUnauthorized, rr.Code)
	target := "/recipe/" + hash + "?question=" + url.QueryEscape(form.Get("question")) + "#question"
	require.Equal(t, signInPath(target), rr.Header().Get("HX-Redirect"))

	page := httptest.NewRecorder()
	get := httptest.NewRequest(http.MethodGet, strings.TrimSuffix(target, "#question"), nil)
	get.SetPathValue("hash", hash)
	signedIn.handleSingle(page, get)
	require.Equal(t, http.StatusOK, page.Code)
	assert.Contains(t, page.Body.String(), "Swap tofu &amp; crème?\nWhat about &lt;beans&gt; &#43; rice?</textarea>")
}

func TestHandleQuestion_PrependsRecipeTitleForModelQuestion(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	g := &captureQuestionGenerator{}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestGenerator(g),
	)

	recipeHash := seedQuestionConversation(t, s, "resp-test")

	form := url.Values{
		"response_id":      {"resp-test"},
		"prompt_cache_key": {"careme:store-day:v1:test"},
		"question":         {"Can I swap the protein?"},
		"recipe_title":     {"BBQ Pulled Pork"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/question", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleQuestion(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	if got, want := g.lastQuestion, "Regarding BBQ Pulled Pork: Can I swap the protein?"; got != want {
		t.Fatalf("expected generator question %q, got %q", want, got)
	}
}

func TestHandleRecipeImage_ServesCachedImageWithoutGenerator(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	g := &countingImageGenerator{panicOnImage: true}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withImageGenerator(g),
	)

	recipe := ai.Recipe{
		Title:        "Roast Chicken",
		Description:  "Crisp skin and herbs.",
		Ingredients:  []ai.Ingredient{{Name: "chicken", Quantity: "1", Price: "$12"}},
		Instructions: []string{"Roast until done."},
	}
	recipeHash := recipe.ComputeHash()
	imageBody := []byte{'R', 'I', 'F', 'F', 0x24, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' '}
	if err := s.images.Save(t.Context(), recipeHash, &ai.GeneratedImage{Body: bytes.NewReader(imageBody)}); err != nil {
		t.Fatalf("failed to seed recipe image: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/recipe/"+recipeHash+"/image", nil)
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleRecipeImage(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d, body: %s", http.StatusOK, rr.Code, rr.Body.String())
	}
	if got, want := rr.Header().Get("Content-Type"), http.DetectContentType(imageBody); got != want {
		t.Fatalf("expected %q content type, got %q", want, got)
	}
	if got := rr.Body.Bytes(); !bytes.Equal(got, imageBody) {
		t.Fatalf("expected cached image bytes %v, got %v", imageBody, got)
	}
	if got, want := g.imageCalls, 0; got != want {
		t.Fatalf("expected GenerateRecipeImage call count %d, got %d", want, got)
	}
}

func TestHandleSaveRecipe_SavesRecipeToUserProfile(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)

	recipe := ai.Recipe{
		Title:       "Save Me",
		Description: "Recipe to save",
		ResponseID:  "resp-123",
	}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{recipe},
	}, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	form := url.Values{"h": {originHash}}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSaveRecipe(rr, req)
	s.Wait()

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	require.JSONEq(t, `{"careme:saved-recipes-changed":{},"careme:recipe-saved":{}}`, rr.Header().Get("HX-Trigger"))
	require.Contains(t, rr.Body.String(), `id="shopping-recipe-`+strings.TrimRight(recipeHash, "=")+`"`)
	require.Contains(t, rr.Body.String(), `✓ Added`)
	require.Contains(t, rr.Body.String(), `Hide`)
	require.Contains(t, rr.Body.String(), `/dismiss"`)
	require.NotContains(t, rr.Body.String(), `/save"`)
	if !strings.Contains(rr.Body.String(), `id="shopping-finalize-controls"`) || !strings.Contains(rr.Body.String(), `hx-swap-oob="outerHTML"`) {
		t.Fatalf("expected finalize controls oob response, got body: %s", rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `/recipes/`+originHash+`/finalize`) {
		t.Fatalf("expected finalize button to become enabled after save, got body: %s", rr.Body.String())
	}

	user, err := storage.GetByID("mock-clerk-user-id")
	if err != nil {
		t.Fatalf("failed to load user: %v", err)
	}
	if len(user.LastRecipes) != 1 {
		t.Fatalf("expected one saved recipe, got %d", len(user.LastRecipes))
	}
	if user.LastRecipes[0].Hash != recipeHash {
		t.Fatalf("expected saved hash %q, got %q", recipeHash, user.LastRecipes[0].Hash)
	}
	selection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", originHash)
	if err != nil {
		t.Fatalf("failed to load selection: %v", err)
	}
	if len(selection.SavedHashes) != 1 || selection.SavedHashes[0] != recipeHash {
		t.Fatalf("expected saved selection with hash %q, got %#v", recipeHash, selection.SavedHashes)
	}
}

func TestHandleSaveRecipe_NoSessionReturnsToShoppingList(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore), withTestClerk(noSessionAuth{}))

	form := url.Values{"h": {"shopping-hash"}}
	req := httptest.NewRequest(http.MethodPost, "/recipe/hash/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", "hash")
	rr := httptest.NewRecorder()

	s.handleSaveRecipe(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	if got, want := rr.Header().Get("HX-Redirect"), auth.AccountRequiredPath(auth.AccountRequiredAddRecipe, "/recipes?h=shopping-hash"); got != want {
		t.Fatalf("expected HX-Redirect %q, got %q", want, got)
	}
}

func TestHandleSaveRecipe_NoSessionFromRecipePageReturnsToShoppingList(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore), withTestClerk(noSessionAuth{}))

	form := url.Values{"h": {"origin-hash"}, "source": {"recipe"}}
	req := httptest.NewRequest(http.MethodPost, "/recipe/recipe-hash/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", "recipe-hash")
	rr := httptest.NewRecorder()

	s.handleSaveRecipe(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, auth.AccountRequiredPath(auth.AccountRequiredAddRecipe, "/recipes?h=origin-hash"), rr.Header().Get("HX-Redirect"))
}

func TestHandleRecipes_ReturnAfterSignInDoesNotSaveRecipe(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)

	recipe := ai.Recipe{
		Title:       "Save After Login",
		Description: "Recipe to save after login",
		ResponseID:  "resp-save-after-login",
	}
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	hash := params.Hash()
	recipeHash := recipe.ComputeHash()
	require.NoError(t, s.SaveParams(t.Context(), params))
	saveRecipesForOrigin(t, s, hash, recipe)
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, hash))

	req := httptest.NewRequest(http.MethodGet, "/recipes?h="+hash+"&conversion="+string(templates.SignupCompletedConversion), nil)
	rr := httptest.NewRecorder()

	s.handleRecipes(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	selection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", hash)
	require.NoError(t, err)
	require.Empty(t, selection.SavedHashes)
	user, err := storage.GetByID("mock-clerk-user-id")
	require.NoError(t, err)
	require.Empty(t, user.LastRecipes)
	body := rr.Body.String()
	require.Contains(t, body, `hx-post="/recipe/`+recipeHash+`/save"`)
	require.Contains(t, body, "\n    Add\n")
	require.Contains(t, body, `.get("conversion")`)
}

func TestHandleSaveRecipe_UsesRequestHashForSelectionKey(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)

	recipe := ai.Recipe{
		Title:       "Save Me",
		Description: "Recipe to save",
		ResponseID:  "resp-123",
	}
	currentParams := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	currentHash := currentParams.Hash()
	if err := s.SaveParams(t.Context(), currentParams); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, "stale-origin-hash", recipe)
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{recipe},
	}, currentHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/save?h="+currentHash, nil)
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSaveRecipe(rr, req)
	s.Wait()

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	currentSelection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", currentHash)
	if err != nil {
		t.Fatalf("failed to load current hash selection: %v", err)
	}
	if len(currentSelection.SavedHashes) != 1 || currentSelection.SavedHashes[0] != recipeHash {
		t.Fatalf("expected saved selection under current hash, got %#v", currentSelection.SavedHashes)
	}
	staleSelection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", "stale-origin-hash")
	if err != nil {
		t.Fatalf("failed to load stale hash selection: %v", err)
	}
	if !staleSelection.empty() {
		t.Fatalf("expected no selection under stale origin hash, got %#v", staleSelection)
	}
}

func TestHandleSaveRecipe_RestoresDismissedRecipeCard(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)

	recipe := ai.Recipe{
		Title:        "Recovered Recipe",
		Description:  "Recipe to recover",
		Ingredients:  []ai.Ingredient{{Name: "ingredient1", Quantity: "1 cup", Price: "2.00"}},
		Instructions: []string{"Step 1"},
		Health:       "Healthy",
		DrinkPairing: "Water",
	}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, originHash))
	require.NoError(t, s.saveRecipeSelection(t.Context(), "mock-clerk-user-id", originHash, recipeSelection{
		DismissedHashes: []string{recipeHash},
	}))

	form := url.Values{"h": {originHash}}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSaveRecipe(rr, req)
	s.Wait()

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `id="shopping-recipe-`+strings.TrimRight(recipeHash, "=")+`"`)
	require.Contains(t, rr.Body.String(), `Recipe to recover`)
	require.Contains(t, rr.Body.String(), `Details`)
	require.Contains(t, rr.Body.String(), `✓ Added`)
	require.Contains(t, rr.Body.String(), `Hide`)
	require.Contains(t, rr.Body.String(), `/dismiss"`)
	require.NotContains(t, rr.Body.String(), `Set aside for this round.`)
	require.NotContains(t, rr.Body.String(), `/save"`)

	selection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", originHash)
	require.NoError(t, err)
	require.Equal(t, []string{recipeHash}, selection.SavedHashes)
	require.Empty(t, selection.DismissedHashes)
}

func TestHandleSaveRecipe_FromRecipePageReturnsSaveAction(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)

	recipe := ai.Recipe{
		Title:        "Single Recipe",
		Description:  "Recipe to save from detail page",
		Ingredients:  []ai.Ingredient{{Name: "ingredient1", Quantity: "1 cup", Price: "2.00"}},
		Instructions: []string{"Step 1"},
		Health:       "Healthy",
		DrinkPairing: "Water",
	}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, originHash))

	form := url.Values{"h": {originHash}, "source": {"recipe"}}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSaveRecipe(rr, req)
	s.Wait()

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `class="recipe-save-action"`)
	require.Contains(t, rr.Body.String(), `Dismiss`)
	require.NotContains(t, rr.Body.String(), `id="recipe-image-panel"`)
	require.NotContains(t, rr.Body.String(), `hx-swap-oob="innerHTML:#recipe-image-panel"`)
	require.NotContains(t, rr.Body.String(), `/recipe/`+recipeHash+`/image`)
	require.Contains(t, rr.Body.String(), `/dismiss"`)
	require.Contains(t, rr.Body.String(), `"source":"recipe"`)
	require.NotContains(t, rr.Body.String(), `id="shopping-recipe-`+strings.TrimRight(recipeHash, "=")+`"`)
	require.NotContains(t, rr.Body.String(), `Recipe to save from detail page`)
	require.NotContains(t, rr.Body.String(), `id="shopping-finalize-controls"`)
	require.NotContains(t, rr.Body.String(), `/save"`)
}

func TestHandleSaveRecipeDoesNotStartExtras(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	g := &captureQuestionGenerator{}
	ig := &countingImageGenerator{
		imageBody: []byte("saved-image-bytes"),
	}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestGenerator(g),
		withImageGenerator(ig),
	)

	recipe := ai.Recipe{
		Title:       "Background Save",
		Description: "Recipe to save",
	}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, originHash))

	form := url.Values{"h": {originHash}}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleSaveRecipe(rr, req)

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `id="shopping-recipe-`+strings.TrimRight(recipeHash, "=")+`"`)
	require.Contains(t, rr.Body.String(), `✓ Added`)
	require.Contains(t, rr.Body.String(), `/dismiss"`)

	s.Wait()
	hasWine, err := s.wineExists(t.Context(), recipeHash)
	require.NoError(t, err)
	assert.False(t, hasWine)
	assert.Equal(t, 0, ig.imageCalls)

	exists, err := s.images.Exists(t.Context(), recipeHash)
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestHandleDismissRecipe_RemovesRecipeFromUserProfile(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)

	recipe := ai.Recipe{
		Title:       "Dismiss Recipe",
		Description: "Recipe to dismiss",
		ResponseID:  "resp-123",
	}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	p.Saved = []ai.Recipe{recipe}
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{recipe},
	}, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	user := &utypes.User{
		ID:          "mock-clerk-user-id",
		Email:       []string{"you@careme.cooking"},
		CreatedAt:   time.Now(),
		ShoppingDay: "Saturday",
		LastRecipes: []utypes.Recipe{
			{
				Title:     "Keep Recipe",
				Hash:      "keep-hash",
				CreatedAt: time.Now().Add(-1 * time.Hour),
			},
			{
				Title:     "Dismiss Recipe",
				Hash:      recipeHash,
				CreatedAt: time.Now(),
			},
		},
	}
	if err := storage.Update(user); err != nil {
		t.Fatalf("failed to create user: %v", err)
	}

	form := url.Values{"h": {originHash}}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/dismiss", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleDismissRecipe(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	require.Empty(t, rr.Header().Get("HX-Trigger"))
	require.Contains(t, rr.Body.String(), `id="shopping-recipe-`+strings.TrimRight(recipeHash, "=")+`"`)
	require.Contains(t, rr.Body.String(), `/save"`)
	require.Contains(t, rr.Body.String(), `Restore`)
	require.NotContains(t, rr.Body.String(), `Dismissed`)
	require.NotContains(t, rr.Body.String(), `Hide`)
	require.NotContains(t, rr.Body.String(), `✓ Added`)
	require.NotContains(t, rr.Body.String(), `Recipe to dismiss`)
	require.NotContains(t, rr.Body.String(), `Details`)
	if !strings.Contains(rr.Body.String(), `id="shopping-finalize-controls"`) || !strings.Contains(rr.Body.String(), `hx-swap-oob="outerHTML"`) {
		t.Fatalf("expected finalize controls oob response, got body: %s", rr.Body.String())
	}

	updated, err := storage.GetByID("mock-clerk-user-id")
	if err != nil {
		t.Fatalf("failed to load user: %v", err)
	}
	if len(updated.LastRecipes) != 1 {
		t.Fatalf("expected one recipe after dismiss, got %d", len(updated.LastRecipes))
	}
	if updated.LastRecipes[0].Hash != "keep-hash" {
		t.Fatalf("expected remaining hash keep-hash, got %q", updated.LastRecipes[0].Hash)
	}
	selection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", originHash)
	if err != nil {
		t.Fatalf("failed to load selection: %v", err)
	}
	if len(selection.DismissedHashes) != 1 || selection.DismissedHashes[0] != recipeHash {
		t.Fatalf("expected dismissed selection with hash %q, got %#v", recipeHash, selection.DismissedHashes)
	}
}

func TestHandleDismissRecipe_FromRecipePageReturnsSaveAction(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)

	recipe := ai.Recipe{
		Title:       "Single Recipe",
		Description: "Recipe to dismiss from detail page",
	}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	p.Saved = []ai.Recipe{recipe}
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, originHash, recipe)
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, originHash))

	user := &utypes.User{
		ID:          "mock-clerk-user-id",
		Email:       []string{"you@careme.cooking"},
		CreatedAt:   time.Now(),
		ShoppingDay: "Saturday",
		LastRecipes: []utypes.Recipe{
			{
				Title:     "Single Recipe",
				Hash:      recipeHash,
				CreatedAt: time.Now(),
			},
		},
	}
	require.NoError(t, storage.Update(user))

	form := url.Values{"h": {originHash}, "source": {"recipe"}}
	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/dismiss", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleDismissRecipe(rr, req)

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `class="recipe-save-action"`)
	require.Contains(t, rr.Body.String(), `Save`)
	require.Contains(t, rr.Body.String(), `/save"`)
	require.Contains(t, rr.Body.String(), `"source":"recipe"`)
	require.NotContains(t, rr.Body.String(), `id="shopping-recipe-`+strings.TrimRight(recipeHash, "=")+`"`)
	require.NotContains(t, rr.Body.String(), `Recipe to dismiss from detail page`)
	require.NotContains(t, rr.Body.String(), `id="shopping-finalize-controls"`)
	require.NotContains(t, rr.Body.String(), `/dismiss"`)
}

func TestHandleDismissRecipe_NoSession(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore), withTestClerk(noSessionAuth{}))

	for _, tc := range []struct {
		source, listHash string
		status           int
		redirect         string
	}{
		{"recipe", "list+hash", http.StatusUnauthorized, signInPath("/recipe/hash")},
		{"", "list+hash", http.StatusUnauthorized, signInPath("/recipes?h=list%2Bhash")},
		{"", "", http.StatusBadRequest, ""},
	} {
		form := url.Values{"source": {tc.source}, "h": {tc.listHash}}
		req := httptest.NewRequest(http.MethodPost, "/recipe/hash/dismiss", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.SetPathValue("hash", "hash")
		rr := httptest.NewRecorder()

		s.handleDismissRecipe(rr, req)

		require.Equal(t, tc.status, rr.Code)
		require.Equal(t, tc.redirect, rr.Header().Get("HX-Redirect"))
	}
}

func TestHandleFinalize_RejectsNativePost(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/recipes/list/finalize", nil)
	req.SetPathValue("hash", "list")
	rr := httptest.NewRecorder()

	s.handleFinalize(rr, req)

	require.Equal(t, http.StatusBadRequest, rr.Code)
	require.Contains(t, rr.Body.String(), "htmx request required")
}

func TestHandleFinalize_NoSessionReturnsToShoppingListControls(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, withTestClerk(noSessionAuth{}))
	req := httptest.NewRequest(http.MethodPost, "/recipes/list+hash/finalize", nil)
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", "list+hash")
	rr := httptest.NewRecorder()

	s.handleFinalize(rr, req)

	require.Equal(t, http.StatusUnauthorized, rr.Code)
	require.Equal(t, signInPath("/recipes?h=list%2Bhash#shopping-finalize-controls"), rr.Header().Get("HX-Redirect"))
}

func TestHandleDismissRecipe_UsesRequestHashForSelectionKey(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)

	recipe := ai.Recipe{
		Title:       "Dismiss Recipe",
		Description: "Recipe to dismiss",
		ResponseID:  "resp-123",
	}
	currentParams := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	currentHash := currentParams.Hash()
	if err := s.SaveParams(t.Context(), currentParams); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}
	recipeHash := recipe.ComputeHash()
	saveRecipesForOrigin(t, s, "stale-origin-hash", recipe)
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{recipe},
	}, currentHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	user := &utypes.User{
		ID:          "mock-clerk-user-id",
		Email:       []string{"you@careme.cooking"},
		CreatedAt:   time.Now(),
		ShoppingDay: "Saturday",
		LastRecipes: []utypes.Recipe{
			{
				Title:     "Dismiss Recipe",
				Hash:      recipeHash,
				CreatedAt: time.Now(),
			},
		},
	}
	if err := storage.Update(user); err != nil {
		t.Fatalf("failed to create user: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/recipe/"+recipeHash+"/dismiss?h="+currentHash, nil)
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", recipeHash)
	rr := httptest.NewRecorder()

	s.handleDismissRecipe(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	currentSelection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", currentHash)
	if err != nil {
		t.Fatalf("failed to load current hash selection: %v", err)
	}
	if len(currentSelection.DismissedHashes) != 1 || currentSelection.DismissedHashes[0] != recipeHash {
		t.Fatalf("expected dismissed selection under current hash, got %#v", currentSelection.DismissedHashes)
	}
	staleSelection, err := s.loadRecipeSelection(t.Context(), "mock-clerk-user-id", "stale-origin-hash")
	if err != nil {
		t.Fatalf("failed to load stale hash selection: %v", err)
	}
	if !staleSelection.empty() {
		t.Fatalf("expected no selection under stale origin hash, got %#v", staleSelection)
	}
}

func TestHandleRegenerate_UsesServerSideSelectionAndRedirects(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)
	t.Cleanup(s.Wait)
	currentUser, err := storage.FromRequest(t.Context(), httptest.NewRequest(http.MethodGet, "/recipes", nil), auth.DefaultMock())
	require.NoError(t, err)
	currentUser.Directive = "No shellfish"
	require.NoError(t, storage.Update(currentUser))

	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}

	savedRecipe := ai.Recipe{Title: "Saved Recipe", Description: "Saved", ResponseID: "resp-saved"}
	dismissedRecipe := ai.Recipe{Title: "Dismissed Recipe", Description: "Dismissed", ResponseID: "resp-dismissed"}
	saveRecipesForOrigin(t, s, originHash, savedRecipe, dismissedRecipe)
	shoppingList := &ai.ShoppingList{
		Recipes: []ai.Recipe{savedRecipe, dismissedRecipe},
		Plan:    &ai.MenuPlan{ResponseID: "resp-menu-original"},
	}
	if err := s.SaveShoppingList(t.Context(), shoppingList, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	selection := recipeSelection{
		SavedHashes:     []string{savedRecipe.ComputeHash()},
		DismissedHashes: []string{dismissedRecipe.ComputeHash()},
	}
	if err := s.saveRecipeSelection(t.Context(), "mock-clerk-user-id", originHash, selection); err != nil {
		t.Fatalf("failed to save selection: %v", err)
	}

	form := url.Values{"instructions": {"make it vegetarian"}}
	req := httptest.NewRequest(http.MethodPost, "/recipes/"+originHash+"/regenerate", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", originHash)
	rr := httptest.NewRecorder()

	s.handleRegenerate(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	location := rr.Header().Get("HX-Redirect")
	if location == "" {
		t.Fatal("expected HX-Redirect header")
	}
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("failed to parse HX-Redirect: %v", err)
	}
	newHash := u.Query().Get("h")
	if newHash == "" {
		t.Fatalf("expected redirect hash in %q", location)
	}
	if newHash == originHash {
		t.Fatal("expected a new hash after regenerate")
	}
	page := httptest.NewRecorder()
	s.handleRecipes(page, httptest.NewRequest(http.MethodGet, "/recipes?h="+newHash, nil))
	require.Equal(t, http.StatusOK, page.Code)
	require.NotContains(t, page.Body.String(), "Recipe generation did not start.")
	_, err = s.generationStatuses.Load(t.Context(), newHash)
	require.NoError(t, err, "redirect must point to the generation that was started")

	updatedParams, err := s.ParamsFromCache(t.Context(), newHash)
	if err != nil {
		t.Fatalf("failed to load new params: %v", err)
	}
	if updatedParams.Instructions != "make it vegetarian" {
		t.Fatalf("expected instructions to persist, got %q", updatedParams.Instructions)
	}
	require.Equal(t, currentUser.Directive, updatedParams.Directive)
	require.Equal(t, newHash, updatedParams.Hash())
	if len(updatedParams.Saved) != 1 || updatedParams.Saved[0].ComputeHash() != savedRecipe.ComputeHash() {
		t.Fatalf("expected saved recipe selection to persist in params, got %#v", updatedParams.Saved)
	}
	if len(updatedParams.Dismissed) != 1 || updatedParams.Dismissed[0].ComputeHash() != dismissedRecipe.ComputeHash() {
		t.Fatalf("expected dismissed recipe selection to persist in params, got %#v", updatedParams.Dismissed)
	}
}

func TestHandleRegenerate_GuestUsesRemainingGenerationAndRedirects(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
		withTestGenerator(generator),
	)
	t.Cleanup(s.Wait)

	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}
	recipe := ai.Recipe{Title: "Guest Recipe", Description: "Guest", ResponseID: "resp-guest"}
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{recipe},
		Plan: &ai.MenuPlan{
			ResponseID:     "resp-menu-original",
			PromptCacheKey: "careme:store-day:v1:test",
		},
	}, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	form := url.Values{"instructions": {"make it vegetarian"}}
	req := httptest.NewRequest(http.MethodPost, "/recipes/"+originHash+"/regenerate", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "1"})
	req.SetPathValue("hash", originHash)
	rr := httptest.NewRecorder()

	s.handleRegenerate(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	location := rr.Header().Get("HX-Redirect")
	if location == "" {
		t.Fatal("expected HX-Redirect header")
	}
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("failed to parse HX-Redirect: %v", err)
	}
	newHash := u.Query().Get("h")
	if newHash == "" || newHash == originHash {
		t.Fatalf("expected new regenerate hash, got %q", newHash)
	}
	var guestCookie *http.Cookie
	for _, cookie := range rr.Result().Cookies() {
		if cookie.Name == guest.ShoppingListCookieName {
			guestCookie = cookie
			break
		}
	}
	if guestCookie == nil || guestCookie.Value != "2" {
		t.Fatalf("expected guest generation cookie value 2, got %#v", guestCookie)
	}
	select {
	case <-generator.called:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for generator call")
	}
	captured := generator.LastParams()
	require.NotNil(t, captured)
	require.Equal(t, "make it vegetarian", captured.Instructions)
	require.Equal(t, "resp-menu-original", captured.PreviousMenuPlanResponseID)
	require.Equal(t, "careme:store-day:v1:test", captured.PreviousMenuPlanPromptCacheKey)
	require.Empty(t, captured.Saved)
	require.Len(t, captured.Dismissed, 1)
	require.Equal(t, recipe.ComputeHash(), captured.Dismissed[0].ComputeHash())
	require.Empty(t, captured.LastRecipes)
}

func TestHandleRegenerate_PreparationFailureReturnsInternalServerError(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, withTestCache(cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))))

	req := httptest.NewRequest(http.MethodPost, "/recipes/missing-hash/regenerate", nil)
	req.SetPathValue("hash", "missing-hash")
	rr := httptest.NewRecorder()

	s.handleRegenerate(rr, req)

	require.Equal(t, http.StatusInternalServerError, rr.Code)
	require.Equal(t, "failed to prepare regeneration\n", rr.Body.String())
}

func TestHandleRegenerate_GuestStartsAllowanceWhenCookieMissing(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
		withTestGenerator(generator),
	)
	t.Cleanup(s.Wait)
	p := DefaultParams(&locations.Location{ID: "70001001", Name: "Test Store"}, time.Now())
	require.NoError(t, s.SaveParams(t.Context(), p))
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{{Title: "Original dinner"}},
	}, p.Hash()))

	req := httptest.NewRequest(http.MethodPost, "/recipes/"+p.Hash()+"/regenerate", nil)
	req.SetPathValue("hash", p.Hash())
	rr := httptest.NewRecorder()

	s.handleRegenerate(rr, req)

	require.Equal(t, http.StatusSeeOther, rr.Code)
	target, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "/recipes", target.Path)
	assert.NotEmpty(t, target.Query().Get(queryArgHash))
	assert.NotEqual(t, p.Hash(), target.Query().Get(queryArgHash))
	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, guest.ShoppingListCookieName, cookies[0].Name)
	assert.Equal(t, "1", cookies[0].Value)
	select {
	case <-generator.called:
	case <-time.After(5 * time.Second):
		t.Fatal("expected guest regeneration to start")
	}
}

func TestHandleRegenerate_GuestRedirectsToSignInWhenCookieLimitReached(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
	)

	form := url.Values{"instructions": {"make it vegetarian"}}
	req := httptest.NewRequest(http.MethodPost, "/recipes/origin-hash/regenerate", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "2"})
	req.SetPathValue("hash", "origin-hash")
	rr := httptest.NewRecorder()

	s.handleRegenerate(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected status %d, got %d", http.StatusSeeOther, rr.Code)
	}
	returnTo := shoppingListArgs(map[string]string{
		queryArgHash:         "origin-hash",
		queryArgInstructions: "make it vegetarian",
	})
	if got, want := rr.Header().Get("Location"), auth.AccountRequiredPath(auth.AccountRequiredGenerationLimit, returnTo); got != want {
		t.Fatalf("expected redirect location %q, got %q", want, got)
	}
}

func TestHandleRegenerate_GuestHTMXRedirectsToSignInWhenCookieLimitReached(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestClerk(noSessionAuth{}),
	)

	req := httptest.NewRequest(http.MethodPost, "/recipes/origin-hash/regenerate", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "2"})
	req.SetPathValue("hash", "origin-hash")
	rr := httptest.NewRecorder()

	s.handleRegenerate(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	returnTo := shoppingListArgs(map[string]string{queryArgHash: "origin-hash"})
	if got, want := rr.Header().Get("HX-Redirect"), auth.AccountRequiredPath(auth.AccountRequiredGenerationLimit, returnTo); got != want {
		t.Fatalf("expected HX-Redirect %q, got %q", want, got)
	}
}

func TestHandleRecipes_ReturnFromSignInPreservesChefNoteWithoutRegenerating(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestGenerator(generator),
	)
	t.Cleanup(s.Wait)

	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	require.NoError(t, s.SaveParams(t.Context(), p))
	recipe := ai.Recipe{Title: "Guest Recipe", Description: "Guest", ResponseID: "resp-guest"}
	require.NoError(t, s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{recipe},
		Plan:    &ai.MenuPlan{ResponseID: "resp-menu-original"},
	}, originHash))

	target := shoppingListArgs(map[string]string{
		queryArgHash:         originHash,
		queryArgInstructions: "make it vegetarian",
	})
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rr := httptest.NewRecorder()

	s.handleRecipes(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), `name="instructions"`)
	require.Contains(t, rr.Body.String(), `value="make it vegetarian"`)

	select {
	case <-generator.called:
		t.Fatal("returning from sign-in should not regenerate recipes")
	default:
	}
}

func TestHandleRegenerate_PassesPriorSavedHashesAndDismissesUnsavedRecipesToGenerator(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestGenerator(generator),
	)
	t.Cleanup(s.Wait)

	alreadySaved := ai.Recipe{Title: "Already Saved", Description: "Saved earlier", ResponseID: "resp-already"}
	newlySaved := ai.Recipe{Title: "Newly Saved", Description: "Saved now", ResponseID: "resp-newly"}
	available := ai.Recipe{Title: "Still Available", Description: "Fresh", ResponseID: "resp-available"}

	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	p.Saved = []ai.Recipe{alreadySaved}
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}

	saveRecipesForOrigin(t, s, originHash, alreadySaved, newlySaved, available)
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{alreadySaved, newlySaved, available},
		Plan:    &ai.MenuPlan{ResponseID: "resp-menu-old"},
	}, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	if err := s.saveRecipeSelection(t.Context(), "mock-clerk-user-id", originHash, recipeSelection{
		SavedHashes: []string{alreadySaved.ComputeHash(), newlySaved.ComputeHash()},
	}); err != nil {
		t.Fatalf("failed to save selection: %v", err)
	}

	form := url.Values{"instructions": {"make it faster"}}
	req := httptest.NewRequest(http.MethodPost, "/recipes/"+originHash+"/regenerate", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", originHash)
	rr := httptest.NewRecorder()

	s.handleRegenerate(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}

	select {
	case <-generator.called:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for generator call")
	}

	captured := generator.LastParams()
	require.NotNil(t, captured)
	if got, want := captured.PriorSavedHashes, []string{alreadySaved.ComputeHash()}; !slices.Equal(got, want) {
		t.Fatalf("expected prior saved hashes %v, got %v", want, got)
	}
	if got := captured.PreviousMenuPlanResponseID; got != "resp-menu-old" {
		t.Fatalf("expected previous menu plan response id %q, got %q", "resp-menu-old", got)
	}
	if len(captured.Saved) != 2 {
		t.Fatalf("expected both current saved recipes, got %#v", captured.Saved)
	}
	if len(captured.Dismissed) != 1 || captured.Dismissed[0].ComputeHash() != available.ComputeHash() {
		t.Fatalf("expected only unsaved current recipes to be dismissed, got %#v", captured.Dismissed)
	}
}

func TestHandleRegenerate_AllRecipesSavedDoesNotCarryBaseDismissed(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
		withTestGenerator(generator),
	)
	t.Cleanup(s.Wait)

	savedRecipe := ai.Recipe{Title: "Saved Recipe", Description: "Saved", ResponseID: "resp-saved"}
	staleDismissedRecipe := ai.Recipe{Title: "Old Dismissed Recipe", Description: "Dismissed earlier", ResponseID: "resp-old"}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	p.Saved = []ai.Recipe{savedRecipe}
	p.Dismissed = []ai.Recipe{staleDismissedRecipe}
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}

	saveRecipesForOrigin(t, s, originHash, savedRecipe, staleDismissedRecipe)
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{savedRecipe},
	}, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	form := url.Values{"instructions": {"make it brighter"}}
	req := httptest.NewRequest(http.MethodPost, "/recipes/"+originHash+"/regenerate", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", originHash)
	rr := httptest.NewRecorder()

	s.handleRegenerate(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	select {
	case <-generator.called:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for generator call")
	}

	captured := generator.LastParams()
	require.NotNil(t, captured)
	if len(captured.Saved) != 1 || captured.Saved[0].ComputeHash() != savedRecipe.ComputeHash() {
		t.Fatalf("expected saved recipe to persist, got %#v", captured.Saved)
	}
	if len(captured.Dismissed) != 0 {
		t.Fatalf("expected stale dismissed recipe to be dropped, got %#v", captured.Dismissed)
	}
}

func TestHandleFinalize_UsesServerSideSelection(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	storage := users.NewStorage(cacheStore)
	s := newTestServer(t,
		withTestCache(cacheStore),
		withTestStorage(storage),
	)
	require.NoError(t, storage.Update(&utypes.User{
		ID:          "mock-clerk-user-id",
		Email:       []string{"chef@example.com"},
		ShoppingDay: time.Saturday.String(),
	}))

	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}

	savedRecipe := ai.Recipe{Title: "Saved Recipe", Description: "Saved", ResponseID: "resp-saved"}
	dismissedRecipe := ai.Recipe{Title: "Dismissed Recipe", Description: "Dismissed", ResponseID: "resp-dismissed"}
	saveRecipesForOrigin(t, s, originHash, savedRecipe, dismissedRecipe)
	require.NoError(t, s.saveWine(t.Context(), savedRecipe.ComputeHash(), &ai.WineSelection{Wines: []ai.Ingredient{}}))
	shoppingList := &ai.ShoppingList{
		Recipes: []ai.Recipe{savedRecipe, dismissedRecipe},
		Plan:    &ai.MenuPlan{ResponseID: "resp-menu-original"},
	}
	if err := s.SaveShoppingList(t.Context(), shoppingList, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	selection := recipeSelection{
		SavedHashes:     []string{savedRecipe.ComputeHash()},
		DismissedHashes: []string{dismissedRecipe.ComputeHash()},
	}
	if err := s.saveRecipeSelection(t.Context(), "mock-clerk-user-id", originHash, selection); err != nil {
		t.Fatalf("failed to save selection: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/recipes/"+originHash+"/finalize", nil)
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", originHash)
	rr := httptest.NewRecorder()

	s.handleFinalize(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	location := rr.Header().Get("HX-Redirect")
	if location == "" {
		t.Fatal("expected HX-Redirect header")
	}
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("failed to parse HX-Redirect: %v", err)
	}
	finalHash := u.Query().Get("h")
	if finalHash == "" {
		t.Fatalf("expected redirect hash in %q", location)
	}

	finalList, err := s.FromCache(t.Context(), finalHash)
	if err != nil {
		t.Fatalf("failed to load finalized list: %v", err)
	}
	if len(finalList.Recipes) != 1 || finalList.Recipes[0].ComputeHash() != savedRecipe.ComputeHash() {
		t.Fatalf("expected only saved recipe in finalized list, got %#v", finalList.Recipes)
	}
	if finalList.Plan == nil || finalList.Plan.ResponseID != "resp-menu-original" {
		t.Fatalf("expected finalized list to preserve menu plan response id, got %+v", finalList.Plan)
	}
}

func TestParamsForAction_PreservesBaseSavedSelectionAndDropsBaseDismissedWhenSelectionCacheEmpty(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	savedRecipe := ai.Recipe{Title: "Saved Recipe", Description: "Saved"}
	dismissedRecipe := ai.Recipe{Title: "Dismissed Recipe", Description: "Dismissed"}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	p.Saved = []ai.Recipe{savedRecipe}
	p.Dismissed = []ai.Recipe{dismissedRecipe}
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{savedRecipe, dismissedRecipe},
	}, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	updated, err := paramsForAction(t.Context(), originHash, "user-1", "make it vegetarian", s.recipeio)
	if err != nil {
		t.Fatalf("paramsForAction failed: %v", err)
	}

	if updated.Instructions != "make it vegetarian" {
		t.Fatalf("expected instructions to update, got %q", updated.Instructions)
	}
	if len(updated.Saved) != 1 || updated.Saved[0].ComputeHash() != savedRecipe.ComputeHash() {
		t.Fatalf("expected saved recipes from params to persist, got %#v", updated.Saved)
	}
	if len(updated.Dismissed) != 0 {
		t.Fatalf("expected dismissed recipes from params to be dropped, got %#v", updated.Dismissed)
	}
}

func TestParamsForAction_MergesSelectionAndRemovesOppositeRecipes(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	savedRecipe := ai.Recipe{Title: "Saved Recipe", Description: "Saved"}
	dismissedRecipe := ai.Recipe{Title: "Dismissed Recipe", Description: "Dismissed"}
	p := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	p.Saved = []ai.Recipe{savedRecipe}
	p.Dismissed = []ai.Recipe{dismissedRecipe}
	originHash := p.Hash()
	if err := s.SaveParams(t.Context(), p); err != nil {
		t.Fatalf("failed to save params: %v", err)
	}
	if err := s.SaveShoppingList(t.Context(), &ai.ShoppingList{
		Recipes: []ai.Recipe{savedRecipe, dismissedRecipe},
	}, originHash); err != nil {
		t.Fatalf("failed to save shopping list: %v", err)
	}

	if err := s.saveRecipeSelection(t.Context(), "user-1", originHash, recipeSelection{
		SavedHashes:     []string{dismissedRecipe.ComputeHash()},
		DismissedHashes: []string{savedRecipe.ComputeHash()},
	}); err != nil {
		t.Fatalf("failed to save selection: %v", err)
	}

	updated, err := paramsForAction(t.Context(), originHash, "user-1", "", s.recipeio)
	if err != nil {
		t.Fatalf("paramsForAction failed: %v", err)
	}

	if len(updated.Saved) != 1 || updated.Saved[0].ComputeHash() != dismissedRecipe.ComputeHash() {
		t.Fatalf("expected selection to move dismissed recipe into saved, got %#v", updated.Saved)
	}
	if len(updated.Dismissed) != 1 || updated.Dismissed[0].ComputeHash() != savedRecipe.ComputeHash() {
		t.Fatalf("expected selection to move saved recipe into dismissed, got %#v", updated.Dismissed)
	}
}

func TestHandleFeedback_CookedButtonSavesCookedState(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	form := url.Values{
		"cooked": {"true"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/hash/feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", "hash")
	rr := httptest.NewRecorder()

	s.handleFeedback(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "Saved") {
		t.Fatalf("expected success message, got body: %s", rr.Body.String())
	}
	assert.Contains(t, rr.Body.String(), `<span aria-hidden="true">✓</span>`)
	assert.Contains(t, rr.Body.String(), `<span class="sr-only">Saved</span>`)

	feedback, err := s.FeedbackFromCache(t.Context(), "hash")
	if err != nil {
		t.Fatalf("expected feedback to be saved: %v", err)
	}
	if !feedback.Cooked {
		t.Fatal("expected cooked=true")
	}
	if feedback.Stars != 0 {
		t.Fatalf("expected stars=0, got %d", feedback.Stars)
	}
	if feedback.Comment != "" {
		t.Fatalf("expected empty comment, got %q", feedback.Comment)
	}
}

func TestHandleFeedback_SavesStarsAndComment(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	form := url.Values{
		"cooked":   {"true"},
		"stars":    {"4"},
		"feedback": {"Great flavor and easy cleanup."},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/hash/feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", "hash")
	rr := httptest.NewRecorder()

	s.handleFeedback(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}

	feedback, err := s.FeedbackFromCache(t.Context(), "hash")
	if err != nil {
		t.Fatalf("expected feedback to be saved: %v", err)
	}
	if !feedback.Cooked {
		t.Fatal("expected cooked=true")
	}
	if feedback.Stars != 4 {
		t.Fatalf("expected stars=4, got %d", feedback.Stars)
	}
	if feedback.Comment != "Great flavor and easy cleanup." {
		t.Fatalf("unexpected comment: %q", feedback.Comment)
	}
}

func TestHandleFeedback_NoSessionHTMXSetsRedirectHeader(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore), withTestClerk(noSessionAuth{}))

	form := url.Values{
		"cooked": {"true"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/hash/feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", "hash")
	rr := httptest.NewRecorder()

	s.handleFeedback(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d", http.StatusUnauthorized, rr.Code)
	}
	if got, want := rr.Header().Get("HX-Redirect"), signInPath("/recipe/hash/feedback"); got != want {
		t.Fatalf("expected HX-Redirect %q, got %q", want, got)
	}
}

func TestHandleFeedback_InvalidStarsRejected(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	form := url.Values{
		"cooked": {"true"},
		"stars":  {"7"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/hash/feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("hash", "hash")
	rr := httptest.NewRecorder()

	s.handleFeedback(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected status %d, got %d", http.StatusBadRequest, rr.Code)
	}
}

func TestHandleFeedback_RejectsNonHTMXRequest(t *testing.T) {
	t.Parallel()
	cacheStore := cache.NewFileCache(filepath.Join(t.TempDir(), "cache"))
	s := newTestServer(t, withTestCache(cacheStore))

	form := url.Values{
		"cooked": {"true"},
	}
	req := httptest.NewRequest(http.MethodPost, "/recipe/hash/feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("hash", "hash")
	rr := httptest.NewRecorder()

	s.handleFeedback(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected status %d, got %d", http.StatusBadRequest, rr.Code)
	}
}

type failingImageExistsStore struct {
	ImageStore
}

func (failingImageExistsStore) Exists(context.Context, string) (bool, error) {
	return false, errors.New("image cache unavailable")
}

func TestHandleRecipeImagePanel(t *testing.T) {
	for _, state := range []string{"pending", "ready", "error"} {
		t.Run(state, func(t *testing.T) {
			s := newTestServer(t, withTestCache(cache.NewFileCache(t.TempDir())))
			if state == "ready" {
				require.NoError(t, s.images.Save(t.Context(), "recipe-hash", &ai.GeneratedImage{Body: bytes.NewReader(mockRecipeImage)}))
			}
			if state == "error" {
				s.images = failingImageExistsStore{ImageStore: s.images}
			}
			req := httptest.NewRequest(http.MethodGet, "/recipe/recipe-hash/image-panel?view=shopping", nil)
			req.SetPathValue("hash", "recipe-hash")
			rr := httptest.NewRecorder()
			s.handleRecipeImagePanel(rr, req)
			require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
			if state == "error" {
				require.Equal(t, http.StatusInternalServerError, rr.Code)
				require.NotContains(t, rr.Body.String(), "recipe-image-panel")
				return
			}
			if state == "pending" {
				require.Equal(t, http.StatusNoContent, rr.Code)
				require.Empty(t, rr.Body.String())
				return
			}
			require.Equal(t, http.StatusOK, rr.Code)
			body := rr.Body.String()
			require.Contains(t, body, `src="/recipe/recipe-hash/image"`)
			require.NotContains(t, body, "hx-")
			require.NotContains(t, body, "<form")
			require.NotContains(t, body, "<details")
		})
	}
}

func TestHandleRecipeImagePanelStopsPollingWhenImageArrives(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, withTestCache(cache.NewFileCache(t.TempDir())))
	path := "/recipe/recipe-hash/image-panel?view=shopping"
	poll := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetPathValue("hash", "recipe-hash")
		rr := httptest.NewRecorder()
		s.handleRecipeImagePanel(rr, req)
		return rr
	}
	pending := poll()
	require.Equal(t, http.StatusNoContent, pending.Code)
	require.Empty(t, pending.Body.String())
	require.NoError(t, s.images.Save(t.Context(), "recipe-hash", &ai.GeneratedImage{Body: bytes.NewReader(mockRecipeImage)}))
	ready := poll()
	require.Equal(t, http.StatusOK, ready.Code)
	require.Contains(t, ready.Body.String(), `src="/recipe/recipe-hash/image"`)
	require.NotContains(t, ready.Body.String(), "hx-trigger")
	require.NotContains(t, ready.Body.String(), "hx-get")
}

type blockingRecipeImageGenerator struct {
	ImageGen
	started chan struct{}
	release chan struct{}
}

func (g blockingRecipeImageGenerator) GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error) {
	close(g.started)
	select {
	case <-g.release:
		return &ai.GeneratedImage{Body: strings.NewReader("generated-image")}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestRecipeImagesGenerateInBackground(t *testing.T) {
	recipe := ai.Recipe{Title: "Unsaved suggestion"}
	ig := blockingRecipeImageGenerator{started: make(chan struct{}), release: make(chan struct{})}
	s := newTestServer(t,
		withImageGenerator(ig),
	)
	jobs := PostRecipeJobs{NewRecipeImageGenerator(s.images, ig)}.Background()
	defer func() {
		close(ig.release)
		jobs.Wait()
		body, err := s.images.FromCache(t.Context(), recipe.ComputeHash())
		require.NoError(t, err)
		defer func() { require.NoError(t, body.Close()) }()
		data, err := io.ReadAll(body)
		require.NoError(t, err)
		assert.Equal(t, "generated-image", string(data))
	}()
	require.NoError(t, jobs.RecipeReady(t.Context(), recipe, "70100023", time.Time{}))
	select {
	case <-ig.started:
	case <-time.After(5 * time.Second):
		t.Fatal("image generation did not start for the unsaved recipe")
	}
	exists, err := s.images.Exists(t.Context(), recipe.ComputeHash())
	require.NoError(t, err)
	require.False(t, exists)
}

type shoppingRaceGenerator struct {
	*captureKickgenerationGenerator
	generate func(context.Context, *generatorParams) (*ai.ShoppingList, error)
}

func (f shoppingRaceGenerator) GenerateRecipes(ctx context.Context, p *generatorParams) (*ai.ShoppingList, error) {
	return f.generate(ctx, p)
}

func TestInteractiveRequestRacesBackgroundGeneration(t *testing.T) {
	for _, first := range []string{"interactive", "background", "before confirmation"} {
		t.Run(first, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			location := &locations.Location{ID: "70000123", Name: "Store", ZipCode: "94105"}
			s := newTestServer(t, withTestLocationServer(staticLocationLookup{location: location}), withTestGenerator(shoppingRaceGenerator{&captureKickgenerationGenerator{}, func(ctx context.Context, p *generatorParams) (*ai.ShoppingList, error) {
				close(started)
				<-release
				return &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Interactive dinner"}}}, nil
			}}))
			t.Cleanup(func() { unblock(); s.wg.Wait() })
			p := DefaultParams(location, time.Date(2026, 7, 29, 9, 0, 0, 0, time.UTC))
			// This is the only shared state left by an unfinished campaign/mail job.
			require.NoError(t, s.SaveParams(t.Context(), p))
			req := httptest.NewRequest(http.MethodGet, "/recipes?h="+p.Hash(), nil)
			rr := httptest.NewRecorder()
			s.handleRecipes(rr, req)
			require.Equal(t, http.StatusOK, rr.Code)
			assert.Contains(t, rr.Body.String(), "Try again, chef")
			assert.Contains(t, rr.Body.String(), `action="/recipes/`+p.Hash()+`/retry"`)
			select {
			case <-started:
				t.Fatal("GET must not start generation")
			default:
			}
			background := &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Background dinner"}}}
			if first == "before confirmation" {
				require.NoError(t, s.SaveShoppingList(t.Context(), background, p.Hash()))
			}
			confirm := func() *httptest.ResponseRecorder {
				post := httptest.NewRequest(http.MethodPost, "/recipes/"+p.Hash()+"/retry", nil)
				post.SetPathValue("hash", p.Hash())
				response := httptest.NewRecorder()
				s.handleRetryGeneration(response, post)
				return response
			}
			response := confirm()
			require.Equal(t, http.StatusSeeOther, response.Code)
			redirect, err := url.Parse(response.Header().Get("Location"))
			require.NoError(t, err)
			assert.Equal(t, p.Hash(), redirect.Query().Get(queryArgHash))
			if first == "before confirmation" {
				_, err := s.generationStatuses.Load(t.Context(), p.Hash())
				require.ErrorIs(t, err, cache.ErrNotFound, "a ready result must not start interactive generation")
				select {
				case <-started:
					t.Fatal("POST must reuse a background result that is already ready")
				default:
				}
				return
			}
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("confirmed POST did not start interactive generation")
			}
			// Another viewer shares the active interactive attempt.
			second := httptest.NewRecorder()
			s.handleRecipes(second, req)
			require.Equal(t, http.StatusOK, second.Code)
			want := "Interactive dinner"
			if first == "background" {
				require.NoError(t, s.SaveShoppingList(t.Context(), background, p.Hash()))
				want = "Background dinner"
			}
			unblock()
			s.wg.Wait()
			if first == "interactive" {
				require.ErrorIs(t, s.SaveShoppingList(t.Context(), background, p.Hash()), cache.ErrAlreadyExists)
			}
			saved, err := s.FromCache(t.Context(), p.Hash())
			require.NoError(t, err)
			assert.Equal(t, want, saved.Recipes[0].Title)
			progress, err := s.generationStatuses.Load(t.Context(), p.Hash())
			require.NoError(t, err)
			assert.Empty(t, progress.Failed, "losing the publication race is not a generation failure")
			page := httptest.NewRecorder()
			s.handleRecipes(page, req)
			require.Equal(t, http.StatusOK, page.Code)
			assert.Contains(t, page.Body.String(), want)
		})
	}
}

func TestSingleRecipeRegenerationMissingParamsFailsBeforeAI(t *testing.T) {
	generator := &captureQuestionGenerator{}
	s := newTestServer(t, withTestGenerator(generator))
	recipe := ai.Recipe{Title: "Dinner", OriginHash: "missing-origin"}
	jobID := status.ID(recipe.ComputeHash(), "previous")
	require.NoError(t, s.generationStatuses.Start(t.Context(), jobID, ""))
	s.kickSingleRecipeRegeneration(t.Context(), jobID, &utypes.User{ID: "user"}, recipe, []string{"make it vegetarian"}, ai.ResponseRef{ID: "previous"})
	s.Wait()
	progress, err := s.generationStatuses.Load(t.Context(), jobID)
	require.NoError(t, err)
	assert.Contains(t, progress.Failed, "load regeneration parameters")
	assert.Zero(t, generator.regenerateCalls)
}
