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

// Each unfinished parent contains only its new meals. The first completed
// list already includes everything it inherited, so stop there.
func (s *server) parentSlots(ctx context.Context, p *generatorParams, retryFailed bool) ([]status.Slot, error) {
	var slots []status.Slot
	excluded := make(map[string]bool)
	visited := make(map[string]bool)
	for p.ParentHash != "" {
		hash := p.ParentHash
		if visited[hash] {
			return nil, fmt.Errorf("cycle in menu parents at %s", hash)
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
			if list.Plan == nil {
				return nil, fmt.Errorf("shopping list %s has no menu plan", hash)
			}
			return append(slots, completedSlots(list, excluded)...), nil
		}
		if !errors.Is(err, cache.ErrNotFound) {
			return nil, err
		}
		p, err = s.ParamsFromCache(ctx, hash)
		if err != nil {
			return nil, err
		}
		progress, err := s.generationStatuses.Load(ctx, hash)
		if err != nil {
			return nil, err
		}
		if len(progress.Slots) == 0 {
			// A retry clears the status before it republishes the saved plan.
			plan, err := s.menuPlanFromCache(ctx, hash)
			if err != nil {
				return nil, err
			}
			for _, meal := range plan.Plans {
				progress.Slots = append(progress.Slots, status.Slot{Plan: meal})
			}
		}
		for _, slot := range progress.Slots {
			if excluded[slot.RecipeHash] || excluded[slot.Plan.ComputeHash()] {
				continue
			}
			if !slot.Reviewed && progress.Failed != "" {
				if !retryFailed {
					return nil, fmt.Errorf("carried meal from %s failed: %s", hash, progress.Failed)
				}
				if err := s.kickgeneration(ctx, p, guestUser.ID); err != nil {
					return nil, err
				}
				break // One retry restarts all slots in this parent.
			}
			slots = append(slots, slot)
		}
	}
	return slots, nil
}

// Finalized lists can be reordered or contain only part of the plan.
func completedSlots(list *ai.ShoppingList, excluded map[string]bool) []status.Slot {
	plans := make(map[string]ai.RecipePlan)
	for _, plan := range list.Plan.Plans {
		plans[plan.ComputeHash()] = plan
	}
	var slots []status.Slot
	for _, recipe := range list.Recipes {
		hash := recipe.ComputeHash()
		if excluded[hash] || excluded[recipe.PlanHash] {
			continue
		}
		slots = append(slots, status.Slot{Plan: plans[recipe.PlanHash], RecipeHash: hash, Reviewed: true})
	}
	return slots
}

// Replacement work runs immediately. Only publication waits for the kept meals.
func (s *server) finishKept(ctx context.Context, p *generatorParams, list *ai.ShoppingList) error {
	for {
		slots, err := s.parentSlots(ctx, p, false)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(slots, func(slot status.Slot) bool { return !slot.Reviewed }) {
			for _, slot := range slots {
				recipe, err := s.SingleFromCache(ctx, slot.RecipeHash)
				if err != nil {
					return fmt.Errorf("load carried recipe: %w", err)
				}
				// The content cache can contain the same recipe from a different plan.
				if slot.Plan.ComputeHash() != (ai.RecipePlan{}).ComputeHash() {
					recipe.PlanHash = slot.Plan.ComputeHash()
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
