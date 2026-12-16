package recipes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	"careme/internal/locations"
	"careme/internal/parallelism"
	"careme/internal/recipes/critique"
	"careme/internal/recipes/producescore"
	"careme/internal/recipes/status"

	"github.com/samber/lo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

type aiClient interface {
	CreateMenuPlan(ctx context.Context, location *locations.Location, ingredients []ai.InputIngredient, instructions []string, date time.Time, lastRecipes []string, count int) (*ai.MenuPlan, error)
	RegenerateMenuPlan(ctx context.Context, instructions []string, previous ai.ResponseRef, count int) (*ai.MenuPlan, error)
	GenerateRecipe(ctx context.Context, instructions []string, menu ai.ResponseRef) (*ai.Recipe, error)
	Regenerate(ctx context.Context, newinstructions []string, previous ai.ResponseRef) (*ai.Recipe, error)
	AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error)
	PickWine(ctx context.Context, recipe ai.Recipe, wines []ai.InputIngredient) (*ai.WineSelection, error)
}

type staplesService interface {
	FetchStaples(ctx context.Context, p *GeneratorParams) ([]ai.InputIngredient, error)
	FetchWines(ctx context.Context, locationID string, styles []string, date time.Time) ([]ai.InputIngredient, error)
}

type recipeSaver interface {
	saveMenuPlan(ctx context.Context, hash string, plan *ai.MenuPlan) (*ai.MenuPlan, error)
	saveRecipe(ctx context.Context, recipes ai.Recipe) error
}

type recipeStore interface {
	recipeSaver
	menuPlanFromCache(context.Context, string) (*ai.MenuPlan, error)
	SingleFromCache(context.Context, string) (*ai.Recipe, error)
}

type recipeCritiquer interface {
	CritiqueRecipe(ctx context.Context, recipe ai.Recipe) (*ai.RecipeCritique, error)
	CritiqueRecipeInBackground(ctx context.Context, recipe ai.Recipe)
}

type generationProgress interface {
	ReuseRecipe(ctx context.Context, id string, inherited, retry bool) (string, error)
	RecipeFailed(ctx context.Context, id string, err error) error
	Plan(ctx context.Context, hash string, plans []ai.RecipePlan) error
	RecipeReady(ctx context.Context, id, recipeHash string) error
	RecipeDraft(ctx context.Context, id, recipeHash string) error
	Update(ctx context.Context, hash string, message string) error
}

// NoProgress disables interactive progress for campaign/mail jobs, whose lifetime
// is controlled by their job context rather than the interactive status timeout.
type NoProgress struct{}

func (NoProgress) ReuseRecipe(context.Context, string, bool, bool) (string, error) {
	return "", fmt.Errorf("recipe reuse requires interactive progress")
}

func (NoProgress) RecipeFailed(context.Context, string, error) error   { return nil }
func (NoProgress) Plan(context.Context, string, []ai.RecipePlan) error { return nil }
func (NoProgress) RecipeReady(context.Context, string, string) error   { return nil }
func (NoProgress) RecipeDraft(context.Context, string, string) error   { return nil }
func (NoProgress) Update(context.Context, string, string) error        { return nil }

type postRecipe interface {
	RecipeReady(context.Context, ai.Recipe, string, time.Time) error
}

type generationStore struct {
	progress generationProgress
	store    recipeStore
}

type generatorService struct {
	generationStore
	aiClient  aiClient
	critiquer recipeCritiquer
	staples   staplesService
	postJobs  postRecipe
}

var tracer = otel.Tracer("careme/internal/recipes")

func NewGenerator(aiClient aiClient, critiquer recipeCritiquer, staples staplesService, statuses generationProgress, store recipeStore, postJobs postRecipe) (*generatorService, error) {
	if postJobs == nil {
		return nil, fmt.Errorf("post-recipe processor is required")
	}
	if aiClient == nil {
		return nil, fmt.Errorf("ai client is required")
	}
	if critiquer == nil {
		return nil, fmt.Errorf("critiquer is required")
	}
	if staples == nil {
		return nil, fmt.Errorf("staples service is required")
	}
	if statuses == nil {
		return nil, fmt.Errorf("generation progress is required")
	}
	if store == nil {
		return nil, fmt.Errorf("recipe store is required")
	}
	return &generatorService{
		aiClient:        &tracingAIClient{aiClient},
		critiquer:       critiquer,
		staples:         staples,
		generationStore: generationStore{progress: statuses, store: store},
		postJobs:        postJobs,
	}, nil
}

