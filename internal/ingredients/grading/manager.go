package grading

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/config"
	"careme/internal/parallelism"

	"github.com/samber/lo"
)

const (
	ingredientGradeBatchSize = 30
)

type grader interface {
	GradeIngredients(ctx context.Context, ingredients []ai.InputIngredient) ([]ai.InputIngredient, error)
}

type rubberstamp struct{}

func (r rubberstamp) GradeIngredients(_ context.Context, ingredients []ai.InputIngredient) ([]ai.InputIngredient, error) {
	results := make([]ai.InputIngredient, 0, len(ingredients))
	for _, ingredient := range ingredients {
		ingredient.Grade = &ai.IngredientGrade{
			Score:  10,
			Reason: "ingredient grading disabled",
		}
		results = append(results, ingredient)
	}
	return results, nil
}

type multiGrader struct {
	grader baseGrader
}

func (m *multiGrader) CacheVersion() string {
	return m.grader.CacheVersion()
}

func NewManager(cfg *config.Config, c cache.Cache, httpClient *http.Client) grader {
	if cfg == nil || !cfg.IngredientGrading.Enable {
		return catalogGrader{grader: rubberstamp{}}
	}

	var backend baseGrader
	if cfg.IngredientGrading.Model == ai.DecisionsIngredientGrader {
		backend = ai.NewDecisionGrader(cfg.AI.APIKey, httpClient)
	} else {
		backend = &multiGrader{ai.NewIngredientGrader(cfg.AI.APIKey, cfg.IngredientGrading.Model, httpClient)}
	}
	return catalogGrader{grader: newCachingGrader(backend, newStore(c))}
}

func (m *multiGrader) GradeIngredients(ctx context.Context, ingredients []ai.InputIngredient) ([]ai.InputIngredient, error) {
	if len(ingredients) == 0 {
		return nil, nil
	}

	// we assume dedupe before thing come in here
	batches := lo.Chunk(ingredients, ingredientGradeBatchSize)
	// return partial results so we can cache them
	return parallelism.Flatten(batches, func(batch []ai.InputIngredient) ([]ai.InputIngredient, error) {
		return m.grader.GradeIngredients(ctx, batch)
	})
}

func ingredientHash(ingredient ai.InputIngredient) string {
	return ai.NormalizeInputIngredient(ingredient).Hash()
}

func ingredientLabel(ingredient ai.InputIngredient) string {
	if value := strings.TrimSpace(ingredient.Description); value != "" {
		return value
	}
	if value := strings.TrimSpace(ingredient.Brand); value != "" {
		return value
	}
	return strings.TrimSpace(ingredient.ProductID)
}

type catalogGrader struct {
	grader grader
}

func (g catalogGrader) GradeIngredients(ctx context.Context, ingredients []ai.InputIngredient) ([]ai.InputIngredient, error) {
	named, rejected := lo.FilterReject(ingredients, func(item ai.InputIngredient, _ int) bool {
		return strings.TrimSpace(item.Description) != ""
	})
	if len(named) == 0 && len(rejected) > 0 {
		return nil, fmt.Errorf("none of %d ingredients have a description (first product %q)", len(rejected), rejected[0].ProductID)
	}

	graded, err := g.grader.GradeIngredients(ctx, named)
	if err != nil {
		return graded, err
	}
	// Keep rejected rows visible in catalog diagnostics, including the staples watchdog.
	for i := range rejected {
		rejected[i].Grade = &ai.IngredientGrade{Score: 0, Reason: "Missing ingredient description"}
		rejected[i].Embedding = nil
	}
	return append(graded, rejected...), nil
}
