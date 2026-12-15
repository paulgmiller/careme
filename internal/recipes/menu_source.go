package recipes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/recipes/status"
)

var errInvalidMealSlot = errors.New("invalid meal slot")

type menuSourceStore interface {
	ParamsFromCache(context.Context, string) (*generatorParams, error)
	FromCache(context.Context, string) (*ai.ShoppingList, error)
	menuPlanFromCache(context.Context, string) (*ai.MenuPlan, error)
	SingleFromCache(context.Context, string) (*ai.Recipe, error)
}

type progressReader interface {
	Load(context.Context, string) (status.Status, error)
}

// A snapshot used while serving a request. Slot indexes stay stable as drafts finish.
type menuSource struct {
	Params   *generatorParams
	Menu     ai.MenuPlan
	Recipes  []*ai.Recipe
	Reviewed []bool
	kept     []int
}

func sourceMenu(ctx context.Context, store menuSourceStore, statuses progressReader, hash string) (*menuSource, error) {
	p, err := store.ParamsFromCache(ctx, hash)
	if err != nil {
		return nil, err
	}
	s := &menuSource{Params: p}
	list, err := store.FromCache(ctx, hash)
	if err == nil {
		if list.Plan != nil {
			s.Menu = *list.Plan
			s.Menu.Plans = slices.Clone(list.Plan.Plans)
			// Finalization can reorder the recipes relative to the original plan.
			if len(p.Saved) == len(list.Recipes) {
				s.Menu.Plans = nil
			}
		}
		for i := range list.Recipes {
			s.addRecipe(&list.Recipes[i])
		}
		return s, nil
	}
	if !errors.Is(err, cache.ErrNotFound) {
		return nil, err
	}
	menu, err := store.menuPlanFromCache(ctx, hash)
	if errors.Is(err, cache.ErrNotFound) {
		return nil, errPendingPlanUnavailable
	}
	if err != nil {
		return nil, err
	}
	s.Menu = *menu
	progress, err := statuses.Load(ctx, hash)
	if err != nil {
		return nil, err
	}
	s.Recipes = make([]*ai.Recipe, len(menu.Plans))
	s.Reviewed = make([]bool, len(menu.Plans))
	if len(progress.Slots) > len(menu.Plans) {
		return nil, fmt.Errorf("parent progress exceeds menu length")
	}
	for i, slot := range progress.Slots {
		if slot.RecipeHash != "" {
			s.Recipes[i], err = store.SingleFromCache(ctx, slot.RecipeHash)
			if err != nil {
				return nil, err
			}
			s.Reviewed[i] = slot.Reviewed
		}
	}
	for i := range p.Saved {
		s.addRecipe(&p.Saved[i])
	}
	return s, nil
}

func (s *menuSource) addRecipe(r *ai.Recipe) {
	if len(s.Recipes) >= len(s.Menu.Plans) {
		s.Menu.Plans = append(s.Menu.Plans, ai.RecipePlan{Cuisine: r.Title, DishFormat: r.Description, Category: r.PlanCategory})
	}
	s.Recipes = append(s.Recipes, r)
	s.Reviewed = append(s.Reviewed, true)
}

func (g *generatorService) regenerateMenu(ctx context.Context, p *generatorParams, ingredients []ai.InputIngredient) (*ai.ShoppingList, error) {
	instructions := regenerateInstructions(p)
	previous := p.previousMenuPlanResponse()
	count := max(len(p.Dismissed), 1)
	var source *menuSource
	var err error
	if p.ParentHash != "" {
		source, err = sourceMenu(ctx, g.saver, g.statusWriter, p.ParentHash)
		if err != nil {
			return nil, fmt.Errorf("load parent menu: %w", err)
		}
		previous = source.Menu.ResponseRef()
		// TODO: Let the planner decide how many meals to add when none were dismissed.
		count = max(len(p.DismissedSlots), 1)
		instructions = append(instructions, p.Directive)
		if previous.ID == "" {
			if source.Params.Directive != p.Directive {
				instructions = append(instructions, source.Params.Directive)
			}
			instructions = append(instructions, source.Params.Instructions)
		}
		for _, slot := range p.DismissedSlots {
			if slot < 0 || slot >= len(source.Recipes) {
				return nil, errInvalidMealSlot
			}
		}
		for slot, recipe := range source.Recipes {
			var meal string
			if recipe != nil {
				meal = recipe.Title
			} else {
				details, _ := json.Marshal(source.Menu.Plans[slot])
				meal = string(details)
			}
			if slices.Contains(p.DismissedSlots, slot) {
				instructions = append(instructions, passedOn(meal))
			} else {
				source.kept = append(source.kept, slot)
				instructions = append(instructions, "Keeping this meal; avoid repeating it: "+meal)
			}
		}
		if len(p.DismissedSlots) == 0 {
			instructions = append(instructions, "Suggest an additional meal for the menu.")
		}
	}
	var menu *ai.MenuPlan
	if source != nil && previous.ID == "" {
		menu, err = g.aiClient.CreateMenuPlan(ctx, p.Location, ingredients, instructions, p.Date, p.LastRecipes, count)
	} else {
		menu, err = g.replacementMenuPlan(ctx, previous, instructions, count)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to plan recipe replacements: %w", err)
	}
	if source != nil {
		if menu == nil || len(menu.Plans) == 0 || menu.ResponseID == "" {
			return nil, fmt.Errorf("planner returned an incomplete menu")
		}
		plans := make([]ai.RecipePlan, 0, len(source.kept)+len(menu.Plans))
		for _, slot := range source.kept {
			plans = append(plans, source.Menu.Plans[slot])
		}
		menu.Plans = append(plans, menu.Plans...)
	}
	return g.generatePlannedRecipes(ctx, p, menu, inputIngredientMap(ingredients), source)
}

// A nil recipe means the parent failed before reviewing this slot.
func (g *generatorService) parentRecipe(ctx context.Context, s *menuSource, hash string, index int) (*ai.Recipe, error) {
	if s.Reviewed[index] {
		return s.Recipes[index], nil
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		progress, err := g.statusWriter.Load(ctx, hash)
		if err != nil {
			return nil, fmt.Errorf("read parent menu progress: %w", err)
		}
		if index < len(progress.Slots) && progress.Slots[index].Reviewed {
			return g.saver.SingleFromCache(ctx, progress.Slots[index].RecipeHash)
		}
		if progress.Failed != "" {
			return nil, nil
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
