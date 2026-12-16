package recipes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/guest"
	"careme/internal/httpx"
	"careme/internal/ingredients/cachekey"
	"careme/internal/locations"
	"careme/internal/parallelism"
	"careme/internal/recipes/feedback"
	"careme/internal/recipes/status"
	"careme/internal/routing"
	"careme/internal/templates"
	utypes "careme/internal/users/types"

	"github.com/samber/lo"
)

func (s *server) registerShoppingListRoutes(mux routing.Registrar) {
	mux.HandleFunc("GET /recipes", s.handleRecipes)
	mux.HandleFunc("POST /recipes", s.handleGenerate)
	mux.HandleFunc("POST /recipes/{hash}/retry", s.handleRetryGeneration)
	mux.HandleFunc("POST /recipes/{hash}/regenerate", s.handleRegenerate)
	mux.HandleFunc("POST /recipes/{hash}/finalize", s.handleFinalize)
}

func (s *server) handleRegenerate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	hash := strings.TrimSpace(r.PathValue("hash"))
	if hash == "" {
		http.Error(w, "missing recipe hash", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	instructions := strings.TrimSpace(r.FormValue(queryArgInstructions))

	currentUser, err := s.storage.FromRequest(ctx, r, s.clerk)
	if err != nil {
		if errors.Is(err, auth.ErrNoSession) {
			// Guests cannot hide meals.
			if instructions == "" {
				http.Error(w, "add a chef note to try again", http.StatusBadRequest)
				return
			}
			if !guest.UseShoppingList(w, r) {
				redirectToAccountRequired(
					w,
					r,
					auth.AccountRequiredGenerationLimit,
					shoppingListArgs(map[string]string{
						queryArgHash:         hash,
						queryArgInstructions: instructions,
					}),
				)
				return
			}
			currentUser = guestUser
		} else {
			httpx.InternalError(ctx, w, err, "unable to load account")
			return
		}
	}

	currentList, err := s.listForRegeneration(ctx, hash)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to prepare regeneration", "hash", hash)
		return
	}
	p, err := s.paramsForAction(ctx, hash, currentUser.ID, instructions, currentList)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to prepare regeneration", "step", "start recipe regeneration", "hash", hash)
		return
	}
	if instructions == "" && len(p.Dismissed) == 0 {
		http.Error(w, "hide a meal or add a chef note to try again", http.StatusBadRequest)
		return
	}
	p.ParentHash = hash
	AugmentParamsFromUser(ctx, *currentUser, s.FeedbackIO, p)
	newHash := p.Hash()

	if err := s.SaveParams(ctx, p); err != nil {
		if errors.Is(err, ErrAlreadyExists) {
			redirectToHash(w, r, newHash)
			return
		}
		httpx.InternalError(ctx, w, err, "failed to prepare regeneration", "step", "save params for regeneration", "hash", newHash)
		return
	}
	if err := s.kickgeneration(ctx, p, currentUser.ID); err != nil {
		httpx.InternalError(ctx, w, err, "failed to start recipe regeneration", "hash", newHash)
		return
	}
	redirectToHashWithConversion(w, r, newHash, templates.RecipeGenerationConversion)
}

func shoppingListArgs(args map[string]string) string {
	values := url.Values{}
	for k, v := range args {
		if k != "" && v != "" {
			values.Set(k, v)
		}
	}
	return "/recipes?" + values.Encode()
}

