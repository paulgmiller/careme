package recipes

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"slices"

	"careme/internal/auth"
	"careme/internal/httpx"
	"careme/internal/templates"
)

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

func (s *server) newSpinnerData(ctx context.Context, r *http.Request) spinnerData {
	_, signedIn := s.clerk.GetUserIDFromRequest(r)
	return spinnerData{
		Page:           templates.NewPage(ctx),
		ServerSignedIn: signedIn,
	}
}

func (s *server) spin(ctx context.Context, w http.ResponseWriter, r *http.Request, status string) {
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")

	data := s.newSpinnerData(ctx, r)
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
	s.renderGenerationRetry(ctx, w, r, retryURL.String(), "")
}

func (s *server) renderGenerationRetry(ctx context.Context, w http.ResponseWriter, r *http.Request, retryPath, generationError string) {
	data := s.newSpinnerData(ctx, r)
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
