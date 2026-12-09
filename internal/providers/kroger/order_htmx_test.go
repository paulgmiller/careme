package kroger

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
	ordertypes "careme/internal/orders/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCartTransferBrowserLoginRedirect(t *testing.T) {
	a := orderFixture(t, func(*http.Request) (*http.Response, error) { t.Fatal("must connect first"); return nil, nil })
	response := postOrder(orderMux(a), orderForm())
	require.Equal(t, http.StatusSeeOther, response.Code)
	destination, err := url.Parse(response.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "https", destination.Scheme)
	assert.NotEmpty(t, destination.Query().Get("state"))
	assert.Empty(t, response.Header().Get("HX-Redirect"))
	assert.NotContains(t, response.Body.String(), "Connect account")
}

func TestCartTransferBrowserReopensSavedDestination(t *testing.T) {
	for _, status := range []ordertypes.TransferStatus{ordertypes.TransferPending, ordertypes.TransferFailed, ordertypes.TransferApplied} {
		t.Run(string(status), func(t *testing.T) {
			a := orderFixture(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("redirecting must not write cart")
				return nil, nil
			})
			transfer := ordertypes.Transfer{TransferID: "list-hash", Status: status, CartURL: "https://www.qfc.com/cart", Items: []ordertypes.TransferItem{{RejectedQuantity: 1, ProductID: "missing", RejectionReason: "product_unavailable"}}}
			require.NoError(t, a.saveJSON(t.Context(), transferKey("mock-clerk-user-id", transfer.TransferID), transfer, cache.Unconditional()))
			response := postOrder(orderMux(a), orderForm())
			assert.Equal(t, http.StatusSeeOther, response.Code)
			if status == ordertypes.TransferFailed {
				assert.Equal(t, mustOrderRequest(t).ReturnURL, response.Header().Get("Location"))
			} else {
				assert.Equal(t, transfer.CartURL, response.Header().Get("Location"))
			}
		})
	}
}

func TestCartTransferSignInReturnsToShoppingList(t *testing.T) {
	a := orderFixture(t, func(*http.Request) (*http.Response, error) { t.Fatal("must sign in first"); return nil, nil })
	a.auth = orderNoSession{AuthClient: auth.DefaultMock()}
	response := postOrder(orderMux(a), orderForm())
	require.Equal(t, http.StatusSeeOther, response.Code)
	destination, err := url.Parse(response.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "/sign-in", destination.Path)
	returnURL, err := base64.RawURLEncoding.DecodeString(destination.Query().Get("return_to_b64"))
	require.NoError(t, err)
	assert.Equal(t, "/recipes?h=list-hash#shopping-list-section", string(returnURL))
}

func TestCartTransferNativePostRedirectsToCart(t *testing.T) {
	a := orderFixture(t, func(*http.Request) (*http.Response, error) { return cartResponse(http.StatusNoContent, ""), nil })
	saveShopper(t, a, time.Now().Add(time.Hour))
	response := postOrder(orderMux(a), orderForm())
	assert.Equal(t, http.StatusSeeOther, response.Code)
	assert.Equal(t, "https://www.qfc.com/cart", response.Header().Get("Location"))
	assert.Empty(t, response.Header().Get("HX-Redirect"))
}

func TestExpiredCaremeSessionRestartsKrogerOrder(t *testing.T) {
	a := orderFixture(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("recovery must not write to the cart")
		return nil, nil
	})
	mux := orderMux(a)
	cookie := connectOrder(t, mux, orderForm()).Result().Cookies()[0]
	a.auth = orderNoSession{AuthClient: auth.DefaultMock()}
	callback := httptest.NewRequest(http.MethodGet, "/kroger/callback?code=retailer-code&state="+cookie.Value, nil)
	callback.AddCookie(cookie)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, callback)
	require.Equal(t, http.StatusSeeOther, response.Code)
	signIn, err := url.Parse(response.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/sign-in", signIn.Path)
	returnURL, err := base64.RawURLEncoding.DecodeString(signIn.Query().Get("return_to_b64"))
	require.NoError(t, err)
	require.Equal(t, restartOrderPath, string(returnURL))

	a.auth = auth.DefaultMock()
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		want   string
	}{
		{"original shopper", cookie, mustOrderRequest(t).ReturnURL},
		{"expired browser state", nil, "/user"},
		{"unknown state", &http.Cookie{Name: cookie.Name, Value: strings.Repeat("a", 43)}, "/user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restart := httptest.NewRequest(http.MethodGet, string(returnURL), nil)
			if tc.cookie != nil {
				restart.AddCookie(tc.cookie)
			}
			result := httptest.NewRecorder()
			mux.ServeHTTP(result, restart)
			require.Equal(t, http.StatusSeeOther, result.Code)
			require.Equal(t, tc.want, result.Header().Get("Location"))
			require.Equal(t, -1, result.Result().Cookies()[0].MaxAge)
		})
	}
}