func (s *server) handleFinalize(w http.ResponseWriter, r *http.Request) {
	if !httpx.IsHTMX(r) {
		http.Error(w, "htmx request required", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	hash := strings.TrimSpace(r.PathValue("hash"))
	if hash == "" {
		http.Error(w, "missing recipe hash", http.StatusBadRequest)
		return
	}

	userid, ok := s.clerk.GetUserIDFromRequest(r)
	if !ok {
		redirectHTMXToSignIn(w, r, shoppingListArgs(map[string]string{queryArgHash: hash})+"#shopping-finalize-controls")
		return
	}

	currentList, err := s.listWithPlanFromCache(ctx, hash)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to finalize recipes", "step", "load shopping list for finalize", "hash", hash)
		return
	}
	p, err := s.paramsForAction(ctx, hash, userid, "", currentList)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to finalize recipes", "step", "prepare parameters for finalize", "hash", hash)
		return
	}
	if len(p.Saved) == 0 {
		// ui does not allow this
		slog.ErrorContext(ctx, "Got zero saved recipes finalize", "hash", hash)
		http.Error(w, "no recipes selected to save", http.StatusBadRequest)
		return
	}

	newHash := p.Hash()
	if err := s.SaveParams(ctx, p); err != nil && !errors.Is(err, ErrAlreadyExists) {
		httpx.InternalError(ctx, w, err, "failed to finalize recipes", "step", "save params for finalize", "hash", newHash)
		return
	}

	err = s.finalizeShoppingPurchases(ctx, newHash)
	if err != nil {
		httpx.InternalError(ctx, w, err, "Could not build your shopping list. Try again, chef", "step", "merge finalized shopping list", "hash", newHash)
		return
	}

	shoppingList := &ai.ShoppingList{
		Recipes: p.Saved,
		Plan:    currentList.Plan,
	}
	if err := s.SaveShoppingList(ctx, shoppingList, newHash); err != nil && !errors.Is(err, cache.ErrAlreadyExists) {
		httpx.InternalError(ctx, w, err, "failed to finalize recipes", "step", "save finalized shopping list", "hash", newHash)
		return
	}
	if err := s.recordShoppingListForUser(userid, newHash, p.Location); err != nil {
		httpx.InternalError(ctx, w, err, "failed to finalize recipes", "step", "remember finalized shopping list", "user_id", userid, "hash", newHash)
		return
	}

	redirectToHash(w, r, newHash)
}

// listForRegeneration uses the persisted plan while its recipes are still being written.
func (s *server) listForRegeneration(ctx context.Context, hash string) (*ai.ShoppingList, error) {
	list, err := s.listWithPlanFromCache(ctx, hash)
	if err == nil {
		return list, nil
	}
	if !errors.Is(err, cache.ErrNotFound) {
		return nil, err
	}
	list, slots, err := s.listWithParents(ctx, hash)
	if err != nil {
		return nil, err
	}
	progress, err := s.generationStatuses.Load(ctx, hash)
	if err != nil {
		return nil, err
	}
	for _, slot := range append(progress.Slots, slots...) {
		if slot.Reviewed {
			recipe, err := s.SingleFromCache(ctx, slot.RecipeHash)
			if err != nil {
				return nil, err
			}
			list.Recipes = append(list.Recipes, *recipe)
		}
	}
	return list, nil
}

