package recipes

import (
	"context"
	"fmt"
	"sync"

	"careme/internal/ai"
)

// Each worker owns one index. A fork can reuse a reviewed recipe while the
// replacement worker prepares the new meal.
func (g *generatorService) generatePlannedRecipes(ctx context.Context, p *generatorParams, proposed *ai.MenuPlan, ingredients map[string]ai.InputIngredient, source *menuSource) (*ai.ShoppingList, error) {
	hash := p.Hash()
	menu, err := g.saver.saveMenuPlan(ctx, hash, proposed)
	if err != nil {
		return nil, fmt.Errorf("save menu plan: %w", err)
	}
	if err := g.statusWriter.Plan(ctx, hash, menu.Plans); err != nil {
		return nil, fmt.Errorf("publish meal plan: %w", err)
	}
	g.writeStatus(ctx, hash, menu.String())

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	recipes := make([]ai.Recipe, len(menu.Plans))
	var workers sync.WaitGroup
	for i, plan := range menu.Plans {
		workers.Go(func() {
			var recipe *ai.Recipe
			var err error
			response := menu.ResponseRef()
			if source != nil && i < len(source.kept) {
				recipe, err = g.parentRecipe(ctx, source, p.ParentHash, source.kept[i])
				if original := source.Menu.ResponseRef(); original.ID != "" {
					response = original
				}
			}
			if err == nil && recipe == nil {
				recipe, err = g.generateMeal(ctx, p, i, plan, response, ingredients)
			}
			if err == nil {
				err = g.statusWriter.RecipeReady(ctx, hash, i, recipe.ComputeHash())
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
	return &ai.ShoppingList{Plan: menu, Recipes: append(recipes, p.Saved...)}, nil
}

func (g *generatorService) generateMeal(ctx context.Context, p *generatorParams, index int, plan ai.RecipePlan, response ai.ResponseRef, ingredients map[string]ai.InputIngredient) (*ai.Recipe, error) {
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
