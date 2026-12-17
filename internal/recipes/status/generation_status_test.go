package status

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIDIsStableAndURLSafe(t *testing.T) {
	t.Parallel()
	id := ID("old-hash", "response/id+with=padding")

	require.Len(t, id, 22)
	assert.NotContains(t, id, "+")
	assert.NotContains(t, id, "/")
	assert.NotContains(t, id, "=")
	assert.True(t, IsValidID(id))
	assert.Equal(t, id, ID("old-hash", "response/id+with=padding"))
	assert.NotEqual(t, id, ID("other-hash", "response/id+with=padding"))

	for _, invalid := range []string{"", "not-an-id", id + "=", " " + id} {
		assert.False(t, IsValidID(invalid), invalid)
	}
}

func TestPayloadTimeout(t *testing.T) {
	t.Parallel()
	p := payload{StartedAt: time.Now().Add(-recipeGenerationTimeout - time.Minute)}
	assert.Equal(t, "Recipe generation timed out.", p.failed())
}

func TestPayloadFailed(t *testing.T) {
	t.Parallel()
	p := payload{Error: "Kaboom", StartedAt: time.Now()}
	assert.Equal(t, "Kaboom", p.failed())
	assert.Equal(t, payload{StartedAt: time.Now()}.failed(), "")
}

func TestPayloadCompletedIsNotFailedAfterTimeout(t *testing.T) {
	t.Parallel()
	p := payload{
		StartedAt: time.Now().Add(-recipeGenerationTimeout - time.Minute),
		Error:     "stale failure",
		Redirect:  "new-hash",
	}

	assert.Empty(t, p.failed())
}

func TestGenerationStatusProgressPreservesStartAndRestartClearsError(t *testing.T) {
	t.Parallel()
	statuses := NewStore(cache.NewInMemoryCache())
	startedAt := time.Date(2026, 8, 25, 12, 30, 0, 0, time.FixedZone("PDT", -7*60*60))
	statuses.now = func() time.Time { return startedAt }

	require.NoError(t, statuses.Start(t.Context(), "status-lifecycle", ""))
	require.NoError(t, statuses.Update(t.Context(), "status-lifecycle", "Gathering ingredients"))

	got, err := statuses.load(t.Context(), "status-lifecycle")
	require.NoError(t, err)
	assert.Equal(t, "Gathering ingredients", got.Message)
	assert.Equal(t, startedAt.UTC(), got.StartedAt)
	assert.Empty(t, got.Error)

	require.NoError(t, statuses.Fail(t.Context(), "status-lifecycle", errors.New("store returned 404")))
	got, err = statuses.load(t.Context(), "status-lifecycle")
	require.NoError(t, err)
	assert.Equal(t, "store returned 404", got.Error)
	assert.Equal(t, startedAt.UTC(), got.StartedAt)

	retriedAt := startedAt.Add(time.Minute)
	statuses.now = func() time.Time { return retriedAt }
	require.NoError(t, statuses.Start(t.Context(), "status-lifecycle", ""))
	got, err = statuses.load(t.Context(), "status-lifecycle")
	require.NoError(t, err)
	assert.Empty(t, got.Error)
	assert.Empty(t, got.Message)
	assert.Equal(t, retriedAt.UTC(), got.StartedAt)
}

func TestUpdateKeepsFiveRecentLines(t *testing.T) {
	t.Parallel()
	statuses := NewStore(cache.NewInMemoryCache())
	hash := "status-tail"
	require.NoError(t, statuses.Start(t.Context(), hash, ""))

	require.NoError(t, statuses.Update(t.Context(), hash, "one\ntwo\n"))
	require.NoError(t, statuses.Update(t.Context(), hash, "three\nfour\nfive"))

	got, err := statuses.Load(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, "three\nfour\nfive\none\ntwo", got.Message)

	require.NoError(t, statuses.Update(t.Context(), hash, "six\nseven"))
	got, err = statuses.Load(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, "six\nseven\nthree\nfour\nfive", got.Message)
}

func TestUpdateCapsFirstStatusAtFiveLines(t *testing.T) {
	t.Parallel()
	statuses := NewStore(cache.NewInMemoryCache())
	hash := "status-tail"
	require.NoError(t, statuses.Start(t.Context(), hash, ""))

	require.NoError(t, statuses.Update(t.Context(), hash, "one\ntwo\nthree\nfour\nfive\nsix"))

	got, err := statuses.Load(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, "one\ntwo\nthree\nfour\nfive", got.Message)
}