func (s *server) listWithParents(ctx context.Context, hash string) (*ai.ShoppingList, []status.Slot, error) {
	plan, err := s.menuPlanFromCache(ctx, hash)
	if err != nil {
		return nil, nil, fmt.Errorf("load menu plan: %w", err)
	}
	p, err := s.ParamsFromCache(ctx, hash)
	if err != nil {
		return nil, nil, err
	}
	recipes, slots, err := s.parentMeals(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	for _, slot := range slots {
		plan.Plans = append(plan.Plans, slot.Plan)
	}
	return &ai.ShoppingList{Plan: plan, Recipes: recipes}, slots, nil
}

// paramsForAction merges old params saved recipes with current saved/dismissed selection into new params.
func (io recipeio) paramsForAction(ctx context.Context, hash, userID, instructions string, currentList *ai.ShoppingList) (*generatorParams, error) {
	baseParams, err := io.ParamsFromCache(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("failed to load recipe parameters: %w", err)
	}

	selection, err := io.loadRecipeSelection(ctx, userID, hash)
	if err != nil {
		return nil, fmt.Errorf("failed to load recipe selection: %w", err)
	}

	params := *baseParams
	params.ParentHash = ""
	params.Instructions = instructions
	params.PriorSavedHashes = lo.Map(baseParams.Saved, func(r ai.Recipe, _ int) string { return r.ComputeHash() })
	params.PreviousMenuPlanResponseID = currentList.Plan.ResponseID
	params.PreviousMenuPlanPromptCacheKey = currentList.Plan.PromptCacheKey
	originalSelection := selectionFromSaved(baseParams.Saved)
	selection = originalSelection.override(selection)
	all := append(params.Saved, params.Dismissed...)
	all = append(all, currentList.Recipes...)
	localRecipes := lo.SliceToMap(all,
		func(r ai.Recipe) (string, *ai.Recipe) {
			return r.ComputeHash(), &r
		})

	params.Saved = make([]ai.Recipe, 0, len(selection.SavedHashes))
	for _, hash := range selection.SavedHashes {
		r, found := localRecipes[hash]
		if !found {
			slog.ErrorContext(ctx, "missing hash while creating new params", "hash", hash)
			return nil, fmt.Errorf("missing hash while creating new params %s", hash)
		}
		params.Saved = append(params.Saved, *r)

	}
	// A meal hidden before review stays keyed by its plan even after it finishes.
	for _, recipe := range currentList.Recipes {
		if recipe.PlanHash != "" {
			localRecipes[recipe.PlanHash] = &recipe
		}
	}
	for _, plan := range currentList.Plan.Plans {
		localRecipes[plan.ComputeHash()] = plannedRecipe(plan)
	}
	params.Dismissed = make([]ai.Recipe, 0, len(selection.DismissedHashes))
	for _, dismissedHash := range selection.DismissedHashes {
		recipe, found := localRecipes[dismissedHash]
		if !found {
			slog.ErrorContext(ctx, "unknown dismissal while creating new params", "dismissed_hash", dismissedHash, "shopping_list_hash", hash)
			return nil, fmt.Errorf("cannot resolve dismissed hash %q for shopping list %q", dismissedHash, hash)
		}
		params.Dismissed = append(params.Dismissed, *recipe)
	}

	return &params, nil
}

const (
	queryArgHash         = "h"
	queryArgConversion   = "conversion"
	queryArgInstructions = "instructions"
	// QueryArgHelp carries campaign-specific shopping list help text through redirects.
	QueryArgHelp = "help"
)

// notFound renders the shopping list while recipes are still being generated.
func (s *server) notFound(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	hash := r.URL.Query().Get(queryArgHash)
	p, err := s.ParamsFromCache(ctx, hash)
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			// Random or expired hashes can reach this public endpoint without indicating an app bug.
			slog.InfoContext(ctx, "failed to load params for hash", "hash", hash, "error", err)
			http.Error(w, "shoppinglist not found", http.StatusNotFound)
			return
		}
		httpx.InternalError(ctx, w, err, "failed to load recipe parameters", "step", "load params", "hash", hash)
		return
	}
	progress, err := s.generationStatuses.Load(ctx, hash)
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			progress.Failed = "Recipe generation did not start."
		} else {
			slog.ErrorContext(ctx, "failed to load generation progress", "hash", hash, "error", err)
			// A failed poll leaves existing cards intact; the next poll retries.
			if isShoppingPoll(r) {
				http.Error(w, "Unable to check progress. Please try again.", http.StatusServiceUnavailable)
				return
			}
		}
	}
	list := ai.ShoppingList{Recipes: p.Saved}
	if progress.Failed == "" && len(progress.Slots) > 0 {
		recipes, slots, err := s.parentMeals(ctx, p)
		if failed, ok := errors.AsType[*failedParent](err); ok {
			progress.Failed = failed.Error()
		} else if err != nil {
			httpx.InternalError(ctx, w, err, "failed to load carried meals")
			return
		}
		progress.Slots = append(progress.Slots, slots...)
		list.Recipes = append(recipes, p.Saved...)
	}
	if progress.Failed != "" {
		if isShoppingPoll(r) {
			w.Header().Set("HX-Redirect", r.URL.RequestURI())
			w.WriteHeader(http.StatusOK)
			return
		}
		retryURL := url.URL{Path: "/recipes/" + url.PathEscape(hash) + "/retry"}
		renderGenerationRetry(ctx, w, r, retryURL.String(), progress.Failed)
		return
	}
	finished := make(map[string]ai.Recipe, len(progress.Slots))
	// TODO parallize
	for _, slot := range progress.Slots {
		if slot.RecipeHash == "" {
			continue
		}
		recipe, err := s.SingleFromCache(ctx, slot.RecipeHash)
		if err != nil {
			httpx.InternalError(ctx, w, err, "failed to load ready recipe")
			return
		}
		finished[slot.RecipeHash] = *recipe
	}
	currentUser, err := s.storage.FromRequest(ctx, r, s.clerk)
	if err != nil && !errors.Is(err, auth.ErrNoSession) {
		httpx.InternalError(ctx, w, err, "unable to load account")
		return
	}

	s.renderShoppingList(w, r, p, &list, currentUser, shoppingProgress{
		StatusMessage: progress.Message,
		Slots:         progress.Slots,
		Finished:      finished,
		Generating:    true,
		Fragment:      isShoppingPoll(r),
	})
}

