// Package embeddings caches ingredient vectors independently of ingredient grades.
package embeddings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/parallelism"
)

type embedder interface {
	EmbedIngredients(context.Context, []string) ([]ai.IngredientEmbedding, error)
	CacheVersion() string
}

type service struct {
	cache    cache.Cache
	embedder embedder
}

func newService(c cache.Cache, embedder embedder) *service {
	return &service{cache: c, embedder: embedder}
}

func cacheKey(version, description string) string {
	hash := sha256.Sum256([]byte(description))
	return "ingredient_embeddings/" + version + "/" + hex.EncodeToString(hash[:])
}

// embedIngredients resolves vectors from the configured embedding cache even when
// the input carries vectors: ingredient snapshots do not identify their model.
func (s *service) embedIngredients(ctx context.Context, ingredients []ai.InputIngredient) ([]ai.InputIngredient, error) {
	result := append([]ai.InputIngredient(nil), ingredients...)
	byDescription := make(map[string][]int)
	descriptions := make([]string, 0, len(result))
	for i, ingredient := range result {
		description := strings.TrimSpace(ingredient.Description)
		if description == "" {
			return nil, fmt.Errorf("ingredient %q has an empty description", ingredient.ProductID)
		}
		if _, exists := byDescription[description]; !exists {
			descriptions = append(descriptions, description)
		}
		byDescription[description] = append(byDescription[description], i)
	}
	missing := make([]string, 0, len(descriptions))
	assign := func(description string, vector ai.IngredientEmbedding) {
		for _, i := range byDescription[description] {
			result[i].Embedding = vector
		}
	}
	type lookupResult struct {
		vector  ai.IngredientEmbedding
		missing bool
	}
	version := s.embedder.CacheVersion()
	lookups, err := parallelism.MapWithErrors(descriptions, func(description string) (lookupResult, error) {
		reader, err := s.cache.Get(ctx, cacheKey(version, description))
		if errors.Is(err, cache.ErrNotFound) {
			return lookupResult{missing: true}, nil
		}
		if err != nil {
			return lookupResult{}, fmt.Errorf("load ingredient embedding %q: %w", description, err)
		}
		defer func() { _ = reader.Close() }()
		var vector ai.IngredientEmbedding
		if err := json.NewDecoder(reader).Decode(&vector); err != nil {
			return lookupResult{}, fmt.Errorf("decode ingredient embedding %q: %w", description, err)
		}
		return lookupResult{vector: vector}, nil
	})
	if err != nil {
		return nil, err
	}
	for i, lookup := range lookups {
		if lookup.missing {
			missing = append(missing, descriptions[i])
			continue
		}
		assign(descriptions[i], lookup.vector)
	}

	if len(missing) == 0 {
		return result, nil
	}
	vectors, err := s.embedder.EmbedIngredients(ctx, missing)
	if err != nil {
		return nil, fmt.Errorf("embed ingredients: %w", err)
	}
	if len(vectors) != len(missing) {
		return nil, fmt.Errorf("expected %d embeddings, got %d", len(missing), len(vectors))
	}
	var wg sync.WaitGroup
	for i, description := range missing {
		vector := vectors[i]
		assign(description, vector)
		description := description
		wg.Go(func() {
			writeCtx := context.WithoutCancel(ctx)
			body, err := json.Marshal(vector)
			if err != nil {
				slog.ErrorContext(writeCtx, "failed to encode ingredient embedding", "description", description, "error", err)
				return
			}
			if err := s.cache.Put(writeCtx, cacheKey(s.embedder.CacheVersion(), description), string(body), cache.Unconditional()); err != nil {
				slog.ErrorContext(writeCtx, "failed to cache ingredient embedding", "description", description, "error", err)
			}
		})
	}
	wg.Wait()
	return result, nil
}
