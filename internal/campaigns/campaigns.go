package campaigns

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/httpx"
	"careme/internal/recipes"
	"careme/internal/routing"
)

// Register adds campaign landing pages and store redirect routes to mux.
func Register(mux routing.Registrar, users landingUserLookup, authClient auth.AuthClient, stores advertisedLocationStore, lists shoppingListReader) {
	for name, campaign := range dinnerCampaigns {
		mux.Handle("GET /c/"+name+"/plan", planHandler{campaign: campaign})
		mux.Handle("GET /c/"+name, landingHandler{
			campaign:   campaign,
			name:       name,
			users:      users,
			authClient: authClient,
		})
	}
	for name, campaign := range AdvertisedRecipeLocations() {
		mux.Handle("GET /c/"+name, storeCampaignHandler{campaign, stores, lists})
	}
}

func SitemapUrls(_ context.Context) []string {
	var urls []string
	for key := range dinnerCampaigns {
		urls = append(urls, "/c/"+key)
	}
	return urls
}

type shoppingListReader interface {
	FromCache(context.Context, string) (*ai.ShoppingList, error)
}

type storeCampaignHandler struct {
	campaign campaign
	stores   advertisedLocationStore
	lists    shoppingListReader
}

func (h storeCampaignHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, err := campaignParams(ctx, h.stores, h.campaign.Location.ID, time.Now())
	if err != nil {
		httpx.InternalError(ctx, w, err, "unable to look up campaign store")
		return
	}
	query := r.URL.Query()
	for _, key := range []string{"h", "location", "date", "instructions", "chef_notes", "zip", "lat", "lon"} {
		query.Del(key)
	}
	if h.campaign.HelpMessage != "" {
		query.Set(recipes.QueryArgHelp, h.campaign.HelpMessage)
	}

	// The campaign job writes params before generation finishes. Check the
	// shopping list itself so visitors only see a ready menu.
	hash := p.Hash()
	target := url.URL{Path: "/recipes"}
	_, err = h.lists.FromCache(ctx, hash)
	switch {
	case err == nil:
		query.Set("h", hash)
	case errors.Is(err, cache.ErrNotFound):
		target.Path = "/locations"
		coord := p.Location.Coordinate()
		query.Set("lat", strconv.FormatFloat(coord.Lat, 'f', -1, 64))
		query.Set("lon", strconv.FormatFloat(coord.Lon, 'f', -1, 64))
		query.Set("location", p.Location.ID)
	default:
		httpx.InternalError(ctx, w, err, "unable to read campaign shopping list", "hash", hash)
		return
	}
	target.RawQuery = query.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}