func isShoppingPoll(r *http.Request) bool {
	return httpx.IsHTMX(r) && r.Header.Get("HX-Target") == "shopping-content"
}

var guestUser = &utypes.User{ID: "00000000", Email: []string{"guest@careme.cooking"}}

func (s *server) handleRecipes(w http.ResponseWriter, r *http.Request) {
	// The shopping list page is mutated in-place via HTMX (save/dismiss/wine picks).
	// We disable browser/intermediary caching so Back/Forward revalidation fetches the
	// latest server-rendered state instead of restoring a stale DOM snapshot.
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	hashParam := strings.TrimSpace(r.URL.Query().Get(queryArgHash))
	if hashParam == "" {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "use POST to generate recipes", http.StatusMethodNotAllowed)
		return
	}

	ctx := r.Context()

	currentUser, err := s.storage.FromRequest(ctx, r, s.clerk)
	if err != nil && !errors.Is(err, auth.ErrNoSession) {
		httpx.InternalError(ctx, w, err, "unable to load account", "step", "get user for recipe redirect")
		return
	}
	// TODO(pm): Revisit route shape for hash-based recipe lists. `h` is a derived key from
	// query params, so `/recipes?h=...` is defensible; decide later if we also want a
	// canonical path form like `/recipes/{h}` or just a redirect alias.
	if normalizedHash, ok := legacyHashToCurrent(hashParam, legacyRecipeHashSeed); ok {
		slog.InfoContext(ctx, "redirecting legacy hash to canonical hash", "legacy_hash", hashParam, "hash", normalizedHash)
		redirectToHash(w, r, normalizedHash, QueryArgHelp)
		return
	}
	slist, err := s.FromCache(ctx, hashParam) // ideally should memory cache this so lots of reloads don't constantly go out to azure
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			s.notFound(ctx, w, r)
			return
		}
		httpx.InternalError(ctx, w, err, "invalid recipe", "step", "load recipe list for hash", "hash", hashParam)
		return
	}

	p, err := s.ParamsFromCache(ctx, hashParam)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to load recipe parameters", "step", "load params for hash", "hash", hashParam)
		return
	}

	// The generation spinner polls this handler into #spin-page-work. Once the
	// recipes are ready, replace the spinner document with a real page load rather
	// than nesting the complete shopping-list document inside that element. The
	// latter leaves the spinner body's overflow-hidden class in place and prevents
	// the completed page from scrolling on mobile browsers.
	if httpx.IsHTMX(r) && strings.EqualFold(strings.TrimSpace(r.Header.Get("HX-Target")), "spin-page-work") {
		w.Header().Set("HX-Redirect", httpx.RequestPath(r))
		w.WriteHeader(http.StatusOK)
		return
	}

	s.renderShoppingList(w, r, p, slist, currentUser, shoppingProgress{Fragment: isShoppingPoll(r)})
}

func (s *server) renderShoppingList(w http.ResponseWriter, r *http.Request, p *generatorParams, slist *ai.ShoppingList, currentUser *utypes.User, progress shoppingProgress) {
	ctx := r.Context()
	hashParam := r.URL.Query().Get(queryArgHash)
	finishedRecipes := make(map[string]ai.Recipe, len(slist.Recipes)+len(progress.Finished))
	maps.Copy(finishedRecipes, progress.Finished)
	for _, recipe := range slist.Recipes {
		finishedRecipes[recipe.ComputeHash()] = recipe
	}
	wines := parallelism.NewSafeMap[string, *ai.WineSelection](len(slist.Recipes))
	images := parallelism.NewSafeMap[string, bool](len(slist.Recipes))
	var recipeWG sync.WaitGroup
	for recipeHash := range finishedRecipes {
		recipeWG.Go(func() {
			wineRecommendation, wineErr := s.wineFromCache(ctx, recipeHash)
			if wineErr != nil {
				if !errors.Is(wineErr, cache.ErrNotFound) {
					slog.ErrorContext(ctx, "failed to load cached wine recommendation for shopping list render", "recipe_hash", recipeHash, "error", wineErr)
				}
				return
			}
			wines.Set(recipeHash, wineRecommendation)
		})
		recipeWG.Go(func() {
			hasImage := s.recipeImageExistsForCard(ctx, recipeHash)
			images.Set(recipeHash, hasImage)
		})

	}
	recipeWG.Wait()

	help := r.URL.Query().Get(QueryArgHelp)
	instructions := strings.TrimSpace(r.URL.Query().Get(queryArgInstructions))
	view, err := s.shoppingListViewForRequest(r, shoppingListViewInput{
		params:               p,
		list:                 *slist,
		wineRecommendations:  wines.Clone(),
		recipeImages:         images.Clone(),
		currentUser:          currentUser,
		hash:                 hashParam,
		helpMessage:          help,
		pendingInstructions:  instructions,
		progress:             progress,
		useTodaysIngredients: shoppingListIsOlderThanFreshIngredientsWindow(ctx, p),
	})
	if err != nil {
		httpx.InternalError(ctx, w, err, "Unable to load shopping list", "step", "prepare shopping list view")
		return
	}
	templateName := "shoppinglist.html"
	if progress.Fragment {
		templateName = "shopping_content"
	}
	renderHTML(ctx, w, templates.ShoppingList, templateName, view)
}

