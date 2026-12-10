// Package boxofgood provides the preview Box of Good grocery catalog.
package boxofgood

import (
	"context"
	"fmt"
	"hash"
	"time"

	"careme/internal/ai"
	"careme/internal/ingredients/cachekey"
	"careme/internal/locations/geo"
	"careme/internal/locations/types"
)

const (
	locationID = "boxofgood_demo"
	baseURL    = "https://boxofgood.com"
)

type identity struct{}

func NewIdentityProvider() identity  { return identity{} }
func (identity) IsID(id string) bool { return id == locationID }
func (identity) HashForStore(id string, date time.Time) hash.Hash {
	return cachekey.NewHash(id, cachekey.StoreDay(date), "boxofgood-live-v1")
}

type locationBackend struct{ identity }

func NewLocationBackend() locationBackend             { return locationBackend{} }
func (b locationBackend) HasInventory(id string) bool { return b.IsID(id) }
func (b locationBackend) GetLocationByID(ctx context.Context, id string) (*types.Location, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !b.IsID(id) {
		return nil, fmt.Errorf("invalid Box of Good location %q", id)
	}
	// Reference point for the published Stanwood pickup ZIP.
	lat, lon := 48.22555, -122.30507
	return &types.Location{ID: id, Name: "Box of Good demo", Chain: "Box of Good", Address: "8504 Cedarhome Dr, Stanwood, WA 98292", State: "WA", ZipCode: "98292", URL: baseURL + "/delivery-area/", Lat: &lat, Lon: &lon}, nil
}

func (b locationBackend) GetLocationsByCoordinates(ctx context.Context, point geo.Coordinate) ([]types.Location, error) {
	if err := point.Valid(); err != nil {
		return nil, err
	}
	loc, err := b.GetLocationByID(ctx, locationID)
	if err != nil {
		return nil, err
	}
	return []types.Location{*loc}, nil // The shared distance filter limits discovery.
}

type staplesProvider struct {
	identity
	client *client
}

func NewStaplesProvider(c *client) staplesProvider { return staplesProvider{client: c} }
func (p staplesProvider) FetchStaples(ctx context.Context, id string) ([]ai.InputIngredient, error) {
	if !p.IsID(id) {
		return nil, fmt.Errorf("invalid Box of Good location %q", id)
	}
	return p.client.fetchStaples(ctx)
}

func (p staplesProvider) FetchWines(ctx context.Context, id string, _ []string) ([]ai.InputIngredient, error) {
	if !p.IsID(id) {
		return nil, fmt.Errorf("invalid Box of Good location %q", id)
	}
	return nil, ctx.Err()
}
