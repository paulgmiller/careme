package locations

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"careme/internal/auth"
	"careme/internal/campaigns/dinner"
	"careme/internal/httpx"
	"careme/internal/locations/geo"
	"careme/internal/routing"
	"careme/internal/seasons"
	"careme/internal/templates"

	utypes "careme/internal/users/types"

	"github.com/samber/lo"
)

const ZipCodeCookieName = "careme_zip_code"

type userLookup interface {
	FromRequest(ctx context.Context, r *http.Request, authClient auth.AuthClient) (*utypes.User, error)
}

type locationServer struct {
	storage       locationStore
	zipCentroids  centroidByZip
	userStorage   userLookup
	produceScores produceScoreLookup
}

type produceScoreLookup interface {
	ProduceScore(context.Context, Location) *int
}

func NewServer(storage locationStore, zipCentroids centroidByZip, userStorage userLookup, produceScores produceScoreLookup) *locationServer {
	return &locationServer{
		storage:       storage,
		zipCentroids:  zipCentroids,
		userStorage:   userStorage,
		produceScores: produceScores,
	}
}

func (l *locationServer) Ready(ctx context.Context) error {
	coordinates, ok := l.zipCentroids.ZipCentroidByZIP("98005") // magic number is my zip code :)
	if !ok {
		return errors.New("readiness ZIP centroid not found")
	}
	_, err := l.storage.GetLocationsByCoordinates(ctx, coordinates)
	return err
}

func (l *locationServer) Register(mux routing.Registrar, authClient auth.AuthClient) {
	search := func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		currentUser, err := l.userStorage.FromRequest(ctx, r, authClient)
		if err != nil {
			if !errors.Is(err, auth.ErrNoSession) {
				httpx.InternalError(ctx, w, err, "unable to load account", "operation", "location search")
				return
			}
		}

		query := r.URL.Query()
		var selection *dinner.Selection
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "invalid campaign form", http.StatusBadRequest)
				return
			}
			query = r.PostForm
		}
		if r.Method == http.MethodPost || query.Has("campaign") {
			selection, err = dinner.Parse(query)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
		}
		coordinates, err := l.searchCoordinates(query)
		if err != nil {
			slog.InfoContext(ctx, "invalid location search", "error", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if zip := strings.TrimSpace(query.Get("zip")); zip != "" {
			http.SetCookie(w, &http.Cookie{
				Name:     ZipCodeCookieName,
				Value:    zip,
				Path:     "/",
				MaxAge:   int((90 * 24 * time.Hour).Seconds()),
				HttpOnly: true,
				Secure:   r.TLS != nil,
				SameSite: http.SameSiteLaxMode,
			})
		}
		var favoriteStore string
		if currentUser != nil {
			favoriteStore = currentUser.FavoriteStore
		}
		if err := l.renderLocationsPage(w, ctx, coordinates, favoriteStore, currentUser != nil, query, selection); err != nil {
			httpx.InternalError(ctx, w, err, "Failed to render locations page. ", "lat", coordinates.Lat, "lon", coordinates.Lon)
		}
	}
	mux.HandleFunc("GET /locations", search)
	mux.HandleFunc("POST /locations", search)

	mux.HandleFunc("POST /locations/request-store", func(w http.ResponseWriter, r *http.Request) {
		if !httpx.IsHTMX(r) {
			http.Error(w, "store requests must be made via HTMX", http.StatusBadRequest)
			return
		}

		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}

		storeID := r.FormValue("store_id")
		if storeID == "" {
			http.Error(w, "store_id is required", http.StatusBadRequest)
			return
		}

		ctx := r.Context()
		if _, err := l.storage.GetLocationByID(ctx, storeID); err != nil {
			http.Error(w, "invalid store_id", http.StatusBadRequest)
			return
		}
		if l.storage.HasInventory(storeID) {
			http.Error(w, "store already supported", http.StatusBadRequest)
			return
		}

		if err := l.storage.RequestStore(ctx, storeID); err != nil {
			httpx.InternalError(ctx, w, err, "failed to submit request")
			return
		}

		if err := templates.Location.ExecuteTemplate(w, "location_request_store_success", nil); err != nil {
			httpx.InternalError(ctx, w, err, "failed to submit request", "step", "render request-store success fragment", "store_id", storeID)
			return
		}
	})
}