func TestUpdateKeepsConcurrentLines(t *testing.T) {
	t.Parallel()
	statuses := NewStore(cache.NewInMemoryCache())
	hash := "status-concurrent"
	require.NoError(t, statuses.Start(t.Context(), hash, ""))

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for _, status := range []string{"one", "two", "three"} {
		wg.Add(1)
		go func(status string) {
			defer wg.Done()
			errs <- statuses.Update(t.Context(), hash, status)
		}(status)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	got, err := statuses.Load(t.Context(), hash)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"one", "two", "three"}, strings.Split(got.Message, "\n"))
}

func TestGenerationStatusFailRecordsTerminalError(t *testing.T) {
	t.Parallel()
	statuses := NewStore(cache.NewInMemoryCache())
	require.NoError(t, statuses.Start(t.Context(), "failed", ""))

	require.NoError(t, statuses.Fail(t.Context(), "failed", errors.New("plan exploded")))

	got, err := statuses.Load(t.Context(), "failed")
	require.NoError(t, err)
	assert.Equal(t, "plan exploded", got.Failed)
	assert.Empty(t, got.Message)
}

func TestGenerationStatusTerminalStatesAreExclusive(t *testing.T) {
	t.Parallel()
	t.Run("completed generation cannot fail", func(t *testing.T) {
		statuses := NewStore(cache.NewInMemoryCache())
		require.NoError(t, statuses.Start(t.Context(), "completed", ""))
		require.NoError(t, statuses.Complete(t.Context(), "completed", "new-hash"))

		err := statuses.Fail(t.Context(), "completed", errors.New("late failure"))
		require.ErrorContains(t, err, "already completed")

		got, loadErr := statuses.Load(t.Context(), "completed")
		require.NoError(t, loadErr)
		assert.Equal(t, "new-hash", got.Redirect)
		assert.Empty(t, got.Failed)
	})

	t.Run("failed generation cannot complete", func(t *testing.T) {
		statuses := NewStore(cache.NewInMemoryCache())
		require.NoError(t, statuses.Start(t.Context(), "failed", ""))
		require.NoError(t, statuses.Fail(t.Context(), "failed", errors.New("plan exploded")))

		err := statuses.Complete(t.Context(), "failed", "new-hash")
		require.ErrorContains(t, err, "already failed")

		got, loadErr := statuses.Load(t.Context(), "failed")
		require.NoError(t, loadErr)
		assert.Empty(t, got.Redirect)
		assert.Equal(t, "plan exploded", got.Failed)
	})
}

func TestGenerationStatusCompleteRequiresHash(t *testing.T) {
	t.Parallel()
	statuses := NewStore(cache.NewInMemoryCache())
	require.NoError(t, statuses.Start(t.Context(), "running", ""))

	err := statuses.Complete(t.Context(), "running", "  ")
	require.ErrorContains(t, err, "completed generation hash is required")
}

func TestRecipeProgressConcurrentCompletionAndFailure(t *testing.T) {
	t.Parallel()
	store := NewStore(cache.NewInMemoryCache())
	const hash = "progress"
	require.NoError(t, store.Start(t.Context(), hash, ""))
	plans := make([]ai.RecipePlan, 12)
	for i := range plans {
		plans[i].GenerationID = fmt.Sprint(i)
		plans[i].Cuisine = fmt.Sprintf("Cuisine %d", i)
		plans[i].Category = ai.MealCategoryFancy
	}
	require.NoError(t, store.Plan(t.Context(), hash, plans))
	var wg sync.WaitGroup
	for i := range plans {
		wg.Go(func() {
			assert.NoError(t, store.RecipeReady(t.Context(), plans[i].GenerationID, fmt.Sprintf("recipe-%d", i)))
		})
	}
	wg.Go(func() { assert.NoError(t, store.Update(t.Context(), hash, "Reviewing recipes")) })
	wg.Wait()
	got, err := store.Load(t.Context(), hash)
	require.NoError(t, err)
	require.Contains(t, got.Message, "Reviewing recipes")
	meals, err := store.Meals(t.Context(), plans)
	require.NoError(t, err)
	require.Len(t, meals, len(plans))
	for i, meal := range meals {
		assert.Equal(t, plans[i], meal.Plan)
		assert.Equal(t, fmt.Sprintf("recipe-%d", i), meal.RecipeHash)
	}
	require.NoError(t, store.Fail(t.Context(), hash, errors.New("failed")))
	require.NoError(t, store.Update(t.Context(), hash, "Late message"))
	require.Error(t, store.RecipeReady(t.Context(), plans[0].GenerationID, "late-recipe"))
	got, err = store.Load(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, "failed", got.Failed)
	meals, err = store.Meals(t.Context(), plans)
	require.NoError(t, err)
	assert.Equal(t, "recipe-0", meals[0].RecipeHash)
	require.NoError(t, store.Start(t.Context(), hash, ""))
	got, err = store.Load(t.Context(), hash)
	require.NoError(t, err)
	assert.Empty(t, got.Failed)
}

