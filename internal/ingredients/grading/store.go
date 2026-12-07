package grading

import (
	"context"
	"encoding/json"
	"fmt"

	"careme/internal/ai"
	"careme/internal/cache"
)

const cachePrefix = "ingredient_grades/"

// A store's staples can trigger hundreds of concurrent grade lookups and writes.
const maxConcurrentGradeCacheOps = 16

func cacheKey(ingredientHash string) string {
	return cachePrefix + ingredientHash
}

type store struct {
	cache cache.Cache
	slots chan struct{}
}

func newStore(c cache.Cache) store {
	if c == nil {
		panic("cache must not be nil")
	}
	return store{cache: c, slots: make(chan struct{}, maxConcurrentGradeCacheOps)}
}

func (s store) acquire(ctx context.Context) error {
	select {
	case s.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s store) load(ctx context.Context, key string) (*ai.InputIngredient, error) {
	if err := s.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { <-s.slots }()
	reader, err := s.cache.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = reader.Close()
	}()

	var ingredient ai.InputIngredient
	if err := json.NewDecoder(reader).Decode(&ingredient); err != nil {
		return nil, err
	}
	return &ingredient, nil
}

func (s store) save(ctx context.Context, key string, ingredient *ai.InputIngredient) error {
	if ingredient == nil {
		return fmt.Errorf("graded ingredient is required")
	}
	snapshot := *ingredient
	snapshot.Embedding = nil
	body, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-s.slots }()
	return s.cache.Put(ctx, key, string(body), cache.Unconditional())
}
