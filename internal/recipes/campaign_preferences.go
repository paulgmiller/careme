package recipes

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/httpx"
	"careme/internal/templates"
	utypes "careme/internal/users/types"
)

const preferenceCookie = "careme_dinner_preview"

type preferenceOffer struct {
	Directive string
	Revision  string
	Review    bool
	ReturnTo  string
}

func fingerprint(text string) string {
	sum := sha256.Sum256([]byte(text))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Menu URLs can be shared. Only offer a suggestion to a browser that submitted
// it. Keep the text itself out of both cookies and sign-in return URLs.
func setPreferenceCookie(w http.ResponseWriter, r *http.Request, suggestion string) {
	c := &http.Cookie{Name: preferenceCookie, Path: "/recipes", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteLaxMode, MaxAge: -1}
	if suggestion != "" {
		c.Value = fingerprint(suggestion)
		c.MaxAge = 3600
	}
	http.SetCookie(w, c)
}

func (p *GeneratorParams) preferenceSuggestion(r *http.Request) string {
	if p.Campaign == nil || p.Campaign.SuggestedDirective == "" {
		return ""
	}
	c, err := r.Cookie(preferenceCookie)
	if err != nil || c.Value != fingerprint(p.Campaign.SuggestedDirective) {
		return ""
	}
	return p.Campaign.SuggestedDirective
}

func preferenceRevision(user *utypes.User) string {
	return fingerprint(user.ID + "\x00" + user.Directive)
}

func reviewURL(hash string) string {
	return "/recipes?h=" + url.QueryEscape(hash) + "&preferences=review#dinner-preferences"
}

func campaignOffer(r *http.Request, input shoppingListViewInput) *preferenceOffer {
	if input.progress.Generating {
		return nil
	}
	suggestion := input.params.preferenceSuggestion(r)
	if suggestion == "" {
		return nil
	}
	offer := &preferenceOffer{ReturnTo: reviewURL(input.hash), Review: r.URL.Query().Get("preferences") == "review"}
	if user := input.currentUser; user != nil {
		offer.Revision = preferenceRevision(user)
		existing := strings.TrimSpace(strings.ReplaceAll(user.Directive, "\r\n", "\n"))
		lines := strings.Split(existing, "\n")
		for line := range strings.SplitSeq(suggestion, "\n") {
			if line != "" && !slices.Contains(lines, line) {
				lines = append(lines, line)
			}
		}
		offer.Directive = strings.TrimSpace(strings.Join(lines, "\n"))
		if offer.Directive == existing {
			return nil
		}
	}
	return offer
}

func (s *server) handleCampaignPreferences(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !httpx.IsHTMX(r) || r.ParseForm() != nil {
		http.Error(w, "invalid preference submission", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	hash := r.PathValue("hash")
	p, err := s.ParamsFromCache(ctx, hash)
	if errors.Is(err, cache.ErrNotFound) {
		http.Error(w, "menu not found", http.StatusNotFound)
		return
	}
	if err != nil {
		httpx.InternalError(ctx, w, err, "unable to load dinner preferences")
		return
	}
	if p.preferenceSuggestion(r) == "" {
		http.Error(w, "preference preview expired", http.StatusConflict)
		return
	}
	if r.PostForm.Get("action") == "skip" {
		setPreferenceCookie(w, r, "")
		w.WriteHeader(http.StatusOK)
		return
	}
	directive := strings.TrimSpace(r.PostForm.Get("directive"))
	if r.PostForm.Get("action") != "save" || directive == "" {
		http.Error(w, "enter cooking preferences", http.StatusBadRequest)
		return
	}
	user, err := s.storage.FromRequest(ctx, r, s.clerk)
	if errors.Is(err, auth.ErrNoSession) {
		redirectHTMXToSignIn(w, r, reviewURL(hash))
		return
	}
	if err != nil {
		httpx.InternalError(ctx, w, err, "unable to load account")
		return
	}
	if r.PostForm.Get("revision") != preferenceRevision(user) {
		http.Error(w, "preferences have changed", http.StatusConflict)
		return
	}
	user.Directive = directive
	if err := s.storage.Update(user); err != nil {
		httpx.InternalError(ctx, w, err, "unable to save cooking preferences")
		return
	}
	setPreferenceCookie(w, r, "")
	renderHTML(ctx, w, templates.ShoppingList, "dinner_preferences_saved", nil)
}