// Purchases belong to the saved recipes in the hashed parameters. A viewer's
// selection can diverge while the original snapshot is still valid for others.
func (s *server) shoppingListViewForRequest(r *http.Request, input shoppingListViewInput) (shoppingListPageView, error) {
	ctx := r.Context()
	base := selectionFromSaved(input.params.Saved)
	input.selection = base
	if input.currentUser != nil {
		overrides, err := s.loadRecipeSelection(ctx, input.currentUser.ID, input.hash)
		if err != nil {
			return shoppingListPageView{}, fmt.Errorf("load recipe selection: %w", err)
		}
		input.selection = base.override(overrides)
	}
	if slices.Equal(base.SavedHashes, input.selection.SavedHashes) {
		purchases, err := s.cachedShoppingPurchases(ctx, input.hash)
		if err != nil && !errors.Is(err, cache.ErrNotFound) {
			return shoppingListPageView{}, fmt.Errorf("load shopping purchases: %w", err)
		}
		input.purchases = purchases
	}
	view, err := newShoppingListPageView(ctx, input)
	if err == nil && view.Finalized && view.ServerSignedIn {
		err = s.populateOrderView(r, &view)
	}
	return view, err
}

func generationReturnTo(r *http.Request, p *generatorParams) string {
	target, ok := httpx.LocalReferrer(r)
	if !ok {
		// Browser privacy settings can omit Referer. Without a local page to
		// restore, send the shopper home after sign-in.
		slog.ErrorContext(r.Context(), "no local referrer for recipe generation, returning home", "location_id", p.Location.ID)
		return "/"
	}

	// The referrer identifies the page, but the submitted store and latest
	// Chef notes are in the POST body. Carry them into the return GET.
	query := target.Query()
	query.Set("location", p.Location.ID)
	if p.Instructions != "" {
		query.Set("chef_notes", p.Instructions)
		target.Fragment = "chef-notes-" + p.Location.ID
	} else {
		// If the shopper cleared a restored note, the referrer still has the old text.
		query.Del("chef_notes")
	}
	target.RawQuery = query.Encode()
	return target.String()
}

func (s *server) handleGenerate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}

	p, err := parseGenerationForm(ctx, r, s.locServer)
	if err != nil {
		http.Error(w, fmt.Sprintf("invalid form parameters: %v", err), http.StatusBadRequest)
		return
	}
	// what do we do with this?
	// p.UserID = currentUser.ID

	currentUser, err := s.storage.FromRequest(ctx, r, s.clerk) // just for logging purposes in kickgeneration. We could do this in the generateion function instead to avoid the extra call on every not found.
	if err != nil {
		if !errors.Is(err, auth.ErrNoSession) {
			httpx.InternalError(ctx, w, err, "unable to load account", "step", "get clerk user ID")
			return
		}
		if _, cacheErr := s.FromCache(ctx, p.Hash()); cacheErr == nil {
			redirectToHash(w, r, p.Hash(), QueryArgHelp)
			return
		}
		if !guest.UseShoppingList(w, r) {
			slog.InfoContext(ctx, "blocking guest recipe generation", "user_agent", r.UserAgent())
			redirectToAccountRequired(w, r, auth.AccountRequiredGenerationLimit, generationReturnTo(r, p))
			return
		}
		// be careful. Formalize this more?
		currentUser = guestUser
	}

	s.setFavoriteStore(ctx, currentUser, p.Location)

	AugmentParamsFromUser(ctx, *currentUser, s.FeedbackIO, p)
	if err := s.SaveParams(ctx, p); err != nil {
		if errors.Is(err, ErrAlreadyExists) {
			// Another request with these content-addressed params owns the generation.
			// Redirecting lets this user poll for that shared result; only the owner
			// records it in their recent shopping lists when generation completes.
			slog.InfoContext(ctx, "params already existed redirecting", "hash", p.Hash())
			redirectToHash(w, r, p.Hash(), QueryArgHelp)
			return
		}
		httpx.InternalError(ctx, w, err, "internal server error", "step", "save params")
		return
	}

	hash := p.Hash()

	if err := s.kickgeneration(ctx, p, currentUser.ID); err != nil {
		httpx.InternalError(ctx, w, err, "failed to start recipe regeneration", "hash", hash)
		return
	}
	redirectToHashWithConversion(w, r, hash, templates.RecipeGenerationConversion)
}

