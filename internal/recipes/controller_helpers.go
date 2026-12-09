package recipes

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"careme/internal/auth"
	"careme/internal/httpx"
	"careme/internal/templates"
)

func signInPath(returnTo string) string {
	returnTo = strings.TrimSpace(returnTo)
	if returnTo == "" {
		return "/sign-in"
	}
	// We base64-url encode the full relative target so nested query strings survive
	// Clerk's redirect_url handoff without splitting into separate top-level params.
	return "/sign-in?return_to_b64=" + url.QueryEscape(base64.RawURLEncoding.EncodeToString([]byte(returnTo)))
}

func redirectHTMXToSignIn(w http.ResponseWriter, r *http.Request, returnTo string) {
	logSignInRequired(r)
	w.Header().Set("HX-Redirect", signInPath(returnTo))
	http.Error(w, "must be logged in", http.StatusUnauthorized)
}

func logSignInRequired(r *http.Request) {
	cookie, err := r.Cookie("__session")
	slog.InfoContext(r.Context(), "Recipe action requires sign-in", "route", r.Pattern,
		"htmx", httpx.IsHTMX(r), "session_cookie_present", err == nil && cookie.Value != "")
}

func redirectToAccountRequired(w http.ResponseWriter, r *http.Request, reason auth.AccountRequiredReason, returnTo string) {
	target := auth.AccountRequiredPath(reason, returnTo)
	if httpx.IsHTMX(r) {
		w.Header().Set("HX-Redirect", target)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

type spinnerData struct {
	templates.Page
	RefreshInterval string // seconds
	StatusMessage   string
	ServerSignedIn  bool
	CurrentPath     string
	RetryPath       string
	GenerationError string
}

func newSpinnerData(ctx context.Context) spinnerData {
	return spinnerData{
		Page:           templates.NewPage(ctx),
		ServerSignedIn: true, // clerk refresh doesn't need to reload because spin will just do it anyways
	}
}

func spin(ctx context.Context, w http.ResponseWriter, r *http.Request, status string) {
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")

	data := newSpinnerData(ctx)
	data.RefreshInterval = "10" // seconds
	data.StatusMessage = status
	data.CurrentPath = r.URL.RequestURI()

	if httpx.IsHTMX(r) {
		if err := templates.Spin.ExecuteTemplate(w, "spin_progress", data); err != nil {
			httpx.InternalError(ctx, w, err, "template error", "step", "spin progress template execute error")
		}
		return
	}

	if err := templates.Spin.Execute(w, data); err != nil {
		httpx.InternalError(ctx, w, err, "template error", "step", "home template execute error")
	}
}

func (s *server) renderRecipeRegenerationRetry(ctx context.Context, w http.ResponseWriter, r *http.Request, hash string) {
	retryURL := url.URL{Path: "/recipe/" + url.PathEscape(hash) + "/regenerate"}
	renderGenerationRetry(ctx, w, r, retryURL.String(), "")
}

func renderGenerationRetry(ctx context.Context, w http.ResponseWriter, r *http.Request, retryPath, generationError string) {
	data := newSpinnerData(ctx)
	data.RetryPath = retryPath
	data.GenerationError = generationError

	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	if httpx.IsHTMX(r) {
		if err := templates.Spin.ExecuteTemplate(w, "generation_retry", data); err != nil {
			httpx.InternalError(ctx, w, err, "template error", "step", "generation retry template execute error")
		}
		return
	}
	if err := templates.Spin.Execute(w, data); err != nil {
		httpx.InternalError(ctx, w, err, "template error", "step", "generation retry page execute error")
	}
}

func renderMissingShoppingList(ctx context.Context, w http.ResponseWriter, p *generatorParams, help string, signedIn bool) {
	data := struct {
		templates.Page
		Params         *generatorParams
		Help           string
		ServerSignedIn bool
	}{templates.NewPage(ctx), p, help, signedIn}
	data.Title = "Let's get cooking"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.WriteHeader(http.StatusOK)
	if err := templates.MissingShoppingList.Execute(w, data); err != nil {
		slog.ErrorContext(ctx, "missing shopping list template execute error", "error", err)
	}
}

// redirectToHash keeps only query arguments explicitly named by the caller.
func redirectToHash(w http.ResponseWriter, r *http.Request, hash string, argsToKeep ...string) {
	args := url.Values{} // intentionally clear other args
	if slices.Contains(argsToKeep, QueryArgHelp) {
		args.Set(QueryArgHelp, r.URL.Query().Get(QueryArgHelp))
	}
	redirectToHashWithArgs(w, r, hash, args)
}

func redirectToRecipe(w http.ResponseWriter, r *http.Request, hash string) {
	u := url.URL{Path: "/recipe/" + url.PathEscape(hash)}
	if httpx.IsHTMX(r) {
		w.Header().Set("HX-Redirect", u.String())
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

func redirectToRecipeRegeneration(w http.ResponseWriter, r *http.Request, hash, jobID string) {
	u := url.URL{Path: "/recipe/" + url.PathEscape(hash) + "/regen/" + url.PathEscape(jobID)}
	if httpx.IsHTMX(r) {
		w.Header().Set("HX-Redirect", u.String())
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

func redirectToHashWithConversion(w http.ResponseWriter, r *http.Request, hash string, event templates.ConversionEvent) {
	args := url.Values{}
	args.Add(queryArgConversion, string(event))
	if help := r.URL.Query().Get(QueryArgHelp); help != "" {
		args.Set(QueryArgHelp, help)
	}
	redirectToHashWithArgs(w, r, hash, args)
}

func redirectToHashWithArgs(w http.ResponseWriter, r *http.Request, hash string, args url.Values) {
	u := url.URL{Path: "/recipes"}
	args.Set(queryArgHash, hash)

	u.RawQuery = args.Encode()
	if httpx.IsHTMX(r) {
		w.Header().Set("HX-Redirect", u.String())
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}
