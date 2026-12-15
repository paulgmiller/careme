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

// Completed lists may contain a subset of the plan, in any order.
type sourceMeals struct {
	byHash map[string]status.Slot
	failed string
}

func (s *server) sourceProgress(ctx context.Context, hash string) (sourceMeals, error) {
	meals := sourceMeals{byHash: make(map[string]status.Slot)}
	list, err := s.FromCache(ctx, hash)
	if err == nil {
		plans := map[string]ai.RecipePlan{}
		if list.Plan != nil {
			for _, p := range list.Plan.Plans {
				plans[p.ComputeHash()] = p
			}
		}
		for _, recipe := range list.Recipes {
			key := recipe.PlanHash
			if key == "" {
				key = recipe.ComputeHash()
			}
			meals.byHash[key] = status.Slot{Plan: plans[key], RecipeHash: recipe.ComputeHash(), Reviewed: true}
		}
		return meals, nil
	}
	if !errors.Is(err, cache.ErrNotFound) {
		return meals, err
	}
	progress, err := s.generationStatuses.Load(ctx, hash)
	if err != nil {
		return meals, err
	}
	meals.failed = progress.Failed
	for _, slot := range progress.Slots {
		meals.byHash[slot.Plan.ComputeHash()] = slot
	}
	if len(progress.Slots) == 0 {
		// A retry clears status while the persisted plan stays in place.
		plan, err := s.menuPlanFromCache(ctx, hash)
		if err != nil {
			return meals, err
		}
		for _, p := range plan.Plans {
			meals.byHash[p.ComputeHash()] = status.Slot{Plan: p}
		}
	}
	return meals, nil
}

// Each source is an original recipe worker, even after several regenerations.
// Read its progress once per list so all its cards reflect the same poll.
func (s *server) keptSlots(ctx context.Context, kept []mealSource) ([]status.Slot, error) {
	sources := map[string]sourceMeals{}
	slots := make([]status.Slot, len(kept))
	for i, meal := range kept {
		progress, ok := sources[meal.Hash]
		if !ok {
			var err error
			progress, err = s.sourceProgress(ctx, meal.Hash)
			if err != nil {
				return nil, err
			}
			sources[meal.Hash] = progress
		}
		slot, ok := progress.byHash[meal.PlanHash]
		if !ok {
			return nil, fmt.Errorf("missing meal %s from %s", meal.PlanHash, meal.Hash)
		}
		slots[i] = slot
		if !slots[i].Reviewed && progress.failed != "" {
			return nil, fmt.Errorf("carried meal failed: %s", progress.failed)
		}
	}
	return slots, nil
}

// Replacement work runs immediately. Only publication waits for the kept meals.
func (s *server) finishKept(ctx context.Context, p *generatorParams, list *ai.ShoppingList) error {
	for {
		slots, err := s.keptSlots(ctx, p.Kept)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(slots, func(slot status.Slot) bool { return !slot.Reviewed }) {
			for i, slot := range slots {
				recipe, err := s.SingleFromCache(ctx, slot.RecipeHash)
				if err != nil {
					return fmt.Errorf("load carried recipe: %w", err)
				}
				if p.Kept[i].PlanHash != slot.RecipeHash {
					recipe.PlanHash = p.Kept[i].PlanHash
					list.Plan.Plans = append(list.Plan.Plans, slot.Plan)
				}
				list.Recipes = slices.Insert(list.Recipes, len(list.Recipes)-len(p.Saved), *recipe)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Retry failed source jobs without adding another copy to the viewer's history.
func (s *server) retryKept(ctx context.Context, kept []mealSource) error {
	for _, meal := range kept {
		progress, err := s.sourceProgress(ctx, meal.Hash)
		if err != nil {
			return err
		}
		if progress.failed == "" || progress.byHash[meal.PlanHash].Reviewed {
			continue
		}
		original, err := s.ParamsFromCache(ctx, meal.Hash)
		if err != nil {
			return err
		}
		if err := s.kickgeneration(ctx, original, guestUser.ID); err != nil {
			return err
		}
	}
	return nil
}
