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

	"github.com/google/uuid"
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

	currentList, pending, err := s.listForRegeneration(ctx, hash)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to prepare regeneration", "hash", hash)
		return
	}
	p, err := s.paramsForAction(ctx, hash, currentUser.ID, instructions, currentList, pending)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to prepare regeneration", "step", "start recipe regeneration", "hash", hash)
		return
	}
	if currentUser.ID != guestUser.ID && (len(p.Saved) > 0 || len(p.Dismissed) > 0) {
		recordMenuHistory(currentUser, p)
		if err := s.storage.Update(currentUser); err != nil {
			httpx.InternalError(ctx, w, err, "failed to record menu history", "hash", hash)
			return
		}
	}
	AugmentParamsFromUser(ctx, *currentUser, s.FeedbackIO, p)
	newHash := p.Hash()

	if err := s.SaveParams(ctx, p); err != nil && !errors.Is(err, ErrAlreadyExists) {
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

func recordMenuHistory(user *utypes.User, p *generatorParams) {
	for _, recipe := range p.Saved {
		user.RecordRecipe(userRecipe(recipe), true)
	}
	for _, recipe := range p.Dismissed {
		user.RecordRecipe(userRecipe(recipe), false)
	}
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

	userID, ok := s.clerk.GetUserIDFromRequest(r)
	if !ok {
		redirectHTMXToSignIn(w, r, shoppingListArgs(map[string]string{queryArgHash: hash})+"#shopping-finalize-controls")
		return
	}

	currentList, err := s.FromCache(ctx, hash)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to finalize recipes", "step", "load shopping list for finalize", "hash", hash)
		return
	}
	p, err := s.paramsForAction(ctx, hash, userID, "", currentList, nil)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to finalize recipes", "step", "prepare parameters for finalize", "hash", hash)
		return
	}
	if len(p.Saved) == 0 {
		// The UI disables Build when all recipes are hidden.
		slog.ErrorContext(ctx, "finalize requested with no visible recipes", "hash", hash)
		http.Error(w, "no visible recipes", http.StatusBadRequest)
		return
	}
	// TODO: Give Build and Try again distinct cache keys when the selection is identical and the chef note is empty.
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
	user, err := s.storage.FromRequest(ctx, r, s.clerk)
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to load account for finalized shopping list", "hash", newHash)
		return
	}
	recordMenuHistory(user, p)
	if err := s.rememberShoppingList(user, newHash, p.Location); err != nil {
		httpx.InternalError(ctx, w, err, "failed to finalize recipes", "step", "remember finalized shopping list", "user_id", user.ID, "hash", newHash)
		return
	}

	redirectToHash(w, r, newHash)
}

func (s *server) mealsInProgress(ctx context.Context, hash string) (*ai.MenuPlan, []status.RecipeProgress, error) {
	plan, err := s.menuPlanFromCache(ctx, hash)
	if err != nil {
		return nil, nil, fmt.Errorf("load menu plan: %w", err)
	}
	meals, err := s.generationStatuses.Meals(ctx, plan.Plans)
	return plan, meals, err
}

// listForRegeneration uses the persisted plan while its recipes are still being written.
func (s *server) listForRegeneration(ctx context.Context, hash string) (*ai.ShoppingList, []ai.RecipePlan, error) {
	list, err := s.FromCache(ctx, hash)
	if err == nil {
		if list.Plan == nil {
			return nil, nil, fmt.Errorf("shopping list %s has no menu plan", hash)
		}
		return list, nil, nil
	}
	if !errors.Is(err, cache.ErrNotFound) {
		return nil, nil, err
	}
	base, err := s.ParamsFromCache(ctx, hash)
	if err != nil {
		return nil, nil, err
	}
	plan, meals, err := s.mealsInProgress(ctx, hash)
	if err != nil {
		return nil, nil, err
	}
	var pending []ai.RecipePlan
	list = &ai.ShoppingList{Plan: plan, Recipes: base.Saved}
	// TODO parallelize?
	for _, meal := range meals {
		if !meal.Reviewed {
			pending = append(pending, meal.Plan)
			continue
		}
		recipe, err := s.SingleFromCache(ctx, meal.RecipeHash)
		if err != nil {
			return nil, nil, err
		}
		list.Recipes = append(list.Recipes, *recipe)
	}
	return list, pending, nil
}

