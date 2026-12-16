package recipes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
}

func (s *server) handleSaveRecipe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !httpx.IsHTMX(r) {
		http.Error(w, "htmx request required", http.StatusBadRequest)
		return
	}
	recipeHash := strings.TrimSpace(r.PathValue("hash"))
	if recipeHash == "" {
		http.Error(w, "missing recipe hash", http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}

	shoppingListHash := strings.TrimSpace(r.FormValue(queryArgHash))
	if shoppingListHash == "" {
		http.Error(w, "recipe list hash not found", http.StatusBadRequest)
		return
	}
	pending := r.URL.Query().Has("pending")
	currentUser, err := s.storage.FromRequest(ctx, r, s.clerk)
	if err != nil {
		if errors.Is(err, auth.ErrNoSession) {
			returnTo := shoppingListArgs(map[string]string{
				queryArgHash: shoppingListHash,
			})
			if pending {
				redirectHTMXToSignIn(w, r, returnTo)
				return
			}
			redirectToAccountRequired(w, r, auth.AccountRequiredAddRecipe, returnTo)
			return
		}
		httpx.InternalError(ctx, w, err, "unable to load account", "operation", "save recipe")
		return
	}
	selection, err := s.loadRecipeSelection(ctx, currentUser.ID, shoppingListHash)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to load recipe selection")
		return
	}
	if pending {
		// Undo a plan dismissal without adding the recipe, even after review.
		selection.clearDismissal(recipeHash)
	} else {
		selection.markSaved(recipeHash)
	}
	if err := s.saveRecipeSelection(ctx, currentUser.ID, shoppingListHash, selection); err != nil {
		httpx.InternalError(ctx, w, err, "failed to save recipe selection")
		return
	}

	if pending {
		s.writeRestoredPlanCard(ctx, w, shoppingListHash, recipeHash)
		return
	}
	recipe, err := s.saveRecipeForUser(ctx, currentUser, recipeHash)
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			http.Error(w, "recipe not found", http.StatusNotFound)
			return
		}
		httpx.InternalError(ctx, w, err, "failed to save recipe", "shoppingListHash", shoppingListHash, "recipe_hash", recipeHash)
		return
	}

	if err := s.writeRecipeSelectionResponse(ctx, w, r, currentUser, recipeHash, *recipe, shoppingListHash, true); err != nil {
		httpx.InternalError(ctx, w, err, "failed to write response", "step", "render save response", "hash", recipeHash)
	}
}

func (s *server) saveRecipeForUser(ctx context.Context, currentUser *utypes.User, recipeHash string) (*ai.Recipe, error) {
	recipe, err := s.SingleFromCache(ctx, recipeHash)
	if err != nil {
		return nil, fmt.Errorf("load recipe: %w", err)
	}
	if err := s.storage.SetRecipeSaved(currentUser, userRecipe(*recipe), true /* saved */); err != nil {
		return nil, fmt.Errorf("save recipe to user profile: %w", err)
	}

	return recipe, nil
}

func (s *server) handleDismissRecipe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !httpx.IsHTMX(r) {
		http.Error(w, "htmx request required", http.StatusBadRequest)
		return
	}
	recipeHash := strings.TrimSpace(r.PathValue("hash"))
	if recipeHash == "" {
		http.Error(w, "missing recipe hash", http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}

	selectionHash := strings.TrimSpace(r.FormValue(queryArgHash))
	if selectionHash == "" {
		http.Error(w, "recipe list hash not found", http.StatusBadRequest)
		return
	}

	currentUser, err := s.storage.FromRequest(ctx, r, s.clerk)
	if err != nil {
		if errors.Is(err, auth.ErrNoSession) {
			returnTo := "/recipe/" + url.PathEscape(recipeHash)
			if !isSingleRecipeAction(r) {
				returnTo = shoppingListArgs(map[string]string{queryArgHash: selectionHash})
			}
			redirectHTMXToSignIn(w, r, returnTo)
			return
		}
		httpx.InternalError(ctx, w, err, "unable to load account", "operation", "dismiss recipe")
		return
	}
	selection, err := s.loadRecipeSelection(ctx, currentUser.ID, selectionHash)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to dismiss recipe", "step", "load selection", "selection_hash", selectionHash)
		return
	}
	selection.markDismissed(recipeHash)
	if err := s.saveRecipeSelection(ctx, currentUser.ID, selectionHash, selection); err != nil {
		httpx.InternalError(ctx, w, err, "failed to dismiss recipe", "step", "save selection", "selection_hash", selectionHash)
		return
	}

	if r.URL.Query().Has("pending") {
		s.writePlanCard(ctx, w, selectionHash, recipeHash, true)
		return
	}
	recipe, recipeErr := s.SingleFromCache(ctx, recipeHash)
	if recipeErr != nil {
		if errors.Is(recipeErr, cache.ErrNotFound) {
			http.Error(w, "recipe not found", http.StatusNotFound)
			return
		}
		httpx.InternalError(ctx, w, recipeErr, "failed to dismiss recipe", "step", "load recipe", "hash", recipeHash)
		return
	}
	if err := s.storage.SetRecipeSaved(currentUser, userRecipe(*recipe), false /* saved */); err != nil {
		httpx.InternalError(ctx, w, err, "failed to dismiss recipe", "step", "record dismissal")
		return
	}

	if err := s.writeRecipeSelectionResponse(ctx, w, r, currentUser, recipeHash, *recipe, selectionHash, false); err != nil {
		httpx.InternalError(ctx, w, err, "failed to write response", "step", "render dismiss response", "hash", recipeHash)
	}
}

