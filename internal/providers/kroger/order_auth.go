package kroger

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/httpx"
	ordertypes "careme/internal/orders/types"
	"careme/internal/routing"
)

const (
	orderingTokenPrefix = "kroger_cart_tokens/"
	restartOrderPath    = "/kroger/callback/restart"
)

type OrderOptions struct {
	Cache    cache.Cache
	Client   *CartClient
	TokenKey []byte
	Origin   string
	Auth     auth.AuthClient
}

type OrderHandler struct {
	client   *CartClient
	cache    cache.Cache
	tokenKey []byte
	origin   string
	auth     auth.AuthClient
}

func NewOrderHandler(options OrderOptions) (*OrderHandler, error) {
	if len(options.TokenKey) != 32 {
		return nil, fmt.Errorf("kroger token encryption key must contain 32 bytes")
	}
	if options.Cache == nil || options.Client == nil || options.Auth == nil {
		return nil, fmt.Errorf("kroger ordering requires cache, client, authentication")
	}
	return &OrderHandler{client: options.Client, cache: options.Cache, tokenKey: append([]byte(nil), options.TokenKey...), origin: options.Origin, auth: options.Auth}, nil
}

func (a *OrderHandler) saveToken(ctx context.Context, userID string, token cartToken) error {
	block, err := aes.NewCipher(a.tokenKey)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	plaintext, err := json.Marshal(token)
	if err != nil {
		return err
	}
	ciphertext := aead.Seal(nonce, nonce, plaintext, []byte(userID))
	return a.cache.Put(ctx, orderingTokenPrefix+userID, base64.StdEncoding.EncodeToString(ciphertext), cache.Unconditional())
}

