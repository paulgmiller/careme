package main

import (
	"html"
	"net/http"
	"net/url"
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
		{"budget", "Good dinners. Smaller grocery bills."},
		{"vegetarian", "Vegetarian dinners worth gathering for."},
		{"mediterranean", "Bring Mediterranean flavor to your weeknight."},
		{"low-carb", "Less starch. Plenty to love at dinner."},
	} {
		t.Run(campaign.slug, func(t *testing.T) {
			body := mustGetBody(t, client, srv.URL+"/c/"+campaign.slug)
			assert.Contains(t, body, campaign.title)
			assert.NotContains(t, body, "Your kitchen")
			assert.NotContains(t, body, "Careme will:")
			for _, query := range []string{"zip=90005", "lat=34.05&lon=-118.3"} {
				t.Run(query, func(t *testing.T) {
					assert.Contains(t, body, `action="/c/`+campaign.slug+`/plan"`)
					planURL := srv.URL + "/c/" + campaign.slug + "/plan?" + query
					if campaign.slug == "fancy" || campaign.slug == "thanksgiving" {
						planURL += "&guests=12"
					}
					locationsBody := mustGetBody(t, client, planURL)
					instructions := extractHiddenValue(t, locationsBody, "instructions")
					if campaign.slug == "fancy" || campaign.slug == "thanksgiving" {
						assert.Contains(t, body, `name="guests"`)
						assert.Contains(t, instructions, "Cook for 12 people.")
						if campaign.slug == "thanksgiving" {
							assert.Contains(t, instructions, "one cohesive Thanksgiving dinner")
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

func TestStoreCampaignHelpThroughGeneration(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()
	client := newTestClient(t)
	const advertisedStore = "70500010"
	const help = "Dinner at Big Willys? Pick recipes & save 10% + build your list."
	query := url.Values{"zip": {"90005"}, "location": {advertisedStore}, "help": {help}, "utm_source": {"email"}}
	body := mustGetBody(t, client, srv.URL+"/locations?"+query.Encode())

	forms := regexp.MustCompile(`(?s)<form method="POST" action="(/recipes[^"]*)"[^>]*>(.*?)</form>`).FindAllStringSubmatch(body, -1)
	var actions []string
	for _, form := range forms {
		action := html.UnescapeString(form[1])
		if extractLocationID(t, form[2]) == advertisedStore {
			dest, err := url.Parse(action)
			require.NoError(t, err)
			require.Equal(t, url.Values{"help": {help}}, dest.Query())
			actions = append(actions, action)
		} else {
			assert.Equal(t, "/recipes", action)
		}
	}
	require.Len(t, actions, 3, "the store name, Recipes button, and Chef notes all submit generation")

	list := mustStartRecipeGeneration(t, client, srv.URL+actions[0], url.Values{"location": {advertisedStore}})
	_, shoppingList := followUntilRecipes(t, client, list, true)
	assert.Contains(t, shoppingList, "Welcome to Careme")
	assert.Contains(t, html.UnescapeString(shoppingList), help)
}
