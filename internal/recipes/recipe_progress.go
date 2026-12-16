package recipes

import (
	"context"
	"fmt"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/recipes/status"
)

type recipeReader interface {
	SingleFromCache(context.Context, string) (*ai.Recipe, error)
}

type recipeProgress struct {
	*status.Store
	recipes recipeReader
}

func NewRecipeProgress(c cache.Cache) *recipeProgress {
	return &recipeProgress{Store: status.NewStore(c), recipes: IO(c)}
}

func (p *recipeProgress) recipeForGeneration(ctx context.Context, id string) (*ai.Recipe, error) {
	hash, err := p.WaitOnGeneration(ctx, id)
	if err != nil {
		return nil, err
	}
	recipe, err := p.recipes.SingleFromCache(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("load reviewed meal %s: %w", id, err)
	}
	// Identical recipes share the first cached copy, even across generations.
	recipe.PlanHash = id
	return recipe, nil
}
