package grading

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"careme/internal/ai"
	"careme/internal/cache"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type blockedGradeReads struct {
	cache.Cache
	release chan struct{}
}

func (c blockedGradeReads) Get(context.Context, string) (io.ReadCloser, error) {
	<-c.release
	return io.NopCloser(strings.NewReader("{}")), nil
}

func TestGradeCacheSharesCapacityAcrossReadsAndWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := blockedGradeReads{Cache: cache.NewInMemoryCache(), release: make(chan struct{})}
		s := newStore(c)
		readErrors := make(chan error, maxConcurrentGradeCacheOps)
		for range maxConcurrentGradeCacheOps {
			go func() {
				_, err := s.load(t.Context(), "grade")
				readErrors <- err
			}()
		}
		synctest.Wait()

		ctx, cancel := context.WithCancel(t.Context())
		writeErr := make(chan error, 1)
		go func() { writeErr <- s.save(ctx, "new-grade", &ai.InputIngredient{}) }()
		synctest.Wait()
		assert.Empty(t, writeErr)
		cancel()
		err := <-writeErr
		close(c.release)
		require.ErrorIs(t, err, context.Canceled)
		exists, err := c.Exists(t.Context(), "new-grade")
		require.NoError(t, err)
		assert.False(t, exists)

		for range maxConcurrentGradeCacheOps {
			require.NoError(t, <-readErrors)
		}
		require.NoError(t, s.save(t.Context(), "new-grade", &ai.InputIngredient{}))
	})
}

func TestStoreSaveLoadUsesPrefixedKey(t *testing.T) {
	tmpDir := t.TempDir()
	store := newStore(cache.NewFileCache(tmpDir))
	key := cacheKey("ingredient-hash")
	ingredient := &ai.InputIngredient{
		ProductID:   "ingredient-123",
		Description: "Asparagus",
		Grade: &ai.IngredientGrade{
			Score:  8,
			Reason: "Fresh produce with broad recipe use.",
		},
		Embedding: ai.IngredientEmbedding([]float64{1, 0}),
	}

	require.NoError(t, store.save(t.Context(), key, ingredient))
	_, err := os.Stat(filepath.Join(tmpDir, cachePrefix, "ingredient-hash"))
	require.NoError(t, err)

	got, err := store.load(t.Context(), key)
	require.NoError(t, err)
	require.NotNil(t, got.Grade)
	assert.Nil(t, got.Embedding)
	assert.NotNil(t, ingredient.Embedding)
	assert.Equal(t, ingredient.Grade.Score, got.Grade.Score)
	assert.Equal(t, ingredient.Grade.Reason, got.Grade.Reason)
	assert.Equal(t, ingredient.Description, got.Description)
}