func (g *generatorService) GenerateRecipes(ctx context.Context, p *generatorParams) (*ai.ShoppingList, error) {
	return g.generateRecipes(ctx, p, false)
}

func (g *generatorService) generateRecipes(ctx context.Context, p *generatorParams, retry bool) (*ai.ShoppingList, error) {
	hash := p.Hash()
	start := time.Now()

	regenerating := p.isRegeneration()
	ctx, span := tracer.Start(ctx, "recipes.generate")
	defer span.End()
	slog.InfoContext(ctx, "Generating recipes for location", "location", p.String(), "dismissed_count", len(p.Dismissed))
	if regenerating {
		span.SetAttributes(attribute.Bool("regenerating", true))
		g.writeStatus(ctx, hash, status.Regen(p.Instructions, p.Dismissed))
	}

	ingredients, err := g.staples.FetchStaples(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("failed to get staples: %w", err)
	}

	menuPlan, err := g.getOrCreateMenuPlan(ctx, p, func() (*ai.MenuPlan, error) {
		if regenerating {
			plan, err := g.replacementMenuPlan(ctx, p)
			if err != nil {
				return nil, fmt.Errorf("failed to plan recipe replacements: %w", err)
			}
			return plan, nil
		}
		return g.initialMenuPlan(ctx, hash, p, ingredients)
	})
	if err != nil {
		return nil, fmt.Errorf("prepare menu plan: %w", err)
	}
	menuResponse := menuPlan.ResponseRef()

	g.writeStatus(ctx, hash, menuPlan.String())

	ingMap := inputIngredientMap(ingredients)
	results, err := parallelism.MapWithErrors(menuPlan.Plans, func(plan ai.RecipePlan) (_ *ai.Recipe, workerErr error) {
		if recipe, err := g.recipeForGeneration(ctx, plan.GenerationID, p.Kept, retry); err != nil || recipe != nil {
			return recipe, err
		}
		defer func() {
			if workerErr != nil {
				if err := g.progress.RecipeFailed(context.WithoutCancel(ctx), plan.GenerationID, workerErr); err != nil {
					workerErr = fmt.Errorf("%w (publish failure: %w)", workerErr, err)
				}
			}
		}()
		ctx, span := tracer.Start(ctx, "recipes.generate.single")
		defer span.End()
		// TODO(ingredient-neighbors): Look up the nearest 20 neighbors for each of
		// plan.AnchorIngredient and plan.SideVegetable in p.Location.ID's catalog.
		// Merge by ProductID, append their InputIngredientsToTSV output to these
		// instructions, and use a per-recipe metadata map for enrichment/critique
		// below; do not mutate the shared ingMap from these parallel callbacks.
		recipe, err := g.aiClient.GenerateRecipe(ctx, plan.Instructions(), menuResponse)
		if err != nil {
			return nil, err
		}
		// would prefer to do this deeper down in client like response id but have to pass in the hash
		recipe.OriginHash = hash
		recipe.PlanHash = plan.GenerationID
		recipe.PlanCategory = plan.Category

		enrichIngredientsMetadata(recipe.Ingredients, ingMap)
		if err := g.store.saveRecipe(ctx, *recipe); err != nil {
			return nil, err
		}
		if err := g.progress.RecipeDraft(ctx, plan.GenerationID, recipe.ComputeHash()); err != nil {
			slog.ErrorContext(ctx, "failed to publish recipe before critique", "hash", hash, "meal", plan.GenerationID, "error", err)
		}
		final, err := g.critiqueAndMaybeRetryRecipe(ctx, hash, recipe, ingMap)
		if err != nil {
			return nil, err
		}
		if err := g.postJobs.RecipeReady(ctx, *final, p.Location.ID, p.Date); err != nil {
			return nil, fmt.Errorf("complete recipe %q: %w", final.Title, err)
		}
		if err := g.progress.RecipeReady(ctx, plan.GenerationID, final.ComputeHash()); err != nil {
			return nil, fmt.Errorf("publish reviewed recipe %s: %w", plan.GenerationID, err)
		}
		return final, nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to generate recipes with AI: %w", err)
	}
	slog.InfoContext(ctx, "generated chat", "location", p.String(), "duration", time.Since(start), "hash", hash)
	return &ai.ShoppingList{
		Recipes: append(lo.FromSlicePtr(results), p.Saved...),
		Plan:    menuPlan,
	}, nil
}

func (g generationStore) getOrCreateMenuPlan(ctx context.Context, p *generatorParams, create func() (*ai.MenuPlan, error)) (*ai.MenuPlan, error) {
	hash := p.Hash()
	plan, err := g.store.menuPlanFromCache(ctx, hash)
	if err == nil {
		return plan, nil
	}
	if !errors.Is(err, cache.ErrNotFound) {
		return nil, fmt.Errorf("load menu plan %s: %w", hash, err)
	}
	plan, err = create()
	if err != nil {
		return nil, err
	}
	if err := g.progress.Plan(ctx, hash, plan.Plans); err != nil {
		return nil, fmt.Errorf("initialize meal progress: %w", err)
	}
	plan.Plans = append(plan.Plans, p.Kept...)
	return g.store.saveMenuPlan(ctx, hash, plan)
}

func (g generationStore) recipeForGeneration(ctx context.Context, id string, kept []ai.RecipePlan, retry bool) (*ai.Recipe, error) {
	inherited := slices.ContainsFunc(kept, func(meal ai.RecipePlan) bool { return meal.GenerationID == id })
	if !inherited && !retry {
		return nil, nil
	}
	hash, err := g.progress.ReuseRecipe(ctx, id, inherited, retry)
	if err != nil || hash == "" {
		return nil, err
	}
	recipe, err := g.store.SingleFromCache(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("load reviewed meal %s: %w", id, err)
	}
	recipe.PlanHash = id
	return recipe, nil
}

func (p *generatorParams) isRegeneration() bool {
	return len(p.Dismissed) > 0 || len(p.Saved) > 0 || strings.TrimSpace(p.previousMenuPlanResponse().ID) != ""
}

func (g *generatorService) initialMenuPlan(ctx context.Context, hash string, p *generatorParams, catalog []ai.InputIngredient) (*ai.MenuPlan, error) {
	ingredients := lo.Filter(catalog, func(ing ai.InputIngredient, _ int) bool {
		return ing.Grade.GetScore() > producescore.IngredientGradeCutoff
	})
	g.writeStatus(ctx, hash, status.Ingredients(ingredients, len(catalog)))

	// Prompt caching requires byte-for-byte identical prefixes. Keep the ingredient
	// TSV deterministic while the menu planner supplies variety itself.
	slices.SortStableFunc(ingredients, func(a, b ai.InputIngredient) int {
		gradeDiff := a.Grade.GetScore() - b.Grade.Score
		if gradeDiff != 0 {
			return gradeDiff
		}

		if result := strings.Compare(a.ProductID, b.ProductID); result != 0 {
			return result
		}
		return strings.Compare(a.Description, b.Description)
	})

	menuPlanInstructions := []string{p.Directive, p.Instructions}

	return g.aiClient.CreateMenuPlan(ctx, p.Location, ingredients, menuPlanInstructions, p.Date, p.LastRecipes, 3)
}

func (g *generatorService) replacementMenuPlan(ctx context.Context, p *generatorParams) (*ai.MenuPlan, error) {
	if strings.TrimSpace(p.previousMenuPlanResponse().ID) == "" {
		return nil, fmt.Errorf("missing previous menu plan response ID for menu")
	}
	count := max(len(p.Dismissed), 1)
	plan, err := g.aiClient.RegenerateMenuPlan(ctx, regenerateInstructions(p), p.previousMenuPlanResponse(), count)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, fmt.Errorf("AI returned no menu plan")
	}
	if len(plan.Plans) == 0 {
		return nil, fmt.Errorf("planned 0 replacement recipes")
	}
	if strings.TrimSpace(plan.ResponseID) == "" {
		return nil, fmt.Errorf("failed to plan recipe replacements: AI returned no menu plan response ID")
	}
	return plan, nil
}

