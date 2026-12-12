package lfm

import (
	"context"
	"testing"
	"time"

	"careme/internal/ingredients/cachekey"
	"careme/internal/locations/geo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNearbyKnownMarkets(t *testing.T) {
	locations := NewLocationBackend()
	for _, tc := range []struct {
		point geo.Coordinate
		ids   []string
	}{
		{geo.Coordinate{Lat: 47.690, Lon: -122.323}, []string{"localfoodmarektplace_localyokels", "lfm_farmstandlocalfoods"}},
		{geo.Coordinate{Lat: 36.220, Lon: -81.689}, []string{"lfm_highcountryfoodhub"}},
		{geo.Coordinate{Lat: 30.471, Lon: -84.355}, []string{"lfm_redhills"}},
		{geo.Coordinate{Lat: 41.85, Lon: -76.67}, []string{"lfm_deliveredfresh"}},
		{geo.Coordinate{Lat: 38.87, Lon: -76.99}, []string{"lfm_dreamingoutloudwholesale"}},
		{geo.Coordinate{Lat: 36.17, Lon: -80.36}, []string{"lfm_fairsharefarm"}},
		{geo.Coordinate{Lat: 44.10, Lon: -77.16}, []string{"lfm_fiddleheadfarm"}},
		{geo.Coordinate{Lat: 44.93, Lon: -72.21}, []string{"lfm_greenmountainfarmdirect"}},
		{geo.Coordinate{Lat: 40.25, Lon: -74.57}, []string{"lfm_harvestdrop"}},
		{geo.Coordinate{Lat: 36.02, Lon: -84.23}, []string{"lfm_markettogo"}},
		{geo.Coordinate{Lat: 40.64, Lon: -96.74}, []string{"lfm_robinettefarms"}},
		{geo.Coordinate{Lat: 35.19, Lon: -114.06}, []string{"lfm_rosebird"}},
		{geo.Coordinate{Lat: 21.09, Lon: -157.01}, []string{"lfm_sustainablemolokai"}},
		{geo.Coordinate{Lat: 45.09, Lon: -64.36}, []string{"lfm_wfm2go"}},
		{geo.Coordinate{Lat: 45.76, Lon: -108.57}, []string{"lfm_yellowstonevalleyfoodhub"}},
		{geo.Coordinate{Lat: 40.713, Lon: -74.006}, nil},
	} {
		found, err := locations.GetLocationsByCoordinates(t.Context(), tc.point)
		require.NoError(t, err)
		var ids []string
		for _, row := range found {
			ids = append(ids, row.ID)
			detail, err := locations.GetLocationByID(t.Context(), row.ID)
			require.NoError(t, err)
			assert.Equal(t, row, *detail)
			assert.NotEmpty(t, row.Address)
			assert.True(t, locations.IsID(row.ID))
			assert.Equal(t, row.ID != "lfm_farmstandlocalfoods", locations.HasInventory(row.ID))
		}
		assert.Equal(t, tc.ids, ids)
	}
	unknown, err := locations.GetLocationByID(t.Context(), "lfm_unknown")
	require.Error(t, err)
	assert.Nil(t, unknown)
	_, err = locations.GetLocationsByCoordinates(t.Context(), geo.Coordinate{})
	require.Error(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = locations.GetLocationsByCoordinates(ctx, geo.Coordinate{Lat: 47.690, Lon: -122.323})
	require.ErrorIs(t, err, context.Canceled)
}

func TestLocalYokelsRetainsDailyHash(t *testing.T) {
	const id = "localfoodmarektplace_localyokels"
	date := time.Date(2026, time.December, 10, 9, 0, 0, 0, time.UTC)
	p := NewIdentityProvider()
	want := cachekey.NewHash(id, date, "https://localyokels.localfoodmarketplace.com/all-products/v3").Sum(nil)
	assert.Equal(t, want, p.HashForStore(id, date.Add(time.Hour)).Sum(nil))
	assert.NotEqual(t, want, p.HashForStore(id, date.Add(-time.Minute)).Sum(nil))
	assert.NotEqual(t, want, p.HashForStore("lfm_redhills", date).Sum(nil))
}