// SetStoreCoordinates centers a new search on the store itself. A ZIP search
// uses the center of the ZIP, and some delivery stores have no ZIP at all.
func SetStoreCoordinates(query url.Values, store *Location) {
	coord := store.Coordinate()
	query.Del("zip")
	query.Set("lat", strconv.FormatFloat(coord.Lat, 'f', -1, 64))
	query.Set("lon", strconv.FormatFloat(coord.Lon, 'f', -1, 64))
}

func (l *locationServer) searchCoordinates(query url.Values) (geo.Coordinate, error) {
	zip := strings.TrimSpace(query.Get("zip"))
	lat := strings.TrimSpace(query.Get("lat"))
	lon := strings.TrimSpace(query.Get("lon"))

	if zip != "" {
		if lat != "" || lon != "" {
			return geo.Coordinate{}, errors.New("provide either a ZIP code or coordinates, not both")
		}
		coordinates, ok := l.zipCentroids.ZipCentroidByZIP(zip)
		if !ok {
			return geo.Coordinate{}, fmt.Errorf("coordinates not found for ZIP code %q", zip)
		}
		return coordinates, nil
	}

	if lat == "" || lon == "" {
		return geo.Coordinate{}, errors.New("provide a ZIP code or both latitude and longitude")
	}
	coordinates, err := geo.FromString(lat, lon)
	if err != nil {
		return geo.Coordinate{}, err
	}
	return coordinates, nil
}

func (l *locationServer) renderLocationsPage(w http.ResponseWriter, ctx context.Context, coordinates geo.Coordinate, favoriteStore string, serverSignedIn bool, query url.Values, selection *dinner.Selection) error {
	// zero locations is valid here.
	locs, err := l.storage.GetLocationsByCoordinates(ctx, coordinates)
	if err != nil {
		return fmt.Errorf("failed to get locations near %f,%f: %w", coordinates.Lat, coordinates.Lon, err)
	}

	type locationRow struct {
		Location
		SupportsStaples bool
		Instructions    string
		OpenChefNotes   bool
		ProduceScore    *int
	}

	sharedInstructions := query.Get("instructions")
	selectedStore := query.Get("location")
	draft := query.Get("chef_notes")

	var wg sync.WaitGroup
	rows := make([]*locationRow, 0, len(locs))
	scored := 0
	for _, loc := range locs {
		supportsStaples := l.storage.HasInventory(loc.ID)
		row := &locationRow{
			Location:        loc,
			SupportsStaples: supportsStaples,
			Instructions:    sharedInstructions,
		}
		if loc.ID == selectedStore && draft != "" {
			row.Instructions = draft
			row.OpenChefNotes = true
		}
		// only do the first 10 rest is a waste.
		if l.produceScores != nil && supportsStaples && scored < 10 {
			scored++
			wg.Go(func() {
				row.ProduceScore = l.produceScores.ProduceScore(ctx, loc)
			})
		}
		rows = append(rows, row)
	}

	wg.Wait()

	data := struct {
		Campaign        *dinner.Selection
		Locations       []locationRow
		FavoriteStore   string
		ClarityScript   template.HTML
		GoogleTagScript template.HTML
		Style           seasons.Style
		ServerSignedIn  bool
	}{
		Campaign:        selection,
		Locations:       lo.FromSlicePtr(rows),
		FavoriteStore:   favoriteStore,
		ClarityScript:   templates.ClarityScript(ctx),
		GoogleTagScript: templates.GoogleTagScript(),
		Style:           seasons.GetCurrentStyle(),
		ServerSignedIn:  serverSignedIn,
	}
	return templates.Location.Execute(w, data)
}