func (g *generatorService) RegenerateRecipe(ctx context.Context, params *generatorParams, instructions []string, previous ai.ResponseRef) (*ai.Recipe, error) {
	r, err := g.aiClient.Regenerate(ctx, instructions, previous)
	if err != nil {
		return nil, err
	}
	if err := g.postJobs.RecipeReady(ctx, *r, params.Location.ID, params.Date); err != nil {
		return nil, fmt.Errorf("complete regenerated recipe: %w", err)
	}
	// don't block
	g.critiquer.CritiqueRecipeInBackground(ctx, *r)
	return r, nil
}

// generator not prociding a lot of value here. Should sever just hold an ai client?
func (g *generatorService) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	return g.aiClient.AskQuestion(ctx, question, previous)
}

func newlySaved(saved []ai.Recipe, priorSavedHashes []string) []string {
	titles := make([]string, 0, len(saved))
	for _, recipe := range saved {
		hash := recipe.ComputeHash()
		if slices.Contains(priorSavedHashes, hash) {
			continue
		}
		titles = append(titles, recipe.Title)
	}
	return lo.Uniq(titles)
}

func regenerateInstructions(p *generatorParams) []string {
	instructions := make([]string, 0, 1+len(p.Dismissed)+len(p.Saved))
	if trimmed := strings.TrimSpace(p.Instructions); trimmed != "" {
		instructions = append(instructions, trimmed)
	}
	for _, saved := range newlySaved(p.Saved, p.PriorSavedHashes) {
		instructions = append(instructions, "Enjoyed and saved so don't repeat: "+saved)
	}
	for _, recipe := range p.Dismissed {
		if title := strings.TrimSpace(recipe.Title); title != "" {
			instructions = append(instructions, "Passed on "+title)
		}
	}
	return instructions
}