func (a *OrderHandler) loadToken(ctx context.Context, userID string) (cartToken, error) {
	reader, err := a.cache.Get(ctx, orderingTokenPrefix+userID)
	if err != nil {
		return cartToken{}, err
	}
	defer func() { _ = reader.Close() }()
	encoded, err := io.ReadAll(io.LimitReader(reader, 8192))
	if err != nil {
		return cartToken{}, err
	}
	ciphertext, err := base64.StdEncoding.DecodeString(string(encoded))
	if err != nil {
		return cartToken{}, err
	}
	block, err := aes.NewCipher(a.tokenKey)
	if err != nil {
		return cartToken{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return cartToken{}, err
	}
	if len(ciphertext) < aead.NonceSize() {
		return cartToken{}, fmt.Errorf("short Kroger token record")
	}
	plaintext, err := aead.Open(nil, ciphertext[:aead.NonceSize()], ciphertext[aead.NonceSize():], []byte(userID))
	if err != nil {
		return cartToken{}, err
	}
	var token cartToken
	if err := json.Unmarshal(plaintext, &token); err != nil {
		return cartToken{}, err
	}
	return token, nil
}

type oauthContinuation struct {
	UserID         string
	IdempotencyKey string
	Request        ordertypes.TransferRequest
	IssuedAt       time.Time
}

func oauthContinuationKey(userID, state string) string {
	return "kroger_oauth_continuations/" + userID + "/" + state
}

var errConnectionRequired = errors.New("account connection required")

func (a *OrderHandler) shopperToken(ctx context.Context, userID string) (cartToken, error) {
	token, err := a.loadToken(ctx, userID)
	if errors.Is(err, cache.ErrNotFound) {
		return cartToken{}, errConnectionRequired
	}
	if err != nil {
		return cartToken{}, fmt.Errorf("load Kroger shopper token: %w", err)
	}
	if token.AccessToken == "" {
		return cartToken{}, errConnectionRequired
	}
	if time.Now().After(token.ExpiresAt.Add(-time.Minute)) {
		token, err = a.client.refresh(ctx, token.RefreshToken)
		if err != nil {
			return cartToken{}, fmt.Errorf("refresh Kroger shopper token: %w", err)
		}
		if err = a.saveToken(ctx, userID, token); err != nil {
			return cartToken{}, fmt.Errorf("save Kroger shopper token: %w", err)
		}
	}
	return token, nil
}

func (a *OrderHandler) startAuthorization(w http.ResponseWriter, r *http.Request, userID, idempotencyKey string, input ordertypes.TransferRequest) {
	banner := authorizationBanner(input.Location.Chain)
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		httpx.InternalError(r.Context(), w, err, "Unable to connect to Kroger")
		return
	}
	state := base64.RawURLEncoding.EncodeToString(nonce)
	continuation := oauthContinuation{UserID: userID, IdempotencyKey: idempotencyKey, Request: input, IssuedAt: time.Now()}
	if err := a.saveJSON(r.Context(), oauthContinuationKey(userID, state), continuation, cache.IfNoneMatch()); err != nil {
		httpx.InternalError(r.Context(), w, err, "Unable to start Kroger connection.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "careme_kroger_state", Value: state, Path: "/kroger/callback", MaxAge: 600, HttpOnly: true, Secure: strings.HasPrefix(a.origin, "https://"), SameSite: http.SameSiteLaxMode})
	destination, err := a.client.authorizationURL(state, banner)
	if err != nil {
		httpx.InternalError(r.Context(), w, err, "Unable to start Kroger connection")
		return
	}
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

func (a *OrderHandler) handleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	userID, ok := a.cartUser(w, r, restartOrderPath)
	if !ok {
		return
	}
	cookie, err := r.Cookie("careme_kroger_state")
	if err != nil {
		http.Error(w, "Kroger connection expired", http.StatusBadRequest)
		return
	}
	clearOrderState(w)
	state := cookie.Value
	if len(state) != 43 || strings.ContainsAny(state, "/\\") || subtle.ConstantTimeCompare([]byte(state), []byte(r.URL.Query().Get("state"))) != 1 {
		http.Error(w, "Invalid Kroger connection.", http.StatusBadRequest)
		return
	}
	var continuation oauthContinuation
	if err := a.loadJSON(r.Context(), oauthContinuationKey(userID, state), &continuation); err != nil || continuation.UserID != userID || continuation.IssuedAt.IsZero() || time.Since(continuation.IssuedAt) > 10*time.Minute || time.Until(continuation.IssuedAt) > time.Minute {
		http.Error(w, "Kroger connection expired or unavailable.", http.StatusBadRequest)
		return
	}
	var existing ordertypes.Transfer
	err = a.loadJSON(r.Context(), transferKey(userID, continuation.IdempotencyKey), &existing)
	if err == nil {
		http.Redirect(w, r, existing.Destination(continuation.Request.ReturnURL), http.StatusSeeOther)
		return
	}
	if !errors.Is(err, cache.ErrNotFound) {
		httpx.InternalError(r.Context(), w, err, "Unable to read cart transfer.")
		return
	}
	if r.URL.Query().Get("error") != "" {
		http.Error(w, "Kroger connection was not approved.", http.StatusBadRequest)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "Kroger did not finish connecting your account.", http.StatusBadRequest)
		return
	}
	token, err := a.client.exchange(r.Context(), code)
	if err != nil {
		httpx.InternalError(r.Context(), w, err, "Unable to connect to Kroger.", "step", "Kroger token exchange failed")
		return
	}
	if err := a.saveToken(r.Context(), userID, token); err != nil {
		httpx.InternalError(r.Context(), w, err, "Unable to save Kroger connection.")
		return
	}
	a.createTransfer(w, r, userID, continuation.IdempotencyKey, continuation.Request)
}

// After Careme sign-in, recover only the shopping list. A new transfer requires
// a new click. The OAuth code and state never travel through the sign-in URL.
func (a *OrderHandler) restartOrder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	userID, ok := a.cartUser(w, r, restartOrderPath)
	if !ok {
		return
	}
	destination := "/user"
	cookie, err := r.Cookie("careme_kroger_state")
	if err == nil && len(cookie.Value) == 43 && !strings.ContainsAny(cookie.Value, "/\\") {
		var continuation oauthContinuation
		err := a.loadJSON(r.Context(), oauthContinuationKey(userID, cookie.Value), &continuation)
		switch {
		case err == nil:
			destination = continuation.Request.ReturnURL
		case !errors.Is(err, cache.ErrNotFound):
			httpx.InternalError(r.Context(), w, err, "Unable to recover shopping list.")
			return
		}
	}
	clearOrderState(w)
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

func clearOrderState(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: "careme_kroger_state", Path: "/kroger/callback", MaxAge: -1, HttpOnly: true})
}

// cartUser returns the session user or redirects to sign in.
func (a *OrderHandler) cartUser(w http.ResponseWriter, r *http.Request, returnURL string) (string, bool) {
	userID, ok := a.auth.GetUserIDFromRequest(r)
	if ok {
		return userID, true
	}
	http.Redirect(w, r, "/sign-in?return_to_b64="+url.QueryEscape(base64.RawURLEncoding.EncodeToString([]byte(returnURL))), http.StatusSeeOther)
	return "", false
}

func (a *OrderHandler) Register(routes routing.Registrar) {
	routes.Handle("POST /kroger/order-transfers", http.NewCrossOriginProtection().Handler(http.HandlerFunc(a.handleOrder)))
	routes.HandleFunc("GET /kroger/callback", a.handleCallback)
	routes.HandleFunc("GET "+restartOrderPath, a.restartOrder)
}