func (s *server) handleRetryGeneration(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	hash := strings.TrimSpace(r.PathValue("hash"))

	// Retry intentionally does not require a current session: it can only reuse
	// cached parameters from a generation request that already passed the
	// signed-in or guest-generation allowance check.
	if _, err := s.FromCache(ctx, hash); err == nil {
		redirectToHash(w, r, hash, QueryArgHelp)
		return
	} else if !errors.Is(err, cache.ErrNotFound) {
		httpx.InternalError(ctx, w, err, "failed to retry recipe generation", "step", "check recipe list before retry", "hash", hash)
		return
	}

	userID, ok := s.clerk.GetUserIDFromRequest(r)
	if !ok {
		userID = guestUser.ID
	}

	p, err := s.ParamsFromCache(ctx, hash)
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			http.Error(w, "shoppinglist not found or expired", http.StatusNotFound)
			return
		}
		httpx.InternalError(ctx, w, err, "failed to retry recipe generation", "step", "load params for recipe retry", "hash", hash)
		return
	}

	_, _, err = s.parentMeals(ctx, p)
	failed, ok := errors.AsType[*failedParent](err)
	if err != nil && !ok {
		httpx.InternalError(ctx, w, err, "failed to retry carried meals")
		return
	}
	if err := s.startGeneration(ctx, p, userID, failed); err != nil {
		httpx.InternalError(ctx, w, err, "failed to start recipe regeneration", "hash", hash)
		return
	}
	redirectToHashWithConversion(w, r, hash, templates.RecipeGenerationConversion)
}

// best effort attempt to set favorite store if non is thre
func (s *server) setFavoriteStore(ctx context.Context, currentUser *utypes.User, loc *locations.Location) {
	if strings.TrimSpace(currentUser.FavoriteStore) != "" {
		return
	}
	if currentUser.ID == guestUser.ID {
		return
	}

	currentUser.FavoriteStore = strings.TrimSpace(loc.ID)
	if err := s.storage.Update(currentUser); err != nil {
		slog.ErrorContext(ctx, "failed to set favorite store from generated recipes location", "location_id", currentUser.FavoriteStore, "error", err)
		return
	}
	slog.InfoContext(ctx, "set favorite store from recipe generation", "user_id", currentUser.ID, "location_id", currentUser.FavoriteStore)
}

func AugmentParamsFromUser(ctx context.Context, user utypes.User, fio feedback.FeedbackIO, p *generatorParams) {
	augmentParamsFromUserAt(ctx, user, fio, p, time.Now())
}

func augmentParamsFromUserAt(ctx context.Context, user utypes.User, fio feedback.FeedbackIO, p *generatorParams, now time.Time) {
	cookedCandidates := lo.Filter(user.LastRecipes, func(r utypes.Recipe, _ int) bool {
		return r.CreatedAt.After(now.Add(-utypes.CookedCooldownWindow))
	})
	hashes := lo.Map(cookedCandidates, func(r utypes.Recipe, _ int) string { return r.Hash })
	cooked := fio.FeedbackByHash(ctx, hashes)
	titles := lo.FilterMap(cookedCandidates, func(r utypes.Recipe, _ int) (string, bool) {
		return r.Title, cooked[r.Hash].Cooked || r.CreatedAt.After(now.Add(-utypes.RecipeCooldownWindow))
	})
	for _, recipe := range user.DismissedRecipes {
		if recipe.CreatedAt.After(now.Add(-utypes.RecipeCooldownWindow)) {
			titles = append(titles, recipe.Title)
		}
	}
	p.LastRecipes = lo.Uniq(titles)
	p.Directive = user.Directive
}