func (g *generatorService) critiqueAndMaybeRetryRecipe(ctx context.Context, hash string, recipe *ai.Recipe, ingMap map[string]ai.InputIngredient) (*ai.Recipe, error) {
	ctx, span := tracer.Start(ctx, "recipes.critique.recipe")
	defer span.End()

	g.writeStatus(ctx, hash, "Getting feedback on "+recipe.Title+"\n")

	c, err := g.critiquer.CritiqueRecipe(ctx, *recipe)
	if err != nil {
		slog.ErrorContext(ctx, "failed to critique recipe", "hash", hash, "title", recipe.Title, "error", err)
		return nil, fmt.Errorf("critique recipe %q: %w", recipe.Title, err)
	}
	if c.OverallScore >= critique.MinimumRecipeScoreForModel(c.Model) {
		return recipe, nil
	}

	span.SetAttributes(attribute.Bool("regenaftercrique", true))
	slog.InfoContext(ctx, "low scoring recipe", "hash", hash, "title", recipe.Title, "score", c.OverallScore)
	g.writeStatus(ctx, hash, "Adjusting "+recipe.Title+"\n")

	// panic?
	if strings.TrimSpace(recipe.ResponseID) == "" {
		return nil, fmt.Errorf("recipe %q is missing response ID for critique retry", recipe.Title)
	}
	retry, err := g.aiClient.Regenerate(ctx, critique.RetryInstructions(*c), recipe.ResponseRef())
	if err != nil {
		return nil, fmt.Errorf("failed to regenerate recipe %q from critique feedback: %w", recipe.Title, err)
	}
	enrichIngredientsMetadata(retry.Ingredients, ingMap)
	retry.OriginHash = hash
	retry.PlanHash = recipe.PlanHash
	retry.PlanCategory = recipe.PlanCategory
	retry.ParentHash = recipe.ComputeHash()
	if err := g.store.saveRecipe(ctx, *retry); err != nil {
		return nil, err
	}
	g.critiquer.CritiqueRecipeInBackground(ctx, *retry)

	return retry, nil
}

func enrichIngredientsMetadata(ingredients []ai.Ingredient, byProductID map[string]ai.InputIngredient) {
	for i := range ingredients {
		ingredient := &ingredients[i] // should we mutate or create new ingredient.
		input, ok := byProductID[strings.TrimSpace(ingredient.ProductID)]
		if !ok {
			continue
		}
		ingredient.ProductID = strings.TrimSpace(input.ProductID)
		ingredient.AisleNumber = strings.TrimSpace(input.AisleNumber)
		ingredient.Price = inputIngredientDisplayPrice(input)
	}
}

func inputIngredientMap(ingredients []ai.InputIngredient) map[string]ai.InputIngredient {
	return lo.SliceToMap(ingredients, func(ing ai.InputIngredient) (string, ai.InputIngredient) {
		return strings.TrimSpace(ing.ProductID), ing
	})
}

func inputIngredientDisplayPrice(input ai.InputIngredient) string {
	price := input.PriceSale
	if price == nil {
		price = input.PriceRegular
	}
	if price == nil {
		return ""
	}
	return fmt.Sprintf("$%.2f", *price)
}

// just making this best effort
func (g *generatorService) writeStatus(ctx context.Context, hash string, status string) {
	if strings.TrimSpace(hash) == "" {
		return
	}
	if err := g.progress.Update(ctx, hash, status); err != nil {
		slog.ErrorContext(ctx, "failed to save generation status", "hash", hash, "status", status, "error", err)
	}
}
