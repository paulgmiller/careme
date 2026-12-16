package main

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCampaignLandingAndInstructions(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()
	client := newTestClient(t)
	for _, campaign := range []struct{ slug, title string }{
		{"fancy", "Make dinner an occasion."},
		{"thanksgiving", "Bring everyone to the Thanksgiving table."},
		{"christmas", "Gather around the Christmas table."},
		{"budget", "Good dinners. Smaller grocery bills."},
		{"vegetarian", "Vegetarian dinners worth gathering for."},
		{"mediterranean", "Bring Mediterranean flavor to your weeknight."},
		{"low-carb", "Less starch. Plenty to love at dinner."},
	} {
		t.Run(campaign.slug, func(t *testing.T) {
			holiday := map[string]string{"thanksgiving": "Thanksgiving", "christmas": "Christmas"}[campaign.slug]
			asksGuests := campaign.slug == "fancy" || holiday != ""
			body := mustGetBody(t, client, srv.URL+"/c/"+campaign.slug)
			if campaign.slug == "christmas" {
				src := regexp.MustCompile(`src="(/static/[^"]+/christmas.webp)"`).FindStringSubmatch(body)
				require.Len(t, src, 2)
				resp := mustGet(t, client, srv.URL+src[1])
				defer func() { require.NoError(t, resp.Body.Close()) }()
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assert.Equal(t, "image/webp", resp.Header.Get("Content-Type"))
			}
			assert.Contains(t, body, campaign.title)
			assert.NotContains(t, body, "Your kitchen")
			assert.NotContains(t, body, "Careme will:")
			for _, query := range []string{"zip=90005", "lat=34.05&lon=-118.3"} {
				t.Run(query, func(t *testing.T) {
					assert.Contains(t, body, `action="/c/`+campaign.slug+`/plan"`)
					planURL := srv.URL + "/c/" + campaign.slug + "/plan?" + query
					if asksGuests {
						planURL += "&guests=12"
					}
					locationsBody := mustGetBody(t, client, planURL)
					instructions := extractHiddenValue(t, locationsBody, "instructions")
					if asksGuests {
						assert.Contains(t, body, `name="guests"`)
						assert.Contains(t, instructions, "Cook for 12 people.")
						if holiday != "" {
							assert.Contains(t, instructions, "one cohesive "+holiday+" dinner")
							assert.Contains(t, instructions, "Create 6 recipes")
							assert.Contains(t, instructions, "Size the menu as one shared meal")
							assert.Contains(t, instructions, "a concrete yield with portion sizes or total quantities")
							assert.NotContains(t, instructions, "Scale every dish for the full guest count")
							assert.NotContains(t, instructions, "Scale all recipes and ingredient quantities to serve this many guests")
						}
					}
					require.NotEmpty(t, instructions)
					forms := regexp.MustCompile(`(?s)<form[^>]*action="/recipes"[^>]*>(.*?)</form>`).FindAllStringSubmatch(locationsBody, -1)
					require.NotEmpty(t, forms)
					for _, form := range forms {
						assert.Equal(t, 1, strings.Count(form[1], `name="instructions"`))
						assert.Contains(t, form[1], instructions)
					}
				})
			}
		})
	}
	resp := mustGet(t, client, srv.URL+"/c/missing")
	defer func() { require.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}
