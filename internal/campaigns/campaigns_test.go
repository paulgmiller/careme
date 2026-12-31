package campaigns

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/locations"
	"careme/internal/providers/smithbrothersfarms"
	"careme/internal/recipes"

	"github.com/stretchr/testify/require"
)

type campaignLocationLookup struct{ advertisedLocationStoreStub }

func (s campaignLocationLookup) GetLocationByID(ctx context.Context, id string) (*locations.Location, error) {
	if smithbrothersfarms.NewIdentityProvider().IsID(id) {
		return smithbrothersfarms.NewLocationBackend().GetLocationByID(ctx, id)
	}
	return s.advertisedLocationStoreStub.GetLocationByID(ctx, id)
}

func campaignTestMux(users landingUserStub, lists shoppingListReader) *http.ServeMux {
	mux := http.NewServeMux()
	Register(mux, users, auth.DefaultMock(), campaignLocationLookup{}, lists)
	return mux
}

func TestStoreCampaignRedirect(t *testing.T) {
	for _, tt := range []struct {
		slug, id string
		weeklyMN bool
	}{
		{"issaquah", "70100658", false},
		{"bellevue", "70100023", false},
		{"westlake_wf", "wholefoods_10216", false},
		{"smithbrothersfarms", "smithbrothersfarms_delivery", false},
		{"mnfoodclub", "mnfoodclub_delivery", true},
		{"tcfarm", "tcfarm_delivery", true},
		{"nelsongrassfarm", "nelsongrassfarm_delivery", true},
	} {
		t.Run(tt.slug, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Wednesday at 8 AM Pacific still uses Tuesday's list. Minnesota
				// storefronts can use their Monday list throughout the week.
				time.Sleep(time.Until(time.Date(2026, 10, 21, 15, 0, 0, 0, time.UTC)))
				loc, err := (campaignLocationLookup{}).GetLocationByID(t.Context(), tt.id)
				require.NoError(t, err)
				date, err := locations.StoreTime(t.Context(), time.Now(), loc)
				require.NoError(t, err)
				day := 20
				if tt.weeklyMN {
					day = 19
				}
				p := recipes.DefaultParams(loc, time.Date(2026, 10, day, 12, 0, 0, 0, date.Location()))
				c := cache.NewInMemoryCache()
				lists := recipes.IO(c)
				require.NoError(t, lists.SaveParams(t.Context(), p))
				list := &ai.ShoppingList{Recipes: []ai.Recipe{{Title: "Dinner"}}}
				older := recipes.DefaultParams(loc, p.Date.AddDate(0, 0, -7))
				require.NoError(t, lists.SaveShoppingList(t.Context(), list, older.Hash()))
				mux := campaignTestMux(landingUserStub{err: auth.ErrNoSession}, lists)
				get := func() *url.URL {
					t.Helper()
					rr := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodGet, "/c/"+tt.slug+"?date=2000-01-01&location=other&h=older&zip=00000&instructions=other&utm_source=facebook", nil)
					mux.ServeHTTP(rr, req)
					require.Equal(t, http.StatusFound, rr.Code)
					require.Empty(t, rr.Result().Cookies())
					dest, err := rr.Result().Location()
					require.NoError(t, err)
					return dest
				}

				// Incomplete params and a previous week's completed list are both misses.
				dest := get()
				require.Equal(t, "/locations", dest.Path)
				query := url.Values{"utm_source": {"facebook"}}
				if help := AdvertisedRecipeLocations()[tt.slug].HelpMessage; help != "" {
					query.Set(recipes.QueryArgHelp, help)
				}
				query.Set("location", tt.id)
				query.Set("lat", strconv.FormatFloat(*loc.Lat, 'f', -1, 64))
				query.Set("lon", strconv.FormatFloat(*loc.Lon, 'f', -1, 64))
				require.Equal(t, query, dest.Query())
				_, err = lists.FromCache(t.Context(), p.Hash())
				require.ErrorIs(t, err, cache.ErrNotFound)

				require.NoError(t, lists.SaveShoppingList(t.Context(), list, p.Hash()))
				dest = get()
				require.Equal(t, "/recipes", dest.Path)
				for _, key := range []string{"location", "lat", "lon"} {
					query.Del(key)
				}
				query.Set("h", p.Hash())
				require.Equal(t, query, dest.Query())
			})
		})
	}
}

func TestStoreCampaignCacheFailure(t *testing.T) {
	lists := failingCampaignStore{recipes.IO(cache.NewInMemoryCache())}
	mux := campaignTestMux(landingUserStub{err: auth.ErrNoSession}, lists)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/c/issaquah", nil))
	require.Equal(t, http.StatusInternalServerError, rr.Code)
	require.Empty(t, rr.Header().Get("Location"))
}

func TestCampaignRoutesOnlyAcceptGET(t *testing.T) {
	mux := campaignTestMux(landingUserStub{err: auth.ErrNoSession}, recipes.IO(cache.NewInMemoryCache()))
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/c/issaquah", nil))
	require.Equal(t, http.StatusMethodNotAllowed, rr.Code)
}

func TestRedmondWholeFoodsCampaignRemoved(t *testing.T) {
	require.NotContains(t, AdvertisedRecipeLocations(), "redmond_wf")
	mux := campaignTestMux(landingUserStub{err: auth.ErrNoSession}, recipes.IO(cache.NewInMemoryCache()))
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/c/redmond_wf", nil))
	require.Equal(t, http.StatusNotFound, rr.Code)
}