func (s *server) kickgeneration(ctx context.Context, p *generatorParams, userID string) error {
	return s.startGeneration(ctx, p, userID, nil)
}

func (s *server) startGeneration(ctx context.Context, p *generatorParams, userID string, failed *failedParent) error {
	hash := p.Hash()
	if err := s.generationStatuses.Start(ctx, hash, status.InitialMessage); err != nil {
		return fmt.Errorf("start generation status %w", err)
	}
	ctx = context.WithoutCancel(ctx)
	s.wg.Go(func() {
		// Only an explicit retry restarts a failed parent. Finish it before the
		// new list reads its slots, which Start clears.
		if failed != nil {
			parent := failed.params
			err := s.generationStatuses.Start(ctx, parent.Hash(), status.InitialMessage)
			if err == nil {
				err = s.generateAndSave(ctx, parent, guestUser.ID)
				if err != nil {
					s.failGeneration(ctx, parent.Hash(), err)
				}
			}
			if err != nil {
				s.failGeneration(ctx, hash, fmt.Errorf("retry earlier menu: %w", err))
				return
			}
		}
		if err := s.generateAndSave(ctx, p, userID); err != nil {
			s.failGeneration(ctx, hash, err)
		}
	})
	return nil
}

func (s *server) generateAndSave(ctx context.Context, p *generatorParams, userID string) error {
	hash := p.Hash()
	slog.InfoContext(ctx, "generating cached recipes", "params", p.String(), "hash", hash)
	list, err := s.generator.GenerateRecipes(ctx, p)
	if err != nil {
		return err
	}
	if p.ParentHash != "" {
		kept, err := s.waitForKeptRecipes(ctx, p)
		if err != nil {
			return err
		}
		list.Recipes = slices.Insert(list.Recipes, len(list.Recipes)-len(p.Saved), kept...)
	}
	if err := s.SaveShoppingList(ctx, list, hash); err != nil && !errors.Is(err, cache.ErrAlreadyExists) {
		return err
	}
	return s.recordShoppingListForUser(userID, hash, p.Location)
}

func (s *server) failGeneration(ctx context.Context, hash string, err error) {
	slog.ErrorContext(ctx, "generate error", "hash", hash, "error", err)
	if statusErr := s.generationStatuses.Fail(ctx, hash, err); statusErr != nil {
		slog.ErrorContext(ctx, "failed to record recipe generation failure", "hash", hash, "error", statusErr)
	}
}

func (s *server) recordShoppingListForUser(userID, hash string, location *locations.Location) error {
	if userID == guestUser.ID {
		return nil
	}
	if strings.TrimSpace(userID) == "" {
		return fmt.Errorf("remember shopping list: user ID is required")
	}
	if location == nil {
		return fmt.Errorf("remember shopping list: location is required")
	}

	// TODO: Use storage ETags to compare-and-swap and retry this entire
	// read-modify-write operation so concurrent user updates are not lost.
	currentUser, err := s.storage.GetByID(userID)
	if err != nil {
		return fmt.Errorf("remember shopping list: %w", err)
	}
	currentUser.ShoppingLists = append(currentUser.ShoppingLists, utypes.ShoppingList{
		Hash:        hash,
		Name:        location.Name,
		CompletedAt: time.Now(),
	})
	if err := s.storage.Update(currentUser); err != nil {
		return fmt.Errorf("remember shopping list: %w", err)
	}
	return nil
}

func shoppingListIsOlderThanFreshIngredientsWindow(ctx context.Context, p *generatorParams) bool {
	today, err := locations.StoreTime(ctx, nowFn(), p.Location)
	if err != nil {
		return false
	}
	return cachekey.ForStore(p.Location.ID, today) != p.LocationHash()
}

func writeShoppingListPage(ctx context.Context, w http.ResponseWriter, input shoppingListViewInput) {
	input.useTodaysIngredients = shoppingListIsOlderThanFreshIngredientsWindow(ctx, input.params)
	name := "shoppinglist.html"
	if input.progress.Fragment {
		name = "shopping_content"
	}
	view, err := newShoppingListPageView(ctx, input)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to render HTML")
		return
	}
	renderHTML(ctx, w, templates.ShoppingList, name, view)
}
