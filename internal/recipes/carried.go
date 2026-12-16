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

// Each unfinished parent contains only its new meals. The first completed
// list already includes everything it inherited, so stop there.
func (s *server) parentMeals(ctx context.Context, p *generatorParams) ([]ai.Recipe, []status.Slot, error) {
	var recipes []ai.Recipe
	var slots []status.Slot
	excluded := make(map[string]bool)
	visited := make(map[string]bool)
	for p.ParentHash != "" {
		hash := p.ParentHash
		if visited[hash] {
			return nil, nil, fmt.Errorf("cycle in menu parents at %s", hash)
		}
		visited[hash] = true

		// Use the selection at regeneration time, even if the user later edits the parent.
		for _, recipe := range slices.Concat(p.Saved, p.Dismissed) {
			excluded[recipe.ComputeHash()] = true
			if recipe.PlanHash != "" {
				excluded[recipe.PlanHash] = true
			}
		}

		list, err := s.FromCache(ctx, hash)
		if err == nil {
			for _, recipe := range list.Recipes {
				if excluded[recipe.ComputeHash()] || excluded[recipe.PlanHash] {
					continue
				}
				recipes = append(recipes, recipe)
			}
			return recipes, slots, nil
		}
		if !errors.Is(err, cache.ErrNotFound) {
			return nil, nil, err
		}
		p, err = s.ParamsFromCache(ctx, hash)
		if err != nil {
			return nil, nil, err
		}
		progress, err := s.generationStatuses.Load(ctx, hash)
		if err != nil {
			return nil, nil, err
		}
		if len(progress.Slots) == 0 {
			return nil, nil, fmt.Errorf("parent shopping list %s has no recipe slots", hash)
		}
		for _, slot := range progress.Slots {
			if excluded[slot.RecipeHash] || excluded[slot.Plan.ComputeHash()] {
				continue
			}
			if !slot.Reviewed && progress.Failed != "" {
				return nil, nil, &failedParent{params: p, reason: progress.Failed}
			}
			slots = append(slots, slot)
		}
	}
	return recipes, slots, nil
}

// Replacement work runs immediately. Only publication waits for the kept meals.
func (s *server) finishKept(ctx context.Context, p *generatorParams, list *ai.ShoppingList) error {
	for {
		completed, slots, err := s.parentMeals(ctx, p)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(slots, func(slot status.Slot) bool { return !slot.Reviewed }) {
			var recipes []ai.Recipe
			for _, slot := range slots {
				recipe, err := s.SingleFromCache(ctx, slot.RecipeHash)
				if err != nil {
					return fmt.Errorf("load carried recipe: %w", err)
				}
				// The content cache can contain the same recipe from a different plan.
				recipe.PlanHash = slot.Plan.ComputeHash()
				list.Plan.Plans = append(list.Plan.Plans, slot.Plan)
				recipes = append(recipes, *recipe)
			}
			recipes = append(recipes, completed...)
			list.Recipes = slices.Insert(list.Recipes, len(list.Recipes)-len(p.Saved), recipes...)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
