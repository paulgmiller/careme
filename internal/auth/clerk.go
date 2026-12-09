package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"careme/internal/config"
	"careme/internal/httpx"
	"careme/internal/logsetup"
	"careme/internal/routing"
	"careme/internal/seasons"
	"careme/internal/templates"

	"github.com/clerk/clerk-sdk-go/v2"
	clerkhttp "github.com/clerk/clerk-sdk-go/v2/http"
	"github.com/clerk/clerk-sdk-go/v2/jwks"
	"github.com/clerk/clerk-sdk-go/v2/session"
	"github.com/clerk/clerk-sdk-go/v2/user"
	"github.com/samber/lo"
)

var ErrNoSession = errors.New("no valid session found")

type AccountRequiredReason string

const (
	AccountRequiredGenerationLimit AccountRequiredReason = "generation-limit"
	AccountRequiredAddRecipe       AccountRequiredReason = "add-recipe"
)

func AccountRequiredPath(reason AccountRequiredReason, returnTo string) string {
	values := url.Values{
		"reason":        []string{string(reason)},
		"return_to_b64": []string{base64.RawURLEncoding.EncodeToString([]byte(returnTo))},
	}
	return "/account-required?" + values.Encode()
}

type AuthClient interface {
	GetUserEmail(ctx context.Context, clerkUserID string) (string, error)
	GetUserIDFromRequest(r *http.Request) (string, bool)
	WithAuthHTTP(handler http.Handler) http.Handler
	Register(mux routing.Registrar)
}

// Client wraps Clerk SDK functionality
// todo private
type clerkClient struct {
	cfg           *config.Config
	userClient    *user.Client
	sessionClient *session.Client
	jwksClient    *jwks.Client
}

var _ AuthClient = (*clerkClient)(nil)

// newClient creates a new Clerk client wrapper
func newClient(cfg *config.Config) (*clerkClient, error) {
	if cfg.Clerk.SecretKey == "" {
		return nil, fmt.Errorf("clerk secret key is required")
	}

	clientConfig := &clerk.ClientConfig{
		Key: new(cfg.Clerk.SecretKey),
	}

	return &clerkClient{
		userClient:    user.NewClient(clientConfig),
		sessionClient: session.NewClient(clientConfig),
		jwksClient:    jwks.NewClient(clientConfig),
		cfg:           cfg,
	}, nil
}

func (c *clerkClient) GetUserEmail(ctx context.Context, clerkUserID string) (string, error) {
	// todo can we pull this right off of claims? not woth bothering?
	clerkUser, err := c.userClient.Get(ctx, clerkUserID)
	if err != nil {
		return "", fmt.Errorf("failed to fetch clerk user: %w", err)
	}

	// Get primary email from Clerk user.
	// do we need to rync this ever?
	var primaryEmail string
	for _, emailAddr := range clerkUser.EmailAddresses {
		if clerkUser.PrimaryEmailAddressID != nil &&
			emailAddr.ID == *clerkUser.PrimaryEmailAddressID {
			primaryEmail = emailAddr.EmailAddress
			break
		}
	}

	if primaryEmail == "" {
		return "", fmt.Errorf("no primary email found for clerk user %s", clerkUserID)
	}

	return primaryEmail, nil
}

// GetUserIDFromRequest returns the user ID and whether the request has a session.
func (c *clerkClient) GetUserIDFromRequest(r *http.Request) (string, bool) {
	sessionClaims, ok := clerk.SessionClaimsFromContext(r.Context())
	if !ok || sessionClaims == nil {
		return "", false
	}
	return sessionClaims.Subject, true
}

func withRequestUser(client AuthClient, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, ok := client.GetUserIDFromRequest(r); ok {
			r = r.WithContext(logsetup.WithUserID(r.Context(), user))
		}
		next.ServeHTTP(w, r)
	})
}

