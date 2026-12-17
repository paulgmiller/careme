package recipes

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/httpx"
	"careme/internal/routing"
	"careme/internal/templates"
	utypes "careme/internal/users/types"
)

func (s *server) registerSelectionRoutes(mux routing.Registrar) {
	mux.HandleFunc("POST /recipe/{hash}/save", s.handleSaveRecipe)
	mux.HandleFunc("POST /recipe/{hash}/dismiss", s.handleDismissRecipe)
	mux.HandleFunc("POST /recipes/{meal}/hide", s.setHidden(true))
	mux.HandleFunc("POST /recipes/{meal}/restore", s.setHidden(false))
}

func (s *server) setHidden(hidden bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		hash := strings.TrimSpace(r.URL.Query().Get(queryArgHash))
		if !httpx.IsHTMX(r) || hash == "" {
			http.Error(w, "shopping list required", http.StatusBadRequest)
			return
		}
		user, err := s.storage.FromRequest(ctx, r, s.clerk)
		if errors.Is(err, auth.ErrNoSession) {
			redirectHTMXToSignIn(w, r, shoppingListArgs(map[string]string{queryArgHash: hash}))
			return
		}
		if err != nil {
			httpx.InternalError(ctx, w, err, "unable to load account")
			return
		}
		selection, err := s.loadRecipeSelection(ctx, user.ID, hash)
		if err != nil {
			httpx.InternalError(ctx, w, err, "failed to load recipe selection")
			return
		}
		id := r.PathValue("meal")
		if hidden {
			selection[id] = true
		} else {
			delete(selection, id)
		}
		if err := s.saveRecipeSelection(ctx, user.ID, hash, selection); err != nil {
			httpx.InternalError(ctx, w, err, "failed to update recipe selection")
			return
		}
		s.showRecipes(w, r, hash, user)
	}
}

func (s *server) handleSaveRecipe(w http.ResponseWriter, r *http.Request) {
	s.setProfileRecipe(w, r, true)
}

func (s *server) handleDismissRecipe(w http.ResponseWriter, r *http.Request) {
	s.setProfileRecipe(w, r, false)
}

func (s *server) setProfileRecipe(w http.ResponseWriter, r *http.Request, saved bool) {
	ctx := r.Context()
	hash := strings.TrimSpace(r.PathValue("hash"))
	if !httpx.IsHTMX(r) || hash == "" || r.ParseForm() != nil {
		http.Error(w, "invalid recipe request", http.StatusBadRequest)
		return
	}
	origin := strings.TrimSpace(r.FormValue(queryArgHash))
	if origin == "" {
		http.Error(w, "recipe list hash not found", http.StatusBadRequest)
		return
	}
	user, err := s.storage.FromRequest(ctx, r, s.clerk)
	if errors.Is(err, auth.ErrNoSession) {
		returnTo := "/recipe/" + url.PathEscape(hash)
		// Guests see Save, so explain why an account is required. Only signed-in
		// users see Dismiss, so send them straight to sign-in if their session expired.
		if saved {
			redirectToAccountRequired(w, r, auth.AccountRequiredAddRecipe, returnTo)
		} else {
			redirectHTMXToSignIn(w, r, returnTo)
		}
		return
	}
	if err != nil {
		httpx.InternalError(ctx, w, err, "unable to load account")
		return
	}
	recipe, err := s.SingleFromCache(ctx, hash)
	if errors.Is(err, cache.ErrNotFound) {
		http.Error(w, "recipe not found", http.StatusNotFound)
		return
	}
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to load recipe", "hash", hash)
		return
	}
	if err := s.storage.SetRecipeSaved(user, userRecipe(*recipe), saved); err != nil {
		httpx.InternalError(ctx, w, err, "failed to update recipe history", "hash", hash)
		return
	}
	if saved {
		w.Header().Set("HX-Trigger", `{"careme:saved-recipes-changed":{},"careme:recipe-saved":{}}`)
	}
	renderHTML(ctx, w, templates.Recipe, "recipe_save_action", newRecipeSaveActionView(*recipe, origin, saved))
}

func (s *server) recipeImageExistsForCard(ctx context.Context, recipeHash string) bool {
	exists, err := s.images.Exists(ctx, recipeHash)
	if err != nil {
		slog.ErrorContext(ctx, "failed to check cached recipe image for recipe card render", "recipe_hash", recipeHash, "error", err)
		return false
	}
	return exists
}

func userRecipe(recipe ai.Recipe) utypes.Recipe {
	return utypes.Recipe{Title: recipe.Title, Hash: recipe.ComputeHash(), CreatedAt: time.Now()}
}
