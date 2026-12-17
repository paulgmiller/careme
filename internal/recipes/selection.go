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

const hiddenMealsCachePrefix = "hidden_meals/"

// Only hidden meals are stored. All other meals are included by default.
type hiddenMeals map[string]bool

// Recipe.PlanHash stores the generation ID from the original recipe plan.
func generationIDOrRecipeHash(recipe ai.Recipe) string {
	if recipe.PlanHash != "" {
		return recipe.PlanHash
	}
	// Lists created before generation IDs still support Hide.
	return recipe.ComputeHash()
}

func hiddenMealsKey(userID, originHash string) string {
	return fmt.Sprintf("%s%s/%s", hiddenMealsCachePrefix, strings.TrimSpace(userID), strings.TrimSpace(originHash))
}

func (rio recipeio) loadHiddenMeals(ctx context.Context, userID, originHash string) (hiddenMeals, error) {
	reader, err := rio.Cache.Get(ctx, hiddenMealsKey(userID, originHash))
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			return hiddenMeals{}, nil
		}
		return hiddenMeals{}, err
	}
	defer func() {
		_ = reader.Close()
	}()

	var hiddenIDs hiddenMeals
	if err := json.NewDecoder(reader).Decode(&hiddenIDs); err != nil {
		return hiddenMeals{}, fmt.Errorf("failed to decode hidden meals: %w", err)
	}
	return hiddenIDs, nil
}

func (rio recipeio) saveHiddenMeals(ctx context.Context, userID, originHash string, hiddenIDs hiddenMeals) error {
	body, err := json.Marshal(hiddenIDs)
	if err != nil {
		return fmt.Errorf("failed to marshal hidden meals: %w", err)
	}
	// good place for etags :)
	if err := rio.Cache.Put(ctx, hiddenMealsKey(userID, originHash), string(body), cache.Unconditional()); err != nil {
		return fmt.Errorf("failed to save hidden meals: %w", err)
	}
	return nil
}
