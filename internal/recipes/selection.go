package recipes

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"

	"github.com/samber/lo"
)

const recipeSelectionCachePrefix = "recipe_selection/"

// A plan slot has a stable identity before its reviewed recipe has a hash.
func recipePlanHash(generation string, index int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%d", generation, index)))
	return "plan-" + base64.RawURLEncoding.EncodeToString(sum[:])
}

type recipeSelection struct {
	SavedHashes     []string  `json:"saved_hashes,omitempty"`
	DismissedHashes []string  `json:"dismissed_hashes,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (s *recipeSelection) markSaved(recipeHash string) {
	hash := strings.TrimSpace(recipeHash)
	if hash == "" {
		return
	}
	s.SavedHashes = lo.Uniq(append(s.SavedHashes, hash))
	s.DismissedHashes = lo.Filter(s.DismissedHashes, func(v string, _ int) bool { return v != hash })
}

func (s *recipeSelection) empty() bool {
	return len(s.SavedHashes) == 0 && len(s.DismissedHashes) == 0
}

func (s *recipeSelection) markDismissed(recipeHash string) {
	hash := strings.TrimSpace(recipeHash)
	if hash == "" {
		return
	}
	s.DismissedHashes = lo.Uniq(append(s.DismissedHashes, hash))
	s.SavedHashes = lo.Filter(s.SavedHashes, func(v string, _ int) bool { return v != hash })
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

	var stored struct {
		recipeSelection
		LegacySlots []int `json:"hidden_slots"`
	}
	if err := json.NewDecoder(reader).Decode(&stored); err != nil {
		return recipeSelection{}, fmt.Errorf("failed to decode recipe selection: %w", err)
	}
	for _, index := range stored.LegacySlots {
		stored.markDismissed(recipePlanHash(originHash, index))
	}
	return stored.recipeSelection, nil
}

func (rio recipeio) saveRecipeSelection(ctx context.Context, userID, originHash string, selection recipeSelection) error {
	selection.UpdatedAt = time.Now()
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

func selectionFromSaved(saved []ai.Recipe) recipeSelection {
	var selection recipeSelection
	for _, s := range saved {
		selection.markSaved(s.ComputeHash())
	}
	return selection
}

func (selection recipeSelection) override(new recipeSelection) recipeSelection {
	for _, hash := range new.SavedHashes {
		selection.markSaved(hash)
	}
	for _, hash := range new.DismissedHashes {
		selection.markDismissed(hash)
	}
	return selection
}

func (s recipeSelection) hasPlanDismissal() bool {
	return slices.ContainsFunc(s.DismissedHashes, func(hash string) bool { return strings.HasPrefix(hash, "plan-") })
}

func (s *recipeSelection) resolvePlanHashes(generation string, recipes []ai.Recipe) {
	for index, recipe := range recipes {
		s.resolvePlanHash(generation, index, recipe.ComputeHash())
	}
}

// Replace a pending dismissal once the corresponding recipe hash is known.
func (s *recipeSelection) resolvePlanHash(generation string, index int, hash string) {
	if len(s.DismissedHashes) == 0 {
		return
	}
	planHash := recipePlanHash(generation, index)
	if s.isDismissed(planHash) {
		s.DismissedHashes = slices.DeleteFunc(s.DismissedHashes, func(v string) bool { return v == planHash })
		if !s.isSaved(hash) {
			s.markDismissed(hash)
		}
	}
}

func (selection recipeSelection) isSaved(hash string) bool {
	return slices.Contains(selection.SavedHashes, hash)
}

func (selection recipeSelection) isDismissed(hash string) bool {
	return slices.Contains(selection.DismissedHashes, hash)
}
