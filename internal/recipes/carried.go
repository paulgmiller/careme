package recipes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/recipes/status"
)

type failedParent struct {
	params *generatorParams
	reason string
}

func (f *failedParent) Error() string {
	return "A meal from an earlier list failed: " + f.reason
}

type carriedMeals struct {
	slots   []status.Slot
	recipes []ai.Recipe
	plans   []ai.RecipePlan
}

// Each unfinished parent contains only its new meals. The first completed
// list already includes everything it inherited, so stop there.
func (s *server) parentMeals(ctx context.Context, p *generatorParams) (carriedMeals, error) {
	var meals carriedMeals
	excluded := make(map[string]bool)
	visited := make(map[string]bool)
	for p.ParentHash != "" {
		hash := p.ParentHash
		if visited[hash] {
			return carriedMeals{}, fmt.Errorf("cycle in menu parents at %s", hash)
		}
		visited[hash] = true

		// Use the selection at regeneration time, even if the user later edits the parent.
		for _, recipe := range slices.Concat(p.Saved, p.Dismissed) {
			excluded[recipe.ComputeHash()] = true
			if recipe.PlanHash != "" {
				excluded[recipe.PlanHash] = true
			}
		}

		list, err := s.listWithPlanFromCache(ctx, hash)
		if err == nil {
			// Finalized lists can reorder or omit meals from the plan.
			plans := make(map[string]ai.RecipePlan)
			for _, plan := range list.Plan.Plans {
				plans[plan.ComputeHash()] = plan
			}
			for _, recipe := range list.Recipes {
				if excluded[recipe.ComputeHash()] || excluded[recipe.PlanHash] {
					continue
				}
				meals.recipes = append(meals.recipes, recipe)
				if plan, ok := plans[recipe.PlanHash]; ok {
					meals.plans = append(meals.plans, plan)
				}
			}
			return meals, nil
		}
		if !errors.Is(err, cache.ErrNotFound) {
			return carriedMeals{}, err
		}
		p, err = s.ParamsFromCache(ctx, hash)
		if err != nil {
			return carriedMeals{}, err
		}
		progress, err := s.generationStatuses.Load(ctx, hash)
		if err != nil {
			return carriedMeals{}, err
		}
		if len(progress.Slots) == 0 {
			return carriedMeals{}, fmt.Errorf("parent shopping list %s has no recipe slots", hash)
		}
		for _, slot := range progress.Slots {
			if excluded[slot.RecipeHash] || excluded[slot.Plan.ComputeHash()] {
				continue
			}
			if !slot.Reviewed && progress.Failed != "" {
				return carriedMeals{}, &failedParent{params: p, reason: progress.Failed}
			}
			meals.slots = append(meals.slots, slot)
			meals.plans = append(meals.plans, slot.Plan)
		}
	}
	return meals, nil
}

// Replacement work runs immediately. Only publication waits for the kept meals.
func (s *server) finishKept(ctx context.Context, p *generatorParams, list *ai.ShoppingList) error {
	for {
		kept, err := s.parentMeals(ctx, p)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(kept.slots, func(slot status.Slot) bool { return !slot.Reviewed }) {
			var recipes []ai.Recipe
			for _, slot := range kept.slots {
				recipe, err := s.SingleFromCache(ctx, slot.RecipeHash)
				if err != nil {
					return fmt.Errorf("load carried recipe: %w", err)
				}
				// The content cache can contain the same recipe from a different plan.
				recipe.PlanHash = slot.Plan.ComputeHash()
				recipes = append(recipes, *recipe)
			}
			recipes = append(recipes, kept.recipes...)
			list.Recipes = slices.Insert(list.Recipes, len(list.Recipes)-len(p.Saved), recipes...)
			list.Plan.Plans = append(list.Plan.Plans, kept.plans...)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
