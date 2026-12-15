package recipes

import (
	"context"
	"fmt"
	"sync"

	"careme/internal/ai"
)

// Each worker owns one index. A fork can reuse a reviewed recipe while the
// replacement worker prepares the new meal.
func (g *generatorService) generatePlannedRecipes(ctx context.Context, p *generatorParams, menu *ai.MenuPlan, ingredients map[string]ai.InputIngredient) ([]ai.Recipe, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	recipes := make([]ai.Recipe, len(menu.Plans))
	var workers sync.WaitGroup
	for i, plan := range menu.Plans {
		workers.Go(func() {
			recipe, err := g.resolveMeal(ctx, p, i, plan, menu.ResponseRef(), ingredients)
			if err == nil {
				err = g.statusWriter.RecipeReady(ctx, p.Hash(), i, recipe.ComputeHash())
			}
			if err != nil {
				cancel(fmt.Errorf("finish meal %d: %w", i, err))
				return
			}
			recipes[i] = *recipe
		})
	}
	workers.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return recipes, nil
}

func (g *generatorService) resolveMeal(ctx context.Context, p *generatorParams, index int, plan ai.RecipePlan, response ai.ResponseRef, ingredients map[string]ai.InputIngredient) (*ai.Recipe, error) {
	if fork := p.Fork; fork != nil && index != fork.Index {
		retained, err := g.parentRecipe(ctx, fork, index)
		if err != nil || retained != nil {
			return retained, err
		}
		if original := fork.Menu.ResponseRef(); original.ID != "" {
			response = original
		}
	}
	ctx, span := tracer.Start(ctx, "recipes.generate.single")
	defer span.End()
	instructions := plan.Instructions()
	if !p.isRegeneration() {
		instructions = append([]string{p.Directive}, instructions...)
	}
	recipe, err := g.aiClient.GenerateRecipe(ctx, instructions, response)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hash := p.Hash()
	recipe.OriginHash = hash
	recipe.PlanCategory = plan.Category
	enrichIngredientsMetadata(recipe.Ingredients, ingredients)
	if err := g.saver.SaveRecipe(ctx, *recipe); err != nil {
		return nil, err
	}
	if err := g.statusWriter.RecipeDraft(ctx, hash, index, recipe.ComputeHash()); err != nil {
		return nil, fmt.Errorf("publish draft meal: %w", err)
	}
	recipe, err = g.critiqueAndMaybeRetryRecipe(ctx, hash, recipe, ingredients)
	if err != nil {
		return nil, err
	}
	if err := g.postJobs.RecipeReady(ctx, *recipe, p.Location.ID, p.Date); err != nil {
		return nil, fmt.Errorf("complete recipe %q: %w", recipe.Title, err)
	}
	return recipe, nil
}