// Resolve the current menu in display order, including any unfinished dismissals.
func (io recipeio) paramsForAction(ctx context.Context, hash, userID, instructions string, currentList *ai.ShoppingList, pending []ai.RecipePlan) (*generatorParams, error) {
	baseParams, err := io.ParamsFromCache(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("failed to load recipe parameters: %w", err)
	}

	unresolvedDismissals, err := io.loadHiddenMeals(ctx, userID, hash)
	if err != nil {
		return nil, fmt.Errorf("failed to load hidden meals: %w", err)
	}

	params := *baseParams
	params.Instructions = instructions
	params.PriorSavedHashes = lo.Map(baseParams.Saved, func(r ai.Recipe, _ int) string { return r.ComputeHash() })
	if currentList.Plan != nil {
		for _, id := range currentList.Plan.RetiredGenerationIDs {
			delete(unresolvedDismissals, id)
		}
		params.PreviousMenuPlanResponseID = currentList.Plan.ResponseID
		params.PreviousMenuPlanPromptCacheKey = currentList.Plan.PromptCacheKey
	}
	params.Saved = nil
	params.Dismissed = nil
	params.Pending = nil

	// Prefer the finished recipe, even if the user hid it while it was still
	// cooking. This way the chef gets the final recipe title.
	for _, recipe := range currentList.Recipes {
		if unresolvedDismissals[recipe.GenerationID] {
			params.Dismissed = append(params.Dismissed, recipe)
			// The plan uses the same generation ID. Skip its preview below.
			delete(unresolvedDismissals, recipe.GenerationID)
		} else {
			params.Saved = append(params.Saved, recipe)
		}
	}

	// A draft is still pending until review finishes. Only hidden meals need
	// a preview for the chef. The others keep their original workers.
	for _, plan := range pending {
		if unresolvedDismissals[plan.GenerationID] {
			params.Dismissed = append(params.Dismissed, *plannedRecipe(plan))
			delete(unresolvedDismissals, plan.GenerationID)
		} else {
			params.Pending = append(params.Pending, plan)
		}
	}
	if len(unresolvedDismissals) > 0 {
		ids := slices.Sorted(maps.Keys(unresolvedDismissals))
		return nil, fmt.Errorf("cannot resolve hidden meals for shopping list %q: %s", hash, strings.Join(ids, ", "))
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
	if progress.Failed != "" {
		if isShoppingPoll(r) {
			w.Header().Set("HX-Redirect", "/recipes?"+r.URL.RawQuery)
			w.WriteHeader(http.StatusOK)
			return
		}
		retryURL := url.URL{Path: "/recipes/" + url.PathEscape(hash) + "/retry"}
		renderGenerationRetry(ctx, w, r, retryURL.String(), progress.Failed)
		return
	}
	plan, meals, err := s.mealsInProgress(ctx, hash)
	if plan == nil && errors.Is(err, cache.ErrNotFound) {
		// Carried meals are already cooking while the chef plans replacements.
		meals, err = s.generationStatuses.Meals(ctx, p.Pending)
	}
	if err != nil {
		httpx.InternalError(ctx, w, err, "failed to load recipe progress")
		return
	}
	list := ai.ShoppingList{Plan: plan, Recipes: p.Saved}
	finished := make(map[string]ai.Recipe, len(meals))
	// TODO parallize
	for _, meal := range meals {
		if meal.RecipeHash == "" {
			continue
		}
		recipe, err := s.SingleFromCache(ctx, meal.RecipeHash)
		if err != nil {
			httpx.InternalError(ctx, w, err, "failed to load ready recipe")
			return
		}
		finished[meal.RecipeHash] = *recipe
	}
	currentUser, err := s.storage.FromRequest(ctx, r, s.clerk)
	if err != nil && !errors.Is(err, auth.ErrNoSession) {
		httpx.InternalError(ctx, w, err, "unable to load account")
		return
	}

	s.renderShoppingList(w, r, p, &list, currentUser, shoppingProgress{
		StatusMessage: progress.Message,
		Meals:         meals,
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
	// The shopping list page is mutated in-place via HTMX (Hide/Restore).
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
	s.showRecipes(w, r, hashParam, currentUser)
}

func (s *server) showRecipes(w http.ResponseWriter, r *http.Request, hashParam string, currentUser *utypes.User) {
	ctx := r.Context()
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
	if input.currentUser != nil {
		hiddenIDs, err := s.loadHiddenMeals(ctx, input.currentUser.ID, input.hash)
		if err != nil {
			return shoppingListPageView{}, fmt.Errorf("load hidden meals: %w", err)
		}
		input.hiddenIDs = hiddenIDs
	}
	if len(input.hiddenIDs) == 0 {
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

	// A first start from a campaign link may have no interactive status.
	save := s.saveMenuPlan
	progress, err := s.generationStatuses.Load(ctx, hash)
	if err != nil && !errors.Is(err, cache.ErrNotFound) {
		httpx.InternalError(ctx, w, err, "failed to load generation status for retry", "hash", hash)
		return
	}
	if err == nil {
		if progress.Failed == "" {
			redirectToHash(w, r, hash, QueryArgHelp)
			return
		}
		save = s.replaceMenuPlan
	}
	if err := s.startGeneration(ctx, p, userID, save); err != nil {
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

func (s *server) appendPending(ctx context.Context, hash string, plan *ai.MenuPlan, pending []ai.RecipePlan) error {
	// Check after planning so we catch failures while the chef was working.
	meals, err := s.generationStatuses.Meals(ctx, pending)
	if err != nil {
		return fmt.Errorf("load carried meals: %w", err)
	}
	var restarted []ai.RecipePlan
	for _, meal := range meals {
		carried := meal.Plan
		if meal.Error != "" {
			// The user can hide a carried meal before the new menu is published.
			plan.RetiredGenerationIDs = append(plan.RetiredGenerationIDs, carried.GenerationID)
			carried.GenerationID = uuid.NewString()
			restarted = append(restarted, carried)
		}
		plan.Plans = append(plan.Plans, carried)
	}
	if len(restarted) > 0 {
		if err := s.generationStatuses.Plan(ctx, hash, restarted); err != nil {
			return fmt.Errorf("initialize restarted meals: %w", err)
		}
	}
	return nil
}

func (s *server) generateShoppingList(ctx context.Context, p *generatorParams, save savePlan) (*ai.ShoppingList, error) {
	list, err := s.generator.generateRecipes(ctx, p, func(ctx context.Context, hash string, plan *ai.MenuPlan) (*ai.MenuPlan, error) {
		if err := s.appendPending(ctx, hash, plan, p.Pending); err != nil {
			return nil, err
		}
		return save(ctx, hash, plan)
	})
	if err != nil || len(p.Pending) == 0 {
		return list, err
	}
	plansToReuse := lo.Filter(list.Plan.Plans, func(plan ai.RecipePlan, _ int) bool { return contains(p.Pending, plan.GenerationID) })
	recipes, err := parallelism.MapWithErrors(plansToReuse, func(plan ai.RecipePlan) (*ai.Recipe, error) {
		hash, err := s.generationStatuses.WaitOnGeneration(ctx, plan.GenerationID)
		if err != nil {
			return nil, err
		}
		return s.SingleFromCache(ctx, hash)
	})
	if err != nil {
		return nil, fmt.Errorf("finish pending meals: %w", err)
	}
	list.Recipes = append(list.Recipes, lo.FromSlicePtr(recipes)...)
	return list, nil
}

func (s *server) kickgeneration(ctx context.Context, p *generatorParams, userID string) error {
	return s.startGeneration(ctx, p, userID, s.saveMenuPlan)
}

func (s *server) startGeneration(ctx context.Context, p *generatorParams, userID string, save savePlan) error {
	hash := p.Hash()
	if err := s.generationStatuses.Start(ctx, hash, status.InitialMessage); err != nil {
		return fmt.Errorf("start generation status %w", err)
	}
	ctx = context.WithoutCancel(ctx)
	s.wg.Go(func() {
		slog.InfoContext(ctx, "generating cached recipes", "params", p.String(), "hash", hash)
		shoppingList, err := s.generateShoppingList(ctx, p, save)
		if err != nil {
			slog.ErrorContext(ctx, "generate error", "error", err)
			if statusErr := s.generationStatuses.Fail(ctx, hash, err); statusErr != nil {
				slog.ErrorContext(ctx, "failed to record recipe generation failure", "hash", hash, "error", statusErr)
			}
			return
		}

		if err := s.SaveShoppingList(ctx, shoppingList, hash); err != nil && !errors.Is(err, cache.ErrAlreadyExists) {
			slog.ErrorContext(ctx, "save error", "error", err)
			if statusErr := s.generationStatuses.Fail(ctx, hash, err); statusErr != nil {
				slog.ErrorContext(ctx, "failed to record shopping list save failure", "hash", hash, "error", statusErr)
			}
			return
		}
		if err := s.recordShoppingListForUser(userID, hash, p.Location); err != nil {
			slog.ErrorContext(ctx, "failed to remember generated shopping list", "user_id", userID, "hash", hash, "error", err)
			if statusErr := s.generationStatuses.Fail(ctx, hash, err); statusErr != nil {
				slog.ErrorContext(ctx, "failed to record shopping list history failure", "hash", hash, "error", statusErr)
			}
			return
		}
	})
	return nil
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
	return s.rememberShoppingList(currentUser, hash, location)
}

func (s *server) rememberShoppingList(currentUser *utypes.User, hash string, location *locations.Location) error {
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