func (s *server) writeRestoredPlanCard(ctx context.Context, w http.ResponseWriter, listHash, planHash string) {
	// Once polling stops, Restore must show the finished recipe immediately.
	list, err := s.FromCache(ctx, listHash)
	if errors.Is(err, cache.ErrNotFound) {
		s.writePlanCard(ctx, w, listHash, planHash, false)
		return
	}
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to load shopping list")
		return
	}
	for _, recipe := range list.Recipes {
		if recipe.PlanHash == planHash {
			hash := recipe.ComputeHash()
			httpx.SetHTMLContentType(w)
			if err := writeShoppingRecipeCard(w, recipe, shoppingRecipeInput{
				ShoppingListHash:   listHash,
				ServerSignedIn:     true,
				WineRecommendation: s.wineRecommendationForCard(ctx, hash),
				HasImage:           s.recipeImageExistsForCard(ctx, hash),
			}); err != nil {
				httpx.InternalError(ctx, w, err, "failed to restore recipe card")
			}
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) writePlanCard(ctx context.Context, w http.ResponseWriter, listHash, planHash string, dismissed bool) {
	plan, err := s.menuPlanFromCache(ctx, listHash)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to load menu plan")
		return
	}
	for _, meal := range plan.Plans {
		card := pendingRecipeView(meal, listHash)
		if card.Hash == planHash {
			card.Dismissed = dismissed
			card.ServerSignedIn = true
			renderHTML(ctx, w, templates.ShoppingList, "shopping_recipe_card", card)
			return
		}
	}
	// An unknown dismissal has no card to replace.
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) writeRecipeSelectionResponse(ctx context.Context, w http.ResponseWriter, r *http.Request, currentUser *utypes.User, recipeHash string, recipe ai.Recipe, shoppingListHash string, saved bool) error {
	var response bytes.Buffer
	if isSingleRecipeAction(r) {
		if err := templates.Recipe.ExecuteTemplate(&response, "recipe_save_action", newRecipeSaveActionView(recipe, shoppingListHash, saved)); err != nil {
			return fmt.Errorf("render recipe save action: %w", err)
		}
		return sendRecipeSelectionResponse(w, saved, response.Bytes())
	}

	// HTMX replaces the recipe card and updates the shopping list section out of band.
	if err := writeShoppingRecipeCard(&response, recipe, shoppingRecipeInput{
		Saved:              saved,
		Dismissed:          !saved,
		ShoppingListHash:   shoppingListHash,
		WineRecommendation: s.wineRecommendationForCard(ctx, recipeHash),
		HasImage:           s.recipeImageExistsForCard(ctx, recipeHash),
		ServerSignedIn:     true,
	}); err != nil {
		return fmt.Errorf("render shopping recipe card: %w", err)
	}

	params, err := s.ParamsFromCache(ctx, shoppingListHash)
	if err != nil {
		return fmt.Errorf("load shopping list parameters: %w", err)
	}
	view, err := s.shoppingListViewForRequest(r, shoppingListViewInput{params: params, hash: shoppingListHash, currentUser: currentUser})
	if err != nil {
		return err
	}
	if err := templates.ShoppingList.ExecuteTemplate(&response, "shopping_finalize_controls_response", view); err != nil {
		return fmt.Errorf("render shopping finalize controls: %w", err)
	}
	return sendRecipeSelectionResponse(w, saved, response.Bytes())
}

func sendRecipeSelectionResponse(w http.ResponseWriter, saved bool, body []byte) error {
	httpx.SetHTMLContentType(w)
	if saved {
		w.Header().Set("HX-Trigger", `{"careme:saved-recipes-changed":{},"careme:recipe-saved":{}}`)
	}
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("write recipe selection response: %w", err)
	}
	return nil
}

func (s *server) wineRecommendationForCard(ctx context.Context, recipeHash string) *ai.WineSelection {
	wineRecommendation, err := s.wineFromCache(ctx, recipeHash)
	if err != nil {
		if !errors.Is(err, cache.ErrNotFound) {
			slog.ErrorContext(ctx, "failed to load cached wine recommendation for recipe card render", "recipe_hash", recipeHash, "error", err)
		}
		return nil
	}
	return wineRecommendation
}

func (s *server) recipeImageExistsForCard(ctx context.Context, recipeHash string) bool {
	exists, err := s.images.Exists(ctx, recipeHash)
	if err != nil {
		slog.ErrorContext(ctx, "failed to check cached recipe image for recipe card render", "recipe_hash", recipeHash, "error", err)
		return false
	}
	return exists
}

func isSingleRecipeAction(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.FormValue("source")), "recipe")
}

func userRecipe(recipe ai.Recipe) utypes.Recipe {
	return utypes.Recipe{Title: recipe.Title, Hash: recipe.ComputeHash(), CreatedAt: time.Now()}
}

func writeShoppingRecipeCard(writer io.Writer, recipe ai.Recipe, state shoppingRecipeInput) error {
	view, err := newShoppingRecipeView(recipe, state)
	if err != nil {
		return fmt.Errorf("build shopping recipe card: %w", err)
	}
	return templates.ShoppingList.ExecuteTemplate(writer, "shopping_recipe_card", view)
}
