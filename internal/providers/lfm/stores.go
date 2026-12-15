// Package lfm provides locations and catalogs for known Local Food Marketplace storefronts.
package lfm

import (
	"context"
	"fmt"
	"hash"
	"time"

	"careme/internal/ingredients/cachekey"
	"careme/internal/locations/geo"
	"careme/internal/locations/nearby"
	locationtypes "careme/internal/locations/types"
	"careme/internal/providers/localfoodmarketplace"
)

// Each record represents a storefront at a known market, distribution hub, or pickup site.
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
	{
		id: "lfm_deliveredfresh", name: "Delivered Fresh", chain: "Delivered Fresh",
		baseURL: "https://deliveredfresh.localfoodmarketplace.com",
		address: "231 Windstone Ln, Columbia Cross Roads, PA 16914", state: "PA", zip: "16914",
		lat: 41.84778, lon: -76.67148, publicInventory: true,
	},
	{
		id: "lfm_dreamingoutloudwholesale", name: "Dreaming Out Loud Wholesale", chain: "Dreaming Out Loud",
		baseURL: "https://dolwholesale.localfoodmarketplace.com",
		address: "1303 Marion Barry Ave SE, Washington, DC 20020", state: "DC", zip: "20020",
		lat: 38.86683, lon: -76.98685, publicInventory: true,
	},
	{
		id: "lfm_fairsharefarm", name: "Fair Share Farm", chain: "Fair Share Farm",
		baseURL: "https://fairsharefarm.localfoodmarketplace.com",
		address: "3868 Transou Rd, Pfafftown, NC 27040", state: "NC", zip: "27040",
		lat: 36.16934, lon: -80.36161, publicInventory: true,
	},
	{
		id: "lfm_fiddleheadfarm", name: "Fiddlehead Farm", chain: "Fiddlehead Farm",
		baseURL: "https://shop.fiddlehead-farm.ca",
		address: "978 Fish Lake Rd, Demorestville, ON K0K 1W0, Canada", state: "ON", zip: "K0K 1W0",
		lat: 44.10319, lon: -77.16206, publicInventory: true,
	},
	{
		id: "lfm_greenmountainfarmdirect", name: "Green Mountain Farm Direct", chain: "Green Mountain Farm Direct",
		baseURL: "https://shop.greenmountainfarmdirect.org",
		address: "115 2nd St, Newport, VT 05855", state: "VT", zip: "05855",
		lat: 44.93399, lon: -72.20888, publicInventory: true,
	},
	{
		id: "lfm_harvestdrop", name: "Harvest Drop", chain: "Harvest Drop",
		baseURL: "https://shop.harvestdrop.com",
		address: "92 N Main St, Building 3, Windsor, NJ 08561", state: "NJ", zip: "08561",
		lat: 40.24745, lon: -74.57412, publicInventory: true,
	},
	{
		id: "lfm_markettogo", name: "Market-to-Go at Grow Oak Ridge", chain: "Grow Oak Ridge",
		baseURL: "https://growoakridge.localfoodmarketplace.com",
		address: "701 Briarcliff Ave, Oak Ridge, TN 37830", state: "TN", zip: "37830",
		lat: 36.02270, lon: -84.23167, publicInventory: true,
	},
	{
		id: "lfm_robinettefarms", name: "Robinette Farms", chain: "Robinette Farms",
		baseURL: "https://robinettefarms.localfoodmarketplace.com",
		address: "17705 SW 14th St, Martell, NE 68404", state: "NE", zip: "68404",
		lat: 40.63658, lon: -96.74336, publicInventory: true,
	},
	{
		id: "lfm_rosebird", name: "Rosebird Farms Marketplace", chain: "Rosebird Farms",
		baseURL: "https://rosebird.localfoodmarketplace.com",
		address: "224 E Beale St, Kingman, AZ 86401", state: "AZ", zip: "86401",
		lat: 35.18980, lon: -114.05568, publicInventory: true,
	},
	{
		id: "lfm_sustainablemolokai", name: "Sustʻāinable Molokai Mobile Market", chain: "Sustʻāinable Molokai",
		baseURL: "https://molokaimobilemarket.com",
		address: "Molokai Education Center, 375 Kamehameha V Hwy, Kaunakakai, HI 96748", state: "HI", zip: "96748",
		lat: 21.08572, lon: -157.01358, publicInventory: true,
	},
	{
		id: "lfm_wfm2go", name: "WFM2Go", chain: "Wolfville Farmers' Market",
		baseURL: "https://wfm2go.localfoodmarketplace.com",
		address: "24 Elm Ave, Wolfville, NS B4P 1Z9, Canada", state: "NS", zip: "B4P 1Z9",
		lat: 45.09288, lon: -64.36517, publicInventory: true,
		drinks: localfoodmarketplace.Selection{SubcategoryIDs: []int{275}}, // Wine
	},
	{
		id: "lfm_yellowstonevalleyfoodhub", name: "Yellowstone Valley Food Hub", chain: "Yellowstone Valley Food Hub",
		baseURL: "https://yvfoodhub.localfoodmarketplace.com",
		address: "2115 Lampman Dr, Ste A, Billings, MT 59102", state: "MT", zip: "59102",
		lat: 45.75982, lon: -108.56863, publicInventory: true,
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
