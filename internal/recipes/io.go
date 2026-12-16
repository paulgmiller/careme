package recipes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/recipes/feedback"
	"careme/internal/recipes/status"

	"github.com/samber/lo"
)

const (
	recipeCachePrefix       = "recipe/"
	menuPlanCachePrefix     = "menuplan/"
	ShoppingListCachePrefix = "shoppinglist/"
	ingredientsCachePrefix  = "ingredients/"
	paramsCachePrefix       = "params/"
)

type recipeio struct {
	Cache               cache.Cache
	feedback.FeedbackIO // should this be pulled out?
}

func IO(c cache.Cache) recipeio {
	return recipeio{
		Cache:      c,
		FeedbackIO: feedback.NewIO(c),
	}
}

// Workers for the same generation hash must use the same menu order.
func (rio recipeio) saveMenuPlan(ctx context.Context, hash string, plan *ai.MenuPlan) (*ai.MenuPlan, error) {
	body, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	err = rio.Cache.Put(ctx, menuPlanCachePrefix+hash, string(body), cache.IfNoneMatch())
	if errors.Is(err, cache.ErrAlreadyExists) {
		return rio.menuPlanFromCache(ctx, hash)
	}
	if err != nil {
		return nil, err
	}
	return plan, nil
}

func (rio recipeio) menuPlanFromCache(ctx context.Context, hash string) (*ai.MenuPlan, error) {
	reader, err := rio.Cache.Get(ctx, menuPlanCachePrefix+hash)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	var menu ai.MenuPlan
	if err := json.NewDecoder(reader).Decode(&menu); err != nil {
		return nil, fmt.Errorf("decode menu plan for %s: %w", hash, err)
	}
	return &menu, nil
}

func (rio recipeio) recipeForGeneration(ctx context.Context, id string, kept []ai.RecipePlan, retry bool) (*ai.Recipe, error) {
	inherited := slices.ContainsFunc(kept, func(meal ai.RecipePlan) bool { return meal.GenerationID == id })
	if !inherited && !retry {
		return nil, nil
	}
	hash, err := status.NewStore(rio.Cache).ReuseRecipe(ctx, id, inherited, retry)
	if err != nil || hash == "" {
		return nil, err
	}
	recipe, err := rio.SingleFromCache(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("load reviewed meal %s: %w", id, err)
	}
	recipe.PlanHash = id
	return recipe, nil
}

func (rio recipeio) SingleFromCache(ctx context.Context, hash string) (*ai.Recipe, error) {
	recipe, err := rio.Cache.Get(ctx, recipeCachePrefix+hash)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := recipe.Close(); err != nil {
			slog.ErrorContext(ctx, "failed to close cached recipe", "hash", hash, "error", err)
		}
	}()

	var singleRecipe ai.Recipe
	err = json.NewDecoder(recipe).Decode(&singleRecipe)
	if err != nil {
		return nil, err
	}
	return &singleRecipe, nil
}

func (rio recipeio) FromCache(ctx context.Context, hash string) (*ai.ShoppingList, error) {
	primaryKey := ShoppingListCachePrefix + hash
	shoppinglist, err := rio.Cache.Get(ctx, primaryKey)
	if err != nil {
		return nil, fmt.Errorf("error getting shopping list for hash %s: %w", hash, err)
	}
	defer func() {
		if err := shoppinglist.Close(); err != nil {
			slog.ErrorContext(ctx, "failed to close cached shopping list", "hash", hash, "error", err)
		}
	}()

	var list ai.ShoppingList
	err = json.NewDecoder(shoppinglist).Decode(&list)
	if err != nil {
		slog.ErrorContext(ctx, "failed to read cached recipe for hash", "hash", hash, "error", err)
		return nil, err
	}

	slog.InfoContext(ctx, "serving shared shoppingList by hash", "hash", hash)
	return &list, nil
}

