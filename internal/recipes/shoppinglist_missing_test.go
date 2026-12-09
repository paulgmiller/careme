package recipes

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/guest"
	"careme/internal/locations"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"
)

func TestMissingCampaignShoppingListOffersGeneration(t *testing.T) {
	for _, location := range []locations.Location{
		{ID: "mnfoodclub_delivery", Name: "MN Food Club", ZipCode: "55401"},
		{ID: "smithbrothersfarms_delivery", Name: "Smith Brothers Farms", ZipCode: "98004"},
	} {
		t.Run(location.ID, func(t *testing.T) {
			t.Parallel()
			generator := &captureKickgenerationGenerator{called: make(chan struct{}, 1)}
			s := newTestServer(t, withTestClerk(noSessionAuth{}), withTestGenerator(generator),
				withTestLocationServer(staticLocationLookup{location: &location}))
			// The generator's called signal precedes the handler's cache writes.
			t.Cleanup(s.Wait)
			query := url.Values{"location": {location.ID}, "date": {"2026-07-29"}, "instructions": {"make it vegetarian"}, "help": {"Pick dinner & enjoy"}}
			rr := httptest.NewRecorder()
			s.handleRecipes(rr, httptest.NewRequest(http.MethodGet, "/recipes?"+query.Encode(), nil))
			require.Equal(t, http.StatusOK, rr.Code)
			assert.Contains(t, rr.Body.String(), location.Name)
			assert.Contains(t, rr.Body.String(), "Want to generate one?")
			assert.Contains(t, rr.Body.String(), "Generate my shopping list")
			assert.Empty(t, rr.Result().Cookies(), "viewing the prompt must not initialize the guest allowance")
			p := DefaultParams(&location, time.Date(2026, 7, 29, 9, 0, 0, 0, time.UTC))
			p.Instructions = query.Get("instructions")
			_, err := s.ParamsFromCache(t.Context(), p.Hash())
			require.ErrorIs(t, err, cache.ErrNotFound)
			select {
			case <-generator.called:
				t.Fatal("viewing the prompt must not generate recipes")
			default:
			}

			// Submit the actual rendered form to verify its action and hidden fields.
			action, form := generationConfirmationForm(t, rr.Body.String())
			post := httptest.NewRequest(http.MethodPost, action, strings.NewReader(form.Encode()))
			post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			generated := httptest.NewRecorder()
			s.handleGenerate(generated, post)
			require.Equal(t, http.StatusSeeOther, generated.Code)
			cookies := generated.Result().Cookies()
			require.Len(t, cookies, 1)
			assert.Equal(t, guest.ShoppingListCookieName, cookies[0].Name)
			assert.Equal(t, "1", cookies[0].Value)
			target, err := url.Parse(generated.Header().Get("Location"))
			require.NoError(t, err)
			assert.Equal(t, p.Hash(), target.Query().Get("h"))
			assert.Equal(t, query.Get("help"), target.Query().Get(QueryArgHelp))
			saved, err := s.ParamsFromCache(t.Context(), p.Hash())
			require.NoError(t, err)
			assert.Equal(t, location.ID, saved.Location.ID)
			assert.Equal(t, "make it vegetarian", saved.Instructions)
			select {
			case <-generator.called:
			case <-time.After(5 * time.Second):
				t.Fatal("submitting the form must start generation")
			}
		})
	}
}

func generationConfirmationForm(t *testing.T, body string) (string, url.Values) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	require.NoError(t, err)
	form := url.Values{}
	var action string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		attrs := map[string]string{}
		for _, a := range n.Attr {
			attrs[a.Key] = a.Val
		}
		if n.Data == "form" {
			action = attrs["action"]
			assert.Equal(t, "POST", attrs["method"])
		}
		if n.Data == "input" {
			form.Set(attrs["name"], attrs["value"])
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	require.NotEmpty(t, action)
	return action, form
}

func TestDatedConfirmationSurvivesSignIn(t *testing.T) {
	t.Parallel()
	location := staticLocationLookup{location: &locations.Location{ID: "70001001", Name: "Test Store", ZipCode: "94105"}}
	guestServer := newTestServer(t, withTestClerk(noSessionAuth{}), withTestLocationServer(location))
	signedIn := newTestServer(t, withTestLocationServer(location), withTestGenerator(&captureKickgenerationGenerator{called: make(chan struct{}, 1)}))
	t.Cleanup(signedIn.Wait)
	query := url.Values{"location": {"70001001"}, "date": {"2025-03-12"}, "instructions": {"No nuts & extra greens"}, "help": {"Pick dinner"}}
	source := "/recipes?" + query.Encode()
	page := httptest.NewRecorder()
	guestServer.handleRecipes(page, httptest.NewRequest(http.MethodGet, source, nil))
	require.Equal(t, http.StatusOK, page.Code)
	action, form := generationConfirmationForm(t, page.Body.String())

	post := httptest.NewRequest(http.MethodPost, action, strings.NewReader(form.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.Header.Set("Referer", "http://example.com"+source)
	post.AddCookie(&http.Cookie{Name: guest.ShoppingListCookieName, Value: "2"})
	denied := httptest.NewRecorder()
	guestServer.handleGenerate(denied, post)
	require.Equal(t, http.StatusSeeOther, denied.Code)
	bridge, err := denied.Result().Location()
	require.NoError(t, err)
	returnTo, err := base64.RawURLEncoding.DecodeString(bridge.Query().Get("return_to_b64"))
	require.NoError(t, err)
	require.Equal(t, source, string(returnTo))

	restored := httptest.NewRecorder()
	signedIn.handleRecipes(restored, httptest.NewRequest(http.MethodGet, string(returnTo), nil))
	require.Equal(t, http.StatusOK, restored.Code)
	action, form = generationConfirmationForm(t, restored.Body.String())
	require.Equal(t, query.Get("date"), form.Get("date"))
	post = httptest.NewRequest(http.MethodPost, action, strings.NewReader(form.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	started := httptest.NewRecorder()
	signedIn.handleGenerate(started, post)
	require.Equal(t, http.StatusSeeOther, started.Code)
	list, err := started.Result().Location()
	require.NoError(t, err)
	params, err := signedIn.ParamsFromCache(t.Context(), list.Query().Get(queryArgHash))
	require.NoError(t, err)
	assert.Equal(t, query.Get("date"), params.Date.Format(time.DateOnly))
	assert.Equal(t, query.Get("instructions"), params.Instructions)
}

func TestExpiredShoppingListReturnsNotFound(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, withTestClerk(auth.DefaultMock()))
	rr := httptest.NewRecorder()
	s.handleRecipes(rr, httptest.NewRequest(http.MethodGet, "/recipes?h=expired", nil))
	require.Equal(t, http.StatusNotFound, rr.Code)
	assert.Equal(t, "shoppinglist not found\n", rr.Body.String())
	assert.Equal(t, "text/plain; charset=utf-8", rr.Header().Get("Content-Type"))
}