func TestRecipeProgressTimeoutRetainsReadyRecipes(t *testing.T) {
	t.Parallel()
	store := NewStore(cache.NewInMemoryCache())
	require.NoError(t, store.saveRecipe(t.Context(), "meal", RecipeProgress{RecipeHash: "ready", Reviewed: true}, cache.Unconditional()))
	require.NoError(t, store.save(t.Context(), "timeout", payload{
		StartedAt: time.Now().Add(-11 * time.Minute),
	}))
	got, err := store.Load(t.Context(), "timeout")
	require.NoError(t, err)
	assert.Equal(t, "Recipe generation timed out.", got.Failed)
	meals, err := store.Meals(t.Context(), []ai.RecipePlan{{GenerationID: "meal"}})
	require.NoError(t, err)
	assert.Equal(t, "ready", meals[0].RecipeHash)
	require.Error(t, store.RecipeReady(t.Context(), "meal", "late"))
}

func TestMenusObserveTheSameMealByID(t *testing.T) {
	ctx := t.Context()
	c := cache.NewInMemoryCache()
	writer, reader := NewStore(c), NewStore(c)
	soup := ai.RecipePlan{GenerationID: ID("first", "0"), DishFormat: "soup"}
	other := ai.RecipePlan{GenerationID: ID("second", "0"), DishFormat: "soup"}
	require.NoError(t, writer.Start(ctx, "first", ""))
	require.NoError(t, writer.Plan(ctx, "first", []ai.RecipePlan{soup}))
	require.NoError(t, writer.RecipeDraft(ctx, soup.GenerationID, "draft"))
	require.NoError(t, reader.Start(ctx, "second", ""))
	require.NoError(t, reader.Plan(ctx, "second", []ai.RecipePlan{other, soup}))
	got, err := reader.Meals(ctx, []ai.RecipePlan{other, soup})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, other, got[0].Plan)
	require.Empty(t, got[0].RecipeHash)
	require.Equal(t, soup, got[1].Plan)
	require.Equal(t, "draft", got[1].RecipeHash)
	require.False(t, got[1].Reviewed)
	require.NoError(t, writer.RecipeReady(ctx, soup.GenerationID, "final"))
	got, err = reader.Meals(ctx, []ai.RecipePlan{other, soup})
	require.NoError(t, err)
	require.Equal(t, soup, got[1].Plan)
	require.Equal(t, "final", got[1].RecipeHash)
	require.True(t, got[1].Reviewed)
}

func TestMealsReportsAllMissingRecipesWithoutPartialResults(t *testing.T) {
	ctx := t.Context()
	store := NewStore(cache.NewInMemoryCache())
	require.NoError(t, store.saveRecipe(ctx, "ready", RecipeProgress{Reviewed: true, RecipeHash: "soup"}, cache.Unconditional()))
	meals, err := store.Meals(ctx, []ai.RecipePlan{{GenerationID: "missing-a"}, {GenerationID: "ready"}, {GenerationID: "missing-b"}})
	require.ErrorIs(t, err, cache.ErrNotFound)
	require.ErrorContains(t, err, "missing-a")
	require.ErrorContains(t, err, "missing-b")
	require.Nil(t, meals)
}

func TestMealsAndWaitAgreeOnTimedOutDraft(t *testing.T) {
	ctx := t.Context()
	store := NewStore(cache.NewInMemoryCache())
	now := time.Now()
	store.now = func() time.Time { return now }
	plans := []ai.RecipePlan{{GenerationID: "soup"}, {GenerationID: "salad"}}
	require.NoError(t, store.Start(ctx, "menu", ""))
	require.NoError(t, store.Plan(ctx, "menu", plans))
	require.NoError(t, store.RecipeDraft(ctx, "soup", "draft"))
	require.NoError(t, store.RecipeReady(ctx, "salad", "ready"))
	now = now.Add(recipeGenerationTimeout)
	meals, err := store.Meals(ctx, plans)
	require.NoError(t, err)
	assert.Equal(t, "timed out", meals[0].Error)
	assert.Empty(t, meals[1].Error)
	_, err = store.WaitOnGeneration(ctx, "soup")
	require.ErrorContains(t, err, "timed out")
}
