package main

import (
	"context"
	"errors"
	"html/template"
	"log/slog"
	"net/http"

	"careme/internal/auth"
	"careme/internal/httpx"
	"careme/internal/locations"
	"careme/internal/routing"
	"careme/internal/seasons"
	"careme/internal/templates"
	utypes "careme/internal/users/types"
)

type home struct {
	userStorage interface {
		FromRequest(ctx context.Context, r *http.Request, authClient auth.AuthClient) (*utypes.User, error)
	}
	locationStorage interface {
		GetLocationByID(ctx context.Context, locationID string) (*locations.Location, error)
	}
	authClient auth.AuthClient
}

func (h home) register(routes routing.Registrar) {
	routes.Handle("/{$}", h)
	routes.Handle("/index.html", h)
	routes.Handle("/index.htm", h)
}

func (h home) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	currentUser, err := h.userStorage.FromRequest(ctx, r, h.authClient)
	if err != nil {
		if !errors.Is(err, auth.ErrNoSession) {
			httpx.InternalError(ctx, w, err, "unable to load account", "step", "get user from request")
			return
		}
		// no user is fine we'll just pass nil currentUser to template
		// just have two different templates?
	}

	var favoriteStoreName string
	if currentUser != nil && currentUser.FavoriteStore != "" {
		loc, locErr := h.locationStorage.GetLocationByID(ctx, currentUser.FavoriteStore)
		if locErr != nil {
			slog.ErrorContext(ctx, "failed to get location name for favorite store", "location_id", currentUser.FavoriteStore, "error", locErr)
		} else {
			favoriteStoreName = loc.Name
		}
	}
	data := struct {
		ClarityScript     template.HTML
		GoogleTagScript   template.HTML
		User              *utypes.User
		FavoriteStoreName string
		ChefNotes         string
		BuildAction       string
		Style             seasons.Style
		ServerSignedIn    bool
	}{
		ClarityScript:     templates.ClarityScript(ctx),
		GoogleTagScript:   templates.GoogleTagScript(),
		User:              currentUser,
		FavoriteStoreName: favoriteStoreName,
		ChefNotes:         r.URL.Query().Get("chef_notes"),
		BuildAction:       templates.RecipeBuildAction(r.URL.Query()),
		Style:             seasons.GetCurrentStyle(),
		ServerSignedIn:    currentUser != nil,
	}
	if err := templates.Home.Execute(w, data); err != nil {
		httpx.InternalError(ctx, w, err, "template error", "step", "home template execute error")
	}
}