func (rio recipeio) ParamsFromCache(ctx context.Context, hash string) (*generatorParams, error) {
	primaryKey := paramsCachePrefix + hash
	// have to convert legacy hashes because each recipe stored an origin hash and we didn't rewrite them
	paramsReader, err := rio.Cache.Get(ctx, primaryKey)
	if err != nil {
		return nil, fmt.Errorf("error getting params for hash %s: %w", hash, err)
	}
	defer func() {
		if err := paramsReader.Close(); err != nil {
			slog.ErrorContext(ctx, "failed to close params reader", "hash", hash, "error", err)
		}
	}()

	var params generatorParams
	if err := json.NewDecoder(paramsReader).Decode(&params); err != nil {
		return nil, fmt.Errorf("failed to decode params: %w", err)
	}
	return &params, nil
}

func (rio recipeio) IngredientsFromCache(ctx context.Context, hash string) ([]ai.InputIngredient, error) {
	primaryKey := ingredientsCachePrefix + hash
	ingredientBlob, err := rio.Cache.Get(ctx, primaryKey)
	if err != nil {
		return nil, fmt.Errorf("error getting ingredients for hash %s: %w", hash, err)
	}
	defer func() {
		if err := ingredientBlob.Close(); err != nil {
			slog.ErrorContext(ctx, "failed to close cached ingredients reader", "hash", hash, "error", err)
		}
	}()

	var ingredients []ai.InputIngredient
	if err := json.NewDecoder(ingredientBlob).Decode(&ingredients); err != nil {
		return nil, err
	}
	return ingredients, nil
}

func (rio recipeio) SaveIngredients(ctx context.Context, hash string, ingredients []ai.InputIngredient) error {
	ingredientsJSON, err := json.Marshal(ingredients)
	if err != nil {
		return err
	}
	return rio.Cache.Put(ctx, ingredientsCachePrefix+hash, string(ingredientsJSON), cache.Unconditional())
}

func (rio recipeio) saveRecipe(ctx context.Context, r ai.Recipe) error {
	// Save each recipe separately by its hash (could skip ones that are saved?)
	hash := r.ComputeHash()
	recipeJSON := lo.Must(json.Marshal(r))
	if err := rio.Cache.Put(ctx, recipeCachePrefix+hash, string(recipeJSON), cache.IfNoneMatch()); err != nil {
		if errors.Is(err, cache.ErrAlreadyExists) {
			return nil
		}
		slog.ErrorContext(ctx, "failed to cache individual recipe", "recipe", r.Title, "error", err)
		return err
	}
	slog.InfoContext(ctx, "stored recipe", "title", r.Title, "hash", hash)
	return nil
}

var ErrAlreadyExists = errors.New("already exists")

func (rio recipeio) SaveParams(ctx context.Context, p *generatorParams) error {
	paramsJSON := lo.Must(json.Marshal(p))
	if err := rio.Cache.Put(ctx, paramsCachePrefix+p.Hash(), string(paramsJSON), cache.IfNoneMatch()); err != nil {
		if errors.Is(err, cache.ErrAlreadyExists) {
			return ErrAlreadyExists
		}
		slog.ErrorContext(ctx, "failed to cache params", "location", p.String(), "error", err)
		return err
	}
	return nil
}

func (rio recipeio) ParamsExist(ctx context.Context, p *generatorParams) (bool, error) {
	return rio.Cache.Exists(ctx, paramsCachePrefix+p.Hash())
}

// SaveShoppingList keeps the first completed result for a request hash.
// Later publishers receive cache.ErrAlreadyExists; edits and finalization use new hashes.
func (rio recipeio) SaveShoppingList(ctx context.Context, shoppingList *ai.ShoppingList, hash string) error {
	// we could actually nuke out the rest of recipes and lazily load but not yet. Storage is cheap?
	shoppingJSON := lo.Must(json.Marshal(shoppingList))
	if err := rio.Cache.Put(ctx, ShoppingListCachePrefix+hash, string(shoppingJSON), cache.IfNoneMatch()); err != nil {
		if errors.Is(err, cache.ErrAlreadyExists) {
			slog.InfoContext(ctx, "shopping list already exists; keeping first completed result", "hash", hash)
			return err
		}
		slog.ErrorContext(ctx, "failed to cache shopping list document", "hash", hash, "error", err)
		return err
	}

	return nil
}
