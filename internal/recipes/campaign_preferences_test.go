package recipes

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/campaigns/dinner"
	"careme/internal/locations"
	utypes "careme/internal/users/types"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCampaignSnapshotSurvivesNewChefNotes(t *testing.T) {
	req := httptest.NewRequest("POST", "/recipes", strings.NewReader("location=70004001&campaign=budget&instructions=quick"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	p, err := parseGenerationForm(t.Context(), req, staticLocationLookup{location: &locations.Location{ID: "70004001"}})
	require.NoError(t, err)
	p.Directive = "No peanuts."
	require.NotNil(t, p.Campaign)
	require.Equal(t, "budget", p.Campaign.Name)
	assert.Equal(t, "quick", p.Instructions)
	assert.Contains(t, p.Campaign.Instructions, "grocery bill")
	noCampaign := *p
	noCampaign.Campaign = nil
	assert.NotEqual(t, noCampaign.Hash(), p.Hash())
	s := newTestServer(t)
	require.NoError(t, s.SaveParams(t.Context(), p))
	current := &ai.ShoppingList{Plan: &ai.MenuPlan{ResponseID: "resp-first"}}
	replacement, err := s.paramsForAction(t.Context(), p.Hash(), "cook", "Use my kale", current, nil)
	require.NoError(t, err)
	assert.Equal(t, p.Campaign, replacement.Campaign)
	assert.Equal(t, "No peanuts.", replacement.Directive)
	assert.Equal(t, "Use my kale", replacement.Instructions)
	stub := &captureRegenerateAIClient{
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{{AnchorIngredient: "Beans", Category: ai.MealCategoryLocal}}},
		recipe:   &ai.Recipe{Title: "Beans"},
	}
	g := newTestGenerator(t, stub, nil, seededStaples(t, replacement), noopstatuswriter{}, nil)
	_, err = g.GenerateRecipes(t.Context(), replacement)
	require.NoError(t, err)
	assert.Contains(t, stub.menuPlanInstructions, p.Campaign.Instructions)
	assert.Contains(t, stub.menuPlanInstructions, "Use my kale")
	assert.NotContains(t, stub.menuPlanInstructions, "quick")
}

func TestCampaignOfferRequiresMatchingBrowserAndNewPreferences(t *testing.T) {
	p := &GeneratorParams{Campaign: &dinner.Plan{SuggestedDirective: "I prefer vegetables.\nAim for about 550 calories per serving."}}
	user := &utypes.User{ID: "cook", Directive: "No peanuts.\r\nI prefer vegetables.\r\nNo cilantro."}
	input := shoppingListViewInput{params: p, currentUser: user, hash: "menu"}
	r := httptest.NewRequest("GET", "/recipes?h=menu", nil)
	require.Nil(t, campaignOffer(r, input))
	w := httptest.NewRecorder()
	setPreferenceCookie(w, r, p.Campaign.SuggestedDirective)
	cookie := w.Result().Cookies()[0]
	assert.True(t, cookie.HttpOnly)
	assert.NotContains(t, cookie.Value, "vegetables")
	r.AddCookie(cookie)
	input.progress.Generating = true
	assert.Nil(t, campaignOffer(r, input))
	input.progress.Generating = false
	offer := campaignOffer(r, input)
	require.NotNil(t, offer)
	assert.Equal(t, "No peanuts.\nI prefer vegetables.\nNo cilantro.\nAim for about 550 calories per serving.", offer.Directive)
	user.Directive = offer.Directive
	assert.Nil(t, campaignOffer(r, input))
	p.Campaign.SuggestedDirective = "Different campaign"
	assert.Nil(t, campaignOffer(r, input))
}

func TestCampaignSaveRejected(t *testing.T) {
	s := newTestServer(t)
	user := &utypes.User{ID: "mock-clerk-user-id", Email: []string{"cook@example.org"}, ShoppingDay: "Monday", Directive: "Keep this.", MailOptIn: true}
	require.NoError(t, s.storage.Update(user))
	p := DefaultParams(&locations.Location{ID: "70004001"}, time.Now())
	p.Campaign = &dinner.Plan{Name: "budget", SuggestedDirective: "Keep groceries affordable."}
	require.NoError(t, s.SaveParams(t.Context(), p))
	for _, tt := range []struct {
		name                 string
		guest, missingCookie bool
		revision, text       string
		status               int
	}{
		{"guest", true, false, "", "Save me", http.StatusUnauthorized},
		{"expired preview", false, true, preferenceRevision(user), "Save me", http.StatusConflict},
		{"stale editor", false, false, "old revision", "Save me", http.StatusConflict},
		{"empty", false, false, preferenceRevision(user), "   ", http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			form := url.Values{"action": {"save"}, "directive": {tt.text}, "revision": {tt.revision}}
			req := httptest.NewRequest("POST", "/recipes/"+p.Hash()+"/preferences", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("HX-Request", "true")
			req.SetPathValue("hash", p.Hash())
			if tt.guest {
				req.Header.Set("X-Mock-Guest", "1")
			}
			if !tt.missingCookie {
				req.AddCookie(&http.Cookie{Name: preferenceCookie, Value: fingerprint(p.Campaign.SuggestedDirective)})
			}
			rr := httptest.NewRecorder()
			s.handleCampaignPreferences(rr, req)
			assert.Equal(t, tt.status, rr.Code)
			if tt.guest {
				assert.Equal(t, signInPath(reviewURL(p.Hash())), rr.Header().Get("HX-Redirect"))
			}
			saved, err := s.storage.GetByID(user.ID)
			require.NoError(t, err)
			assert.Equal(t, user.Directive, saved.Directive)
			assert.True(t, saved.MailOptIn)
		})
	}
}
