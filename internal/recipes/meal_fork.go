package recipes

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"careme/internal/ai"
	"careme/internal/recipes/status"
)

// Recipes is indexed in the same order as Menu.Plans. A nil retained
// recipe belongs to a parent worker that may still be generating it.
type mealFork struct {
	Selection  recipeSelection `json:"selection,omitzero"`
	ParentHash string          `json:"parent_hash"`
	Index      int             `json:"index"`
	Note       string          `json:"note,omitempty"`
	Menu       ai.MenuPlan     `json:"menu"`
	Recipes    []*ai.Recipe    `json:"recipes"`
}

func forkParams(parent *generatorParams, parentHash string, index int, note string, menu ai.MenuPlan, recipes []*ai.Recipe) (*generatorParams, error) {
	if index < 0 || index >= len(recipes) {
		return nil, status.ErrInvalidSlot
	}
	if len(menu.Plans) > len(recipes) {
		return nil, fmt.Errorf("parent has more planned meals than recipes")
	}
	menu.Plans = slices.Clone(menu.Plans)
	for i := len(menu.Plans); i < len(recipes); i++ {
		if recipes[i] == nil {
			return nil, fmt.Errorf("missing original plan for meal %d", i)
		}
		menu.Plans = append(menu.Plans, ai.RecipePlan{Cuisine: recipes[i].Title, DishFormat: recipes[i].Description})
	}
	fork := *parent
	fork.Fork = &mealFork{ParentHash: parentHash, Index: index, Note: strings.TrimSpace(note), Menu: menu, Recipes: recipes}
	fork.Saved = nil
	fork.Dismissed = nil
	fork.RetryOf = ""
	return &fork, nil
}

func (g *generatorService) generateFork(ctx context.Context, p *generatorParams, ingredients []ai.InputIngredient) (*ai.ShoppingList, error) {
	f := p.Fork
	current, _ := json.Marshal(f.Menu.Plans)
	target, _ := json.Marshal(f.Menu.Plans[f.Index])
	instructions := []string{
		p.Directive, p.Instructions,
		"Current menu: " + string(current),
		"Replace this meal: " + string(target),
		"Return one different meal, keeping the other meals and the original dietary and ingredient constraints.",
	}
	if r := f.Recipes[f.Index]; r != nil {
		instructions = append(instructions, "The meal being replaced was "+r.Title+".")
	}
	if f.Note != "" {
		instructions = append(instructions, "Chef note for this replacement only: "+f.Note)
	}
	var replacement *ai.MenuPlan
	var err error
	if previous := f.Menu.ResponseRef(); previous.ID != "" {
		replacement, err = g.aiClient.RegenerateMenuPlan(ctx, instructions, previous, 1)
	} else {
		replacement, err = g.aiClient.CreateMenuPlan(ctx, p.Location, ingredients, instructions, p.Date, p.LastRecipes, 1)
	}
	if err != nil {
		return nil, fmt.Errorf("plan replacement meal: %w", err)
	}
	if replacement == nil || len(replacement.Plans) != 1 || replacement.ResponseID == "" {
		return nil, fmt.Errorf("plan replacement meal: expected one meal and a response ID")
	}
	menu := *replacement
	menu.Plans = slices.Clone(f.Menu.Plans)
	idea := replacement.Plans[0]
	if f.Note != "" && !slices.Contains(idea.RecipeInstructions, f.Note) {
		idea.RecipeInstructions = append(slices.Clone(idea.RecipeInstructions), f.Note)
	}
	menu.Plans[f.Index] = idea
	if err := g.statusWriter.Plan(ctx, p.Hash(), menu); err != nil {
		return nil, fmt.Errorf("publish replacement menu: %w", err)
	}
	recipes, err := g.generatePlannedRecipes(ctx, p, &menu, inputIngredientMap(ingredients))
	if err != nil {
		return nil, err
	}
	return &ai.ShoppingList{Plan: &menu, Recipes: recipes}, nil
}

// A nil result means the parent failed before reviewing this slot.
func (g *generatorService) parentRecipe(ctx context.Context, f *mealFork, index int) (*ai.Recipe, error) {
	if r := f.Recipes[index]; r != nil {
		return r, nil
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		progress, err := g.statusWriter.Load(ctx, f.ParentHash)
		if err != nil {
			return nil, fmt.Errorf("read parent menu progress: %w", err)
		}
		if index >= len(progress.Slots) {
			return nil, fmt.Errorf("missing parent meal %d", index)
		}
		slot := progress.Slots[index]
		if slot.Reviewed {
			recipe, err := g.saver.SingleFromCache(ctx, slot.RecipeHash)
			if err != nil {
				return nil, fmt.Errorf("load reviewed parent meal: %w", err)
			}
			return recipe, nil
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
