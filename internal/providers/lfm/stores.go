// Package lfm provides locations and catalogs for known Local Food Marketplace storefronts.
package lfm

import (
	"context"
	"fmt"
	"hash"
	"time"

	"careme/internal/ingredients/cachekey"
	"careme/internal/localfoodmarketplace"
	"careme/internal/locations/geo"
	"careme/internal/locations/nearby"
	locationtypes "careme/internal/locations/types"
)

// Each record represents a storefront at its primary physical location.
// Satellite pickups and delivery coverage need separate fulfillment data.
type store struct {
	id, name, chain, baseURL string
	address, state, zip      string
	lat, lon                 float64
	publicInventory          bool
	drinks                   localfoodmarketplace.Selection
}

var knownStores = []store{
	{
		// Keep the original spelling used by saved recipes and catalog snapshots.
		id: "localfoodmarektplace_localyokels", name: "Local Yokels Market", chain: "Local Yokels",
		baseURL: "https://localyokels.localfoodmarketplace.com",
		address: "8416 5th Ave NE, Seattle, WA 98115", state: "WA", zip: "98115",
		lat: 47.6900, lon: -122.3227, publicInventory: true,
		drinks: localfoodmarketplace.Selection{CategoryIDs: []int{1220}}, // Beer, Wine, and Cider
	},
	{
		id: "lfm_highcountryfoodhub", name: "High Country Food Hub", chain: "High Country Food Hub",
		baseURL: "https://highcountryfoodhub.localfoodmarketplace.com",
		address: "252 Poplar Grove Rd, Boone, NC 28607", state: "NC", zip: "28607",
		lat: 36.22059, lon: -81.68925, publicInventory: true,
	},
	{
		id: "lfm_redhills", name: "Red Hills Online Farmers Market", chain: "Red Hills Online Farmers Market",
		baseURL: "https://www.rhomarket.com",
		address: "1531 Commonwealth Business Dr, Suite 202, Tallahassee, FL 32303", state: "FL", zip: "32303",
		lat: 30.47096, lon: -84.35462, publicInventory: true,
	},
	{
		id: "lfm_farmstandlocalfoods", name: "Farmstand Local Foods", chain: "Farmstand Local Foods",
		baseURL: "https://shop.farmstandlocalfoods.com",
		address: "676 S Orcas St, Seattle, WA 98108", state: "WA", zip: "98108",
		lat: 47.55148, lon: -122.32501,
	},
}

func lookupStore(id string) (store, bool) {
	for _, s := range knownStores {
		if s.id == id {
			return s, true
		}
	}
	return store{}, false
}

type identityProvider struct{}

func NewIdentityProvider() identityProvider { return identityProvider{} }

func (identityProvider) IsID(id string) bool {
	s, found := lookupStore(id)
	return found && s.publicInventory
}

func (identityProvider) HashForStore(id string, date time.Time) hash.Hash {
	s, found := lookupStore(id)
	if !found || !s.publicInventory {
		panic("unknown LFM inventory location " + id)
	}
	return cachekey.NewHash(id, cachekey.StoreDay(date), s.baseURL+"/all-products/v3")
}

type locationBackend struct{}

func NewLocationBackend() locationBackend { return locationBackend{} }

func (locationBackend) IsID(id string) bool {
	_, found := lookupStore(id)
	return found
}

func (locationBackend) HasInventory(id string) bool { return NewIdentityProvider().IsID(id) }

func (s store) location() locationtypes.Location {
	return locationtypes.Location{
		ID: s.id, Name: s.name, Chain: s.chain, Address: s.address, URL: s.baseURL + "/Products",
		State: s.state, ZipCode: s.zip, Lat: &s.lat, Lon: &s.lon,
	}
}

func (locationBackend) GetLocationByID(ctx context.Context, id string) (*locationtypes.Location, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s, ok := lookupStore(id)
	if !ok {
		return nil, fmt.Errorf("unknown LFM location %q", id)
	}
	loc := s.location()
	return &loc, nil
}

func (locationBackend) GetLocationsByCoordinates(ctx context.Context, coordinates geo.Coordinate) ([]locationtypes.Location, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := coordinates.Valid(); err != nil {
		return nil, err
	}
	stores := make([]locationtypes.Location, 0, len(knownStores))
	for _, s := range knownStores {
		stores = append(stores, s.location())
	}
	return nearby.FilterAndSortByCoordinates(coordinates, stores, nearby.MaxLocationDistanceMiles), nil
}