// WithAuthHTTP wraps handler with Clerk authentication and adds the verified
// user ID to the request context for logging and tracing.
func (c *clerkClient) WithAuthHTTP(handler http.Handler) http.Handler {
	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Careme-Session") == "required" {
			if _, ok := c.GetUserIDFromRequest(r); !ok {
				sessionUnauthorized(w)
				return
			}
		}
		handler.ServeHTTP(w, r)
	})
	return clerkhttp.WithHeaderAuthorization(
		clerkhttp.AuthorizationFailureHandler(guard),
		clerkhttp.AuthorizationJWTExtractor(func(r *http.Request) string {
			if cookie, err := r.Cookie("__session"); err == nil {
				return cookie.Value
			}
			return ""
		}),
		clerkhttp.JWKSClient(c.jwksClient),
	)(withRequestUser(c, guard))
}

func sessionUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Careme-Session", "sign-in")
	http.Error(w, "Sign in to continue.", http.StatusUnauthorized)
}

// SignInRequired prompts in place on HTMX pages. Browser navigation returns
// through a GET so that signing in cannot replay a form submission.
func SignInRequired(w http.ResponseWriter, r *http.Request) {
	if httpx.IsHTMX(r) {
		sessionUnauthorized(w)
		return
	}
	target := httpx.RequestPath(r)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		target = httpx.LocalReferrerPath(r)
	}
	if target = sanitizeReturnTo(target); target == "" {
		target = "/"
	}
	http.Redirect(w, r, authPath("/sign-in", target), http.StatusSeeOther)
}

func (c *clerkClient) logout(w http.ResponseWriter, r *http.Request) {
	claims, ok := clerk.SessionClaimsFromContext(r.Context())
	if ok && claims.SessionID != "" {
		// Revoke the active Clerk session (sid claim).
		_, _ = c.sessionClient.Revoke(r.Context(), &session.RevokeParams{ID: claims.SessionID})
	}

	// Clear app-domain cookies that can re-bootstrap auth.
	clearCookie(w, "__session")
	clearCookie(w, "__clerk_db_jwt") // common in dev flows
	clearCookie(w, "__client")       // if present in your setup

	// Redirect to a logged-out page in your app.
	http.Redirect(w, r, "/", http.StatusFound)
}

func clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true, // keep this true in prod
		SameSite: http.SameSiteLaxMode,
	})
}

