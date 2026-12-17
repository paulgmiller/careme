package recipes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"careme/internal/ai"
	"careme/internal/cache"
)

const recipeSelectionCachePrefix = "hidden_meals/"

// Only hidden meals are stored. All other meals are included by default.
type recipeSelection map[string]bool

func mealID(recipe ai.Recipe) string {
	if recipe.PlanHash != "" {
		return recipe.PlanHash
	}
	// Lists created before generation IDs still support Hide.
	return recipe.ComputeHash()
}

func recipeSelectionKey(userID, originHash string) string {
	return fmt.Sprintf("%s%s/%s", recipeSelectionCachePrefix, strings.TrimSpace(userID), strings.TrimSpace(originHash))
}

func (rio recipeio) loadRecipeSelection(ctx context.Context, userID, originHash string) (recipeSelection, error) {
	reader, err := rio.Cache.Get(ctx, recipeSelectionKey(userID, originHash))
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			return recipeSelection{}, nil
		}
		return recipeSelection{}, err
	}
	defer func() {
		_ = reader.Close()
	}()

	var selection recipeSelection
	if err := json.NewDecoder(reader).Decode(&selection); err != nil {
		return recipeSelection{}, fmt.Errorf("failed to decode recipe selection: %w", err)
	}
	return selection, nil
}

func (rio recipeio) saveRecipeSelection(ctx context.Context, userID, originHash string, selection recipeSelection) error {
	body, err := json.Marshal(selection)
	if err != nil {
		return fmt.Errorf("failed to marshal recipe selection: %w", err)
	}
	// good place for etags :)
	if err := rio.Cache.Put(ctx, recipeSelectionKey(userID, originHash), string(body), cache.Unconditional()); err != nil {
		return fmt.Errorf("failed to save recipe selection: %w", err)
	}
	return nil
}