func (c *clerkClient) Register(mux routing.Registrar) {
	mux.HandleFunc("/logout", c.logout)
	mux.HandleFunc("/account-required", func(w http.ResponseWriter, r *http.Request) {
		returnTo := returnToFromRequest(r)
		if returnTo == "" {
			http.Error(w, "invalid return destination", http.StatusBadRequest)
			return
		}

		var title, message string
		switch AccountRequiredReason(strings.TrimSpace(r.URL.Query().Get("reason"))) {
		case AccountRequiredGenerationLimit:
			title = "Ready for more recipes?"
			message = "You've used your two free recipe builds. Sign in or create an account to keep building recipes and trying new chef notes."
		case AccountRequiredAddRecipe:
			title = "Save this recipe to your kitchen"
			message = "Sign in or create an account to add recipes to your kitchen and keep them for later."
		default:
			http.Error(w, "invalid account requirement", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		data := struct {
			Title           string
			Message         string
			SignInPath      string
			SignUpPath      string
			ClarityScript   template.HTML
			GoogleTagScript template.HTML
			Style           seasons.Style
		}{
			Title:           title,
			Message:         message,
			SignInPath:      authPath("/sign-in", returnTo),
			SignUpPath:      authPath("/sign-up", returnTo),
			ClarityScript:   templates.ClarityScript(r.Context()),
			GoogleTagScript: templates.GoogleTagScript(),
			Style:           seasons.GetCurrentStyle(),
		}
		if err := templates.AccountRequired.Execute(w, data); err != nil {
			httpx.InternalError(r.Context(), w, err, "template error", "step", "account required template execute error")
		}
	})
	mux.HandleFunc("/sign-in", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, c.signInURL(r, false), http.StatusSeeOther)
	})
	mux.HandleFunc("/sign-up", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, c.signInURL(r, true), http.StatusSeeOther)
	})
	mux.HandleFunc("/auth/establish", func(w http.ResponseWriter, r *http.Request) {
		if c.cfg.Clerk.PublishableKey == "" {
			http.Error(w, "clerk publishable key missing", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		data := struct {
			PublishableKey  string
			GoogleTagScript template.HTML
			UserExistsURL   string
			ReturnTo        string // read from a data- attribute in the template to avoid JS-string escaping concerns
		}{
			PublishableKey:  c.cfg.Clerk.PublishableKey,
			GoogleTagScript: templates.GoogleTagScript(),
			UserExistsURL:   "/user/exists",
			ReturnTo:        returnToFromRequest(r),
		}
		if err := templates.AuthEstablish.Execute(w, data); err != nil {
			httpx.InternalError(r.Context(), w, err, "template error", "step", "auth establish template execute error")
		}
	})
}

func authPath(path, returnTo string) string {
	values := url.Values{
		"return_to_b64": []string{base64.RawURLEncoding.EncodeToString([]byte(returnTo))},
	}
	return path + "?" + values.Encode()
}

func (c *clerkClient) signInURL(r *http.Request, signup bool) string {
	base := c.cfg.Clerk.Signin()
	if signup {
		base = c.cfg.Clerk.Signup()
	}
	redirectURL := c.authEstablishURL(r, returnToFromRequest(r))
	u := lo.Must(url.Parse(base))
	q := u.Query()
	q.Set("redirect_url", redirectURL)
	u.RawQuery = q.Encode()
	return u.String()
}

func (c *clerkClient) authEstablishURL(r *http.Request, returnTo string) string {
	origin := c.publicOriginForRequest(r)
	u := lo.Must(url.Parse(origin + "/auth/establish"))
	q := u.Query()
	if returnTo != "" {
		// Keep the entire relative return target in one opaque query value so
		// nested ?a=1&b=2 segments are not broken apart during Clerk redirects.
		q.Set("return_to_b64", base64.RawURLEncoding.EncodeToString([]byte(returnTo)))
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (c *clerkClient) publicOriginForRequest(r *http.Request) string {
	if c.cfg != nil {
		if origin := strings.TrimRight(strings.TrimSpace(c.cfg.PublicOrigin), "/"); origin != "" {
			return origin
		}
	}
	if origin := publicOriginFromRequest(r); origin != "" {
		return origin
	}
	if c.cfg != nil {
		return c.cfg.ResolvedPublicOrigin()
	}
	return "http://localhost:8080"
}

func publicOriginFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}

	scheme := firstForwardedValue(r.Header.Get("X-Forwarded-Proto"))
	if scheme == "" && r.URL != nil {
		scheme = r.URL.Scheme
	}
	if scheme == "" && r.TLS != nil {
		scheme = "https"
	}
	if scheme == "" {
		scheme = "http"
	}
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}

	host := firstForwardedValue(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = r.Host
	}
	if host == "" && r.URL != nil {
		host = r.URL.Host
	}
	host = strings.TrimSpace(host)
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\") || strings.Contains(host, "@") {
		return ""
	}

	u := &url.URL{Scheme: scheme, Host: host}
	if u.Hostname() == "" {
		return ""
	}
	return strings.TrimRight(u.String(), "/")
}

func firstForwardedValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if beforeComma, _, ok := strings.Cut(value, ","); ok {
		value = beforeComma
	}
	return strings.TrimSpace(value)
}

func returnToFromRequest(r *http.Request) string {
	encoded := strings.TrimSpace(r.URL.Query().Get("return_to_b64"))
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	return sanitizeReturnTo(string(decoded))
}

// only allow redirects to relative paths in our app.
func sanitizeReturnTo(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") {
		return ""
	}
	if strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "\\\r\n\t") {
		return ""
	}
	return raw
}

// Toss this in if you're confused :)
/*
func DebugAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		hasDB := q.Has("__clerk_db_jwt")

		authz := r.Header.Get("Authorization")
		hasAuthz := authz != ""

		// list cookie names only (don’t log values)
		cookieNames := []string{}
		for _, c := range r.Cookies() {
			cookieNames = append(cookieNames, c.Name)
		}

		log.Printf("auth-debug path=%s host=%s xf_proto=%q xf_host=%q hasAuthz=%t has__clerk_db_jwt=%t cookies=%v",
			r.URL.Path,
			r.Host,
			r.Header.Get("X-Forwarded-Proto"),
			r.Header.Get("X-Forwarded-Host"),
			hasAuthz,
			hasDB,
			cookieNames,
		)

		next.ServeHTTP(w, r)

	})
}*/
