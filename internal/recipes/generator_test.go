package recipes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
	ingredientgrading "careme/internal/ingredients/grading"
	"careme/internal/locations"
	"careme/internal/recipes/status"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type captureWineQuestionAIClient struct {
	question  string
	answer    string
	recipe    ai.Recipe
	selection *ai.WineSelection
}

type captureRegenerateAIClient struct {
	mu                         sync.Mutex
	instructions               []string
	responseID                 string
	generateMenuResponseID     string
	recipe                     *ai.Recipe
	menuPlanInstructions       []string
	menuPlanResponseID         string
	menuPlanCount              int
	menuPlan                   *ai.MenuPlan
	createMenuPlanInstructions []string
	createMenuPlanCount        int
}

type captureGenerateAIClient struct {
	shoppingList            *ai.ShoppingList
	menuPlan                *ai.MenuPlan
	generateMenuResponseIDs []string
	ingredients             []ai.InputIngredient
	instructions            [][]string
	generateInstructions    [][]string
	lastRecipes             []string
	mu                      sync.Mutex
}

type sequenceAIClient struct {
	mu                      sync.Mutex
	generateCalls           int
	generateInstructions    [][]string
	menuPlanInstructions    [][]string
	menuPlanResponseIDs     []string
	menuPlanCounts          []int
	regenerateCalls         int
	generateMenuResponseIDs []string
	regenerateInstructions  [][]string
	regenerateResponseIDs   []string
	generateResponses       []*ai.ShoppingList
	menuPlanResponses       []*ai.MenuPlan
	plannedRecipes          []ai.Recipe
	regenerateResponses     []*ai.Recipe
}

type captureCritiqueService struct {
	mu      sync.Mutex
	err     error
	recipes []ai.Recipe
	fn      func(ai.Recipe) (*ai.RecipeCritique, error)
}

type captureWineStaplesProvider struct {
	mu        sync.Mutex
	searches  []string
	responses map[string][]ai.InputIngredient
}

type panicStaplesService struct{}

type fixedStaplesService struct {
	ingredients []ai.InputIngredient
}

func (s fixedStaplesService) FetchStaples(context.Context, *GeneratorParams) ([]ai.InputIngredient, error) {
	return slices.Clone(s.ingredients), nil
}

func (fixedStaplesService) FetchWines(context.Context, string, []string, time.Time) ([]ai.InputIngredient, error) {
	panic("unexpected call to FetchWines")
}

type noopRecipeSaver struct{}

type captureRecipeSaver struct {
	noopRecipeSaver
	mu      sync.Mutex
	recipes []ai.Recipe
}

func newTestGenerator(
	t *testing.T,
	aiClient aiClient,
	critiquer recipeCritiquer,
	staples staplesService,
	statuses statusWriter,
	saver recipeSaver,
) *generatorService {
	t.Helper()
	if critiquer == nil {
		critiquer = &captureCritiqueService{}
	}
	if staples == nil {
		staples = panicStaplesService{}
	}
	if statuses == nil {
		statuses = noopstatuswriter{}
	}
	if saver == nil {
		saver = noopRecipeSaver{}
	}
	g, err := NewGenerator(aiClient, critiquer, staples, statuses, saver, noopRecipeImages{})
	require.NoError(t, err)
	return g
}

func (c *captureWineQuestionAIClient) CreateMenuPlan(ctx context.Context, location *locations.Location, ingredients []ai.InputIngredient, instructions []string, date time.Time, lastRecipes []string, count int) (*ai.MenuPlan, error) {
	panic("unexpected call to CreateMenuPlan")
}

func (c *captureWineQuestionAIClient) RegenerateMenuPlan(ctx context.Context, instructions []string, previous ai.ResponseRef, count int) (*ai.MenuPlan, error) {
	panic("unexpected call to RegenerateMenuPlan")
}

func (c *captureWineQuestionAIClient) GenerateRecipe(ctx context.Context, instructions []string, menu ai.ResponseRef) (*ai.Recipe, error) {
	panic("unexpected call to GenerateRecipe")
}

func (c *captureWineQuestionAIClient) Regenerate(ctx context.Context, newinstructions []string, previous ai.ResponseRef) (*ai.Recipe, error) {
	panic("unexpected call to Regenerate")
}

func (c *captureWineQuestionAIClient) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	c.question = question
	return &ai.QuestionResponse{Answer: c.answer, ResponseID: "resp-question"}, nil
}

func (c *captureWineQuestionAIClient) GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error) {
	panic("unexpected call to GenerateRecipeImage")
}

func (c *captureWineQuestionAIClient) PickWine(ctx context.Context, recipe ai.Recipe, wines []ai.InputIngredient) (*ai.WineSelection, error) {
	c.recipe = recipe
	if c.selection != nil {
		return c.selection, nil
	}
	return &ai.WineSelection{
		Wines:      []ai.Ingredient{},
		Commentary: c.answer,
	}, nil
}

func (c *captureWineQuestionAIClient) Ready(ctx context.Context) error {
	return nil
}

func (c *captureRegenerateAIClient) CreateMenuPlan(ctx context.Context, location *locations.Location, ingredients []ai.InputIngredient, instructions []string, date time.Time, lastRecipes []string, count int) (*ai.MenuPlan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.createMenuPlanInstructions = append([]string(nil), instructions...)
	c.createMenuPlanCount = count
	if c.menuPlan != nil {
		if c.menuPlan.ResponseID == "" {
			c.menuPlan.ResponseID = "resp-menu-next"
		}
		return testMenuPlan(c.menuPlan), nil
	}
	return &ai.MenuPlan{ResponseID: "resp-menu-next"}, nil
}

func (c *captureRegenerateAIClient) RegenerateMenuPlan(ctx context.Context, instructions []string, previous ai.ResponseRef, count int) (*ai.MenuPlan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.menuPlanInstructions = append([]string(nil), instructions...)
	c.menuPlanResponseID = previous.ID
	c.menuPlanCount = count
	if c.menuPlan != nil {
		if c.menuPlan.ResponseID == "" {
			c.menuPlan.ResponseID = "resp-menu-next"
		}
		return testMenuPlan(c.menuPlan), nil
	}
	return &ai.MenuPlan{ResponseID: "resp-menu-next"}, nil
}

func (c *captureRegenerateAIClient) GenerateRecipe(ctx context.Context, instructions []string, menu ai.ResponseRef) (*ai.Recipe, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.instructions = append([]string(nil), instructions...)
	c.generateMenuResponseID = menu.ID
	if c.recipe != nil {
		recipe := *c.recipe
		return &recipe, nil
	}
	return &ai.Recipe{}, nil
}

func (c *captureRegenerateAIClient) Regenerate(ctx context.Context, newinstructions []string, previous ai.ResponseRef) (*ai.Recipe, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.instructions = append([]string(nil), newinstructions...)
	c.responseID = previous.ID
	if c.recipe != nil {
		recipe := *c.recipe
		return &recipe, nil
	}
	return &ai.Recipe{}, nil
}

func (c *captureRegenerateAIClient) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	panic("unexpected call to AskQuestion")
}

func (c *captureRegenerateAIClient) GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error) {
	panic("unexpected call to GenerateRecipeImage")
}

func (c *captureRegenerateAIClient) PickWine(ctx context.Context, recipe ai.Recipe, wines []ai.InputIngredient) (*ai.WineSelection, error) {
	panic("unexpected call to PickWine")
}

func (c *captureRegenerateAIClient) Ready(ctx context.Context) error {
	return nil
}

func (c *captureGenerateAIClient) CreateMenuPlan(ctx context.Context, location *locations.Location, ingredients []ai.InputIngredient, instructions []string, date time.Time, lastRecipes []string, count int) (*ai.MenuPlan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.ingredients = append([]ai.InputIngredient(nil), ingredients...)
	c.instructions = append(c.instructions, append([]string(nil), instructions...))
	c.lastRecipes = append([]string(nil), lastRecipes...)
	if c.menuPlan != nil {
		return testMenuPlan(c.menuPlan), nil
	}
	if c.shoppingList != nil {
		return menuPlanForRecipes(c.shoppingList.Recipes), nil
	}
	return &ai.MenuPlan{}, nil
}

func (c *captureGenerateAIClient) RegenerateMenuPlan(ctx context.Context, instructions []string, previous ai.ResponseRef, count int) (*ai.MenuPlan, error) {
	panic("unexpected call to RegenerateMenuPlan")
}

func (c *captureGenerateAIClient) GenerateRecipe(ctx context.Context, instructions []string, menu ai.ResponseRef) (*ai.Recipe, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.generateMenuResponseIDs = append(c.generateMenuResponseIDs, menu.ID)
	c.generateInstructions = append(c.generateInstructions, append([]string(nil), instructions...))
	if c.shoppingList == nil {
		return &ai.Recipe{}, nil
	}
	for _, recipe := range c.shoppingList.Recipes {
		if recipeInstructionsContainAnchor(instructions, recipe.Title) {
			return &recipe, nil
		}
	}
	return &ai.Recipe{}, nil
}

func (c *captureGenerateAIClient) Regenerate(ctx context.Context, newinstructions []string, previous ai.ResponseRef) (*ai.Recipe, error) {
	panic("unexpected call to Regenerate")
}

func (c *captureGenerateAIClient) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	panic("unexpected call to AskQuestion")
}

func (c *captureGenerateAIClient) GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error) {
	panic("unexpected call to GenerateRecipeImage")
}

func (c *captureGenerateAIClient) PickWine(ctx context.Context, recipe ai.Recipe, wines []ai.InputIngredient) (*ai.WineSelection, error) {
	panic("unexpected call to PickWine")
}

func (c *captureGenerateAIClient) Ready(ctx context.Context) error {
	return nil
}

func (c *sequenceAIClient) CreateMenuPlan(ctx context.Context, location *locations.Location, ingredients []ai.InputIngredient, instructions []string, date time.Time, lastRecipes []string, count int) (*ai.MenuPlan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.generateCalls++
	c.menuPlanInstructions = append(c.menuPlanInstructions, append([]string(nil), instructions...))
	c.menuPlanCounts = append(c.menuPlanCounts, count)
	if len(c.generateResponses) == 0 {
		c.plannedRecipes = nil
		return &ai.MenuPlan{}, nil
	}
	resp := c.generateResponses[0]
	c.generateResponses = c.generateResponses[1:]
	c.plannedRecipes = slices.Clone(resp.Recipes)
	return menuPlanForRecipes(resp.Recipes), nil
}

func (c *sequenceAIClient) RegenerateMenuPlan(ctx context.Context, instructions []string, previous ai.ResponseRef, count int) (*ai.MenuPlan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.menuPlanInstructions = append(c.menuPlanInstructions, append([]string(nil), instructions...))
	c.menuPlanResponseIDs = append(c.menuPlanResponseIDs, previous.ID)
	c.menuPlanCounts = append(c.menuPlanCounts, count)
	if len(c.menuPlanResponses) > 0 {
		resp := c.menuPlanResponses[0]
		c.menuPlanResponses = c.menuPlanResponses[1:]
		return testMenuPlan(resp), nil
	}
	if len(c.generateResponses) == 0 {
		c.plannedRecipes = nil
		return &ai.MenuPlan{}, nil
	}
	resp := c.generateResponses[0]
	c.generateResponses = c.generateResponses[1:]
	c.plannedRecipes = slices.Clone(resp.Recipes)
	return menuPlanForRecipes(resp.Recipes), nil
}

func (c *sequenceAIClient) GenerateRecipe(ctx context.Context, instructions []string, menu ai.ResponseRef) (*ai.Recipe, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.generateMenuResponseIDs = append(c.generateMenuResponseIDs, menu.ID)
	c.generateInstructions = append(c.generateInstructions, append([]string(nil), instructions...))
	for _, recipe := range c.plannedRecipes {
		if recipeInstructionsContainAnchor(instructions, recipe.Title) {
			return &recipe, nil
		}
	}
	return &ai.Recipe{}, nil
}

func recipeInstructionsContainAnchor(instructions []string, title string) bool {
	needle := "Anchor ingredient direction for this recipe: " + title + "."
	return slices.Contains(instructions, needle)
}

func (c *sequenceAIClient) Regenerate(ctx context.Context, newinstructions []string, previous ai.ResponseRef) (*ai.Recipe, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.regenerateCalls++
	c.regenerateInstructions = append(c.regenerateInstructions, append([]string(nil), newinstructions...))
	c.regenerateResponseIDs = append(c.regenerateResponseIDs, previous.ID)
	if len(c.regenerateResponses) == 0 {
		return &ai.Recipe{}, nil
	}
	resp := c.regenerateResponse(previous.ID)
	return resp, nil
}

func (c *sequenceAIClient) regenerateResponse(previousResponseID string) *ai.Recipe {
	for i, resp := range c.regenerateResponses {
		if regenerateResponseMatches(*resp, previousResponseID) {
			c.regenerateResponses = append(c.regenerateResponses[:i], c.regenerateResponses[i+1:]...)
			return resp
		}
	}
	resp := c.regenerateResponses[0]
	c.regenerateResponses = c.regenerateResponses[1:]
	return resp
}

func regenerateResponseMatches(recipe ai.Recipe, previousResponseID string) bool {
	previousResponseID = strings.ToLower(previousResponseID)
	haystack := strings.ToLower(recipe.ResponseID + " " + recipe.Title)
	for _, token := range strings.FieldsFunc(previousResponseID, func(r rune) bool {
		return r == '-' || r == '_' || r == ' '
	}) {
		if len(token) > 2 && token != "resp" && strings.Contains(haystack, token) {
			return true
		}
	}
	return false
}

func testMenuPlan(plan *ai.MenuPlan) *ai.MenuPlan {
	for i := range plan.Plans {
		plan.Plans[i].GenerationID = uuid.NewString()
	}
	return plan
}

func menuPlanForRecipes(recipes []ai.Recipe) *ai.MenuPlan {
	plans := make([]ai.RecipePlan, 0, len(recipes))
	for _, recipe := range recipes {
		plans = append(plans, ai.RecipePlan{
			AllowAlcoholicPairings: recipe.AllowAlcoholicPairings == nil || *recipe.AllowAlcoholicPairings,
			Cuisine:                "test",
			AnchorIngredient:       recipe.Title,
			DishFormat:             "test",
		})
	}
	return testMenuPlan(&ai.MenuPlan{Plans: plans, ResponseID: "resp-menu-plan"})
}

func (c *sequenceAIClient) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	panic("unexpected call to AskQuestion")
}

func (c *sequenceAIClient) GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error) {
	panic("unexpected call to GenerateRecipeImage")
}

func (c *sequenceAIClient) PickWine(ctx context.Context, recipe ai.Recipe, wines []ai.InputIngredient) (*ai.WineSelection, error) {
	panic("unexpected call to PickWine")
}

func (c *sequenceAIClient) Ready(ctx context.Context) error {
	return nil
}

func (c *captureCritiqueService) CritiqueRecipe(_ context.Context, recipe ai.Recipe) (*ai.RecipeCritique, error) {
	c.mu.Lock()
	c.recipes = append(c.recipes, recipe)
	c.mu.Unlock()

	return c.critiqueFor(recipe)
}

func (c *captureCritiqueService) CritiqueRecipeInBackground(ctx context.Context, recipe ai.Recipe) {
	_, _ = c.CritiqueRecipe(ctx, recipe)
}

func (c *captureCritiqueService) critiqueRecipes() []ai.Recipe {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.recipes)
}

func (c *captureCritiqueService) critiqueFor(recipe ai.Recipe) (*ai.RecipeCritique, error) {
	if c.err != nil {
		return nil, c.err
	}
	if c.fn != nil {
		return c.fn(recipe)
	}
	return &ai.RecipeCritique{
		SchemaVersion:  "recipe-critique-v1",
		OverallScore:   10,
		Summary:        "Solid draft.",
		Strengths:      []string{"clear direction"},
		Issues:         []ai.RecipeCritiqueIssue{{Severity: "medium", Category: "timing", Detail: "Timing could be tighter."}},
		SuggestedFixes: []string{"tighten the timing"},
	}, nil
}

func (s *captureWineStaplesProvider) FetchStaples(ctx context.Context, locationID string) ([]ai.InputIngredient, error) {
	panic("unexpected call to FetchStaples")
}

func (s *captureWineStaplesProvider) FetchWines(_ context.Context, _ string, styles []string) ([]ai.InputIngredient, error) {
	s.mu.Lock()
	s.searches = append(s.searches, styles...)
	s.mu.Unlock()

	var ingredients []ai.InputIngredient
	for _, style := range styles {
		ingredients = append(ingredients, s.responses[style]...)
	}
	return slices.Clone(ingredients), nil
}

func (s *captureWineStaplesProvider) searchTerms() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.searches)
}

func (panicStaplesService) FetchStaples(context.Context, *GeneratorParams) ([]ai.InputIngredient, error) {
	panic("unexpected call to FetchStaples")
}

func (panicStaplesService) FetchWines(context.Context, string, []string, time.Time) ([]ai.InputIngredient, error) {
	panic("unexpected call to FetchWines")
}

func (noopRecipeSaver) saveMenuPlan(_ context.Context, _ string, plan *ai.MenuPlan) (*ai.MenuPlan, error) {
	return plan, nil
}

func (noopRecipeSaver) saveRecipe(context.Context, ai.Recipe) error {
	return nil
}

func (s *captureRecipeSaver) saveRecipe(_ context.Context, recipe ai.Recipe) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recipes = append(s.recipes, recipe)
	return nil
}

func (s *captureRecipeSaver) titles() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	titles := make([]string, 0, len(s.recipes))
	for _, recipe := range s.recipes {
		titles = append(titles, recipe.Title)
	}
	return titles
}

func TestWineIngredientsCacheKey_UsesStyleDateAndLocation(t *testing.T) {
	t.Parallel()
	got := wineIngredientsCacheKey(" Pinot Noir ", "70500874", time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC))
	want := "wines/0XY3COdxwHk"
	if got != want {
		t.Fatalf("unexpected cache key: got %q want %q", got, want)
	}
}

func TestPickAWineProhibitedPairingsSkipProviderAndAI(t *testing.T) {
	// These fakes panic on unexpected calls; neither catalog lookup nor AI is needed.
	cacheStore := cache.NewFileCache(t.TempDir())
	rio := IO(cacheStore)
	g := newTestGenerator(t, &captureRegenerateAIClient{}, nil, panicStaplesService{}, nil, rio)
	recipe := ai.Recipe{Title: "Dinner", AllowAlcoholicPairings: new(false), WineStyles: []string{"Pinot Noir"}}
	selection, err := pickWine(t.Context(), g.aiClient, g.staples, "store", recipe, time.Now())
	require.NoError(t, err)
	assert.Empty(t, selection.Wines)
	// Finalization must also finish without a saved selection, even with bad styles.
	selection, err = rio.waitForWine(t.Context(), recipe)
	require.NoError(t, err)
	assert.Empty(t, selection.Wines)
	require.NoError(t, rio.saveWine(t.Context(), recipe.ComputeHash(), &ai.WineSelection{Wines: []ai.Ingredient{{Name: "Unexpected wine"}}}))
	selection, err = rio.waitForWine(t.Context(), recipe)
	require.NoError(t, err)
	assert.Empty(t, selection.Wines, "prohibited pairings also ignore stale cached selections")
}

func TestRegenerateRecipePreservesPairingPolicyBeforeCritique(t *testing.T) {
	aiStub := &sequenceAIClient{regenerateResponses: []*ai.Recipe{{Title: "Dinner", WineStyles: []string{"Pinot Noir"}}}}
	critiquer := &captureCritiqueService{}
	g := newTestGenerator(t, aiStub, critiquer, panicStaplesService{}, nil, nil)
	completed := false
	g.postJobs = postRecipeFunc(func(_ context.Context, recipe ai.Recipe, _ string, _ time.Time) error {
		completed = true
		require.NotNil(t, recipe.AllowAlcoholicPairings)
		assert.False(t, *recipe.AllowAlcoholicPairings)
		assert.Empty(t, recipe.WineStyles)
		return nil
	})
	recipe, err := g.RegenerateRecipe(t.Context(), DefaultParams(&locations.Location{ID: "70100023"}, time.Now()), []string{"Make it brighter"}, ai.ResponseRef{ID: "resp-original"}, new(false))
	require.NoError(t, err)
	assert.True(t, completed)
	require.NotNil(t, recipe.AllowAlcoholicPairings)
	assert.False(t, *recipe.AllowAlcoholicPairings)
	assert.Empty(t, recipe.WineStyles)
	critiqued := critiquer.critiqueRecipes()
	require.Len(t, critiqued, 1)
	assert.Equal(t, recipe.ComputeHash(), critiqued[0].ComputeHash())
}

func TestGenerateRecipesPersistsPairingPolicy(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		for _, allowed := range []bool{false, true} {
			t.Run(fmt.Sprintf("replacement=%t/allowed=%t", replacement, allowed), func(t *testing.T) {
				params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
				if replacement {
					params.Dismissed = []ai.Recipe{{Title: "Old Dinner"}}
					params.PreviousMenuPlanResponseID = "resp-previous"
				}
				aiStub := &captureRegenerateAIClient{
					recipe:   &ai.Recipe{Title: "Dinner", WineStyles: []string{"Pinot Noir"}},
					menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{{AllowAlcoholicPairings: allowed}}, ResponseID: "resp-plan"},
				}
				rio := IO(cache.NewFileCache(t.TempDir()))
				g := newTestGenerator(t, aiStub, nil, seededStaples(t, params), nil, rio)
				list, err := g.GenerateRecipes(t.Context(), params)
				require.NoError(t, err)
				require.Len(t, list.Recipes, 1)
				recipe := list.Recipes[0]
				require.NotNil(t, recipe.AllowAlcoholicPairings)
				assert.Equal(t, allowed, *recipe.AllowAlcoholicPairings)
				assert.Equal(t, !allowed, len(recipe.WineStyles) == 0)
				stored, err := rio.SingleFromCache(t.Context(), recipe.ComputeHash())
				require.NoError(t, err)
				assert.Equal(t, recipe.AllowAlcoholicPairings, stored.AllowAlcoholicPairings)
			})
		}
	}
}

func TestCritiqueRetryPreservesProhibitedPairings(t *testing.T) {
	initial := ai.Recipe{Title: "Weak Dinner", ResponseID: "resp-initial", AllowAlcoholicPairings: new(false)}
	retry := ai.Recipe{Title: "Better Dinner", WineStyles: []string{"Pinot Noir"}}
	aiStub := &sequenceAIClient{regenerateResponses: []*ai.Recipe{&retry}}
	critiquer := &captureCritiqueService{fn: func(ai.Recipe) (*ai.RecipeCritique, error) {
		return &ai.RecipeCritique{OverallScore: 6, SuggestedFixes: []string{"Improve the sauce"}}, nil
	}}
	rio := IO(cache.NewFileCache(t.TempDir()))
	g := newTestGenerator(t, aiStub, critiquer, panicStaplesService{}, nil, rio)
	final, err := g.critiqueAndMaybeRetryRecipe(t.Context(), "list", &initial, map[string]ai.InputIngredient{})
	require.NoError(t, err)
	require.NotNil(t, final.AllowAlcoholicPairings)
	assert.False(t, *final.AllowAlcoholicPairings)
	assert.Empty(t, final.WineStyles)
	stored, err := rio.SingleFromCache(t.Context(), final.ComputeHash())
	require.NoError(t, err)
	assert.Equal(t, final.AllowAlcoholicPairings, stored.AllowAlcoholicPairings)
	assert.Empty(t, stored.WineStyles)
}

func TestPickAWine_UsesCachedIngredientsForStyleDateAndLocation(t *testing.T) {
	t.Parallel()
	const (
		location = "70500874"
		style    = "Pinot Noir"
	)
	cacheDate := time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC)

	cacheStore := cache.NewFileCache(t.TempDir())
	rio := IO(cacheStore)
	salePrice := float32(18.99)
	cached := []ai.InputIngredient{
		{
			ProductID:   "cached-pinot-noir",
			VariantID:   "wine-upc",
			Description: "Cached Pinot Noir",
			Size:        "750mL",
			AisleNumber: "wine",
			PriceSale:   &salePrice,
		},
		{ProductID: "unselected-pinot-noir", VariantID: "other-upc", Description: "Other Pinot Noir", Size: "750mL"},
	}
	if err := rio.SaveIngredients(t.Context(), wineIngredientsCacheKey(style, location, cacheDate), cached); err != nil {
		t.Fatalf("failed to seed wine ingredients cache: %v", err)
	}

	aiStub := &captureWineQuestionAIClient{
		answer: "Great with your dish.",
		selection: &ai.WineSelection{
			Wines:      []ai.Ingredient{{ProductID: "cached-pinot-noir", Name: "Cached Pinot Noir", Quantity: "750mL"}},
			Commentary: "Great with your dish.",
		},
	}
	g := newTestGenerator(t, aiStub, nil, &cachedStaplesService{cache: rio, provider: &captureWineStaplesProvider{}}, nil, rio)

	got, err := pickWine(t.Context(), g.aiClient, g.staples, location, ai.Recipe{
		Title:      "Roast Chicken",
		WineStyles: []string{style},
	}, cacheDate)
	if err != nil {
		t.Fatalf("PickAWine returned error: %v", err)
	}
	if got == nil {
		t.Fatal("expected non-nil wine selection")
		return
	}
	if got.Commentary != aiStub.answer {
		t.Fatalf("unexpected commentary: got %q want %q", got.Commentary, aiStub.answer)
	}
	if got.Wines == nil || len(got.Wines) != 1 || got.Wines[0].Name != "Cached Pinot Noir" {
		t.Fatalf("unexpected wine selection payload: %+v", got.Wines)
	}
	assert.Equal(t, "wine", got.Wines[0].AisleNumber)
	assert.Equal(t, "$18.99", got.Wines[0].Price)
	snapshots, err := rio.IngredientsFromCache(t.Context(), wineStylesCacheKey([]string{style}, location, cacheDate))
	require.NoError(t, err)
	assert.Equal(t, cached, snapshots, "retain the entire candidate catalog, including unselected wines")
	if aiStub.recipe.Title != "Roast Chicken" {
		t.Fatalf("expected recipe title %q, got %q", "Roast Chicken", aiStub.recipe.Title)
	}
}

func TestPickAWine_PassesRecipeWineStylesToStaplesService(t *testing.T) {
	t.Parallel()
	aiStub := &captureWineQuestionAIClient{
		answer: "Try one of these bottles.",
		selection: &ai.WineSelection{
			Wines: []ai.Ingredient{
				{ProductID: "pinot", Name: "Pinot Noir"},
			},
			Commentary: "Try one of these bottles.",
		},
	}
	staplesStub := &captureWineStaplesProvider{
		responses: map[string][]ai.InputIngredient{
			"Pinot Noir": {{ProductID: "pinot", Description: "Pinot Noir", AisleNumber: "wine"}},
		},
	}
	rio := IO(cache.NewFileCache(t.TempDir()))
	g := newTestGenerator(t, aiStub, nil, &cachedStaplesService{cache: rio, provider: staplesStub}, nil, nil)

	got, err := pickWine(t.Context(), g.aiClient, g.staples, "wholefoods_10216", ai.Recipe{
		Title:      "Salmon",
		WineStyles: []string{"Pinot Noir"},
	}, time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("PickAWine returned error: %v", err)
	}

	searches := staplesStub.searchTerms()
	wantSearches := []string{"Pinot Noir"}
	if !slices.Equal(searches, wantSearches) {
		t.Fatalf("unexpected wine searches: got %v want %v", searches, wantSearches)
	}
	if got == nil || len(got.Wines) != 1 {
		t.Fatalf("unexpected wine selection: %+v", got)
	}
	assert.Equal(t, "wine", got.Wines[0].AisleNumber)
	if aiStub.recipe.Title != "Salmon" {
		t.Fatalf("expected recipe title %q, got %q", "Salmon", aiStub.recipe.Title)
	}
}

func TestGenerateRecipes_RegenerateIncludesOnlyNewlySavedRecipesInAvoidInstruction(t *testing.T) {
	t.Parallel()
	alreadySaved := ai.Recipe{Title: "Already Saved", Description: "Saved earlier"}
	newlySaved := ai.Recipe{Title: "Newly Saved", Description: "Saved now"}
	dismissed := ai.Recipe{Title: "Dismissed Recipe", Description: "Passed on", ResponseID: "resp-123"}
	newResult := ai.Recipe{Title: "Brand New Dinner", Description: "Fresh idea", ResponseID: "resp-new"}

	aiStub := &captureRegenerateAIClient{
		recipe: &newResult,
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{{
			Cuisine:            "test",
			AnchorIngredient:   "Brand New Dinner",
			Category:           ai.MealCategoryLocal,
			DishFormat:         "test",
			RecipeInstructions: []string{"make it vegetarian"},
		}}, ResponseID: "resp-menu-next"},
	}
	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	g := newTestGenerator(t, aiStub, nil, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, noopstatuswriter{}, nil)

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}
	params.Instructions = "make it vegetarian"
	params.Directive = "Use the store's sale ingredients."
	params.Saved = []ai.Recipe{alreadySaved, newlySaved}
	params.Dismissed = []ai.Recipe{dismissed}
	params.PriorSavedHashes = []string{alreadySaved.ComputeHash()}
	params.PreviousMenuPlanResponseID = "resp-menu-old"

	got, err := g.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}

	wantMenuPlanInstructions := []string{
		"make it vegetarian",
		"Enjoyed and saved so don't repeat: Newly Saved",
		"Passed on Dismissed Recipe",
	}
	wantRecipeInstructions := ai.RecipePlan{
		Cuisine:            "test",
		AnchorIngredient:   "Brand New Dinner",
		Category:           ai.MealCategoryLocal,
		DishFormat:         "test",
		RecipeInstructions: []string{"make it vegetarian"},
	}.Instructions()
	assert.Contains(t, strings.Join(aiStub.instructions, "\n"), "Local: emphasize produce and proteins")
	if !slices.Equal(aiStub.instructions, wantRecipeInstructions) {
		t.Fatalf("unexpected recipe instructions: got %v want %v", aiStub.instructions, wantRecipeInstructions)
	}
	if !slices.Equal(aiStub.menuPlanInstructions, wantMenuPlanInstructions) {
		t.Fatalf("unexpected menu plan instructions: got %v want %v", aiStub.menuPlanInstructions, wantMenuPlanInstructions)
	}
	if aiStub.generateMenuResponseID != "resp-menu-next" {
		t.Fatalf("expected menu plan response ID %q, got %q", "resp-menu-next", aiStub.generateMenuResponseID)
	}
	if aiStub.menuPlanResponseID != "resp-menu-old" {
		t.Fatalf("expected menu plan response ID %q, got %q", "resp-menu-old", aiStub.menuPlanResponseID)
	}
	if aiStub.menuPlanCount != 1 {
		t.Fatalf("expected one replacement plan, got %d", aiStub.menuPlanCount)
	}
	if got == nil || len(got.Recipes) != 3 {
		t.Fatalf("expected regenerated list plus saved recipes, got %+v", got)
	}
	if got.Recipes[0].Title != "Brand New Dinner" || got.Recipes[1].Title != "Already Saved" || got.Recipes[2].Title != "Newly Saved" {
		t.Fatalf("unexpected recipe order after regenerate: %+v", got.Recipes)
	}
}

func TestGenerateRecipes_RegenerateNoReplacementPlansReturnsHelpfulError(t *testing.T) {
	t.Parallel()
	dismissed := ai.Recipe{Title: "Dismissed Recipe", Description: "Passed on", ResponseID: "resp-123"}
	aiStub := &captureRegenerateAIClient{
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{}, ResponseID: "resp-menu-next"},
	}

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	params.Instructions = "make it brighter"
	params.Dismissed = []ai.Recipe{dismissed}
	params.PreviousMenuPlanResponseID = "resp-menu-old"

	g := newTestGenerator(t, aiStub, nil, seededStaples(t, params), noopstatuswriter{}, nil)
	_, err := g.GenerateRecipes(t.Context(), params)
	require.ErrorContains(t, err, "failed to plan recipe replacements: planned 0 replacement recipes")
	require.NotContains(t, err.Error(), "%!w(<nil>)")
}

func TestGenerateRecipes_RegenerateAllowsUserRequestedCountDifferentFromDismissedCount(t *testing.T) {
	t.Parallel()
	dismissed := ai.Recipe{Title: "Dismissed Recipe", Description: "Passed on", ResponseID: "resp-123"}
	newResult := ai.Recipe{Title: "Brand New Dinner", Description: "Fresh idea", ResponseID: "resp-new"}
	aiStub := &captureRegenerateAIClient{
		recipe: &newResult,
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{
			{Cuisine: "test", AnchorIngredient: "Slow Cooker Dinner", DishFormat: "slow cooker"},
			{Cuisine: "test", AnchorIngredient: "Different Pasta", DishFormat: "pasta"},
		}, ResponseID: "resp-menu-next"},
	}

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	params.Instructions = "give me two more recipes, a slow cooker recipe and a different pasta"
	params.Dismissed = []ai.Recipe{dismissed}
	params.PreviousMenuPlanResponseID = "resp-menu-old"

	g := newTestGenerator(t, aiStub, nil, seededStaples(t, params), noopstatuswriter{}, nil)
	got, err := g.GenerateRecipes(t.Context(), params)
	require.NoError(t, err)
	require.Len(t, got.Recipes, 2)
	require.Equal(t, 1, aiStub.menuPlanCount)
	require.Equal(t, "resp-menu-next", aiStub.generateMenuResponseID)
}

func TestGenerateRecipes_RegenerateWithoutMenuPlanResponseIDErrors(t *testing.T) {
	t.Parallel()
	dismissed := ai.Recipe{Title: "Dismissed Recipe", Description: "Passed on", ResponseID: "resp-123"}
	newResult := ai.Recipe{Title: "Brand New Dinner", Description: "Fresh idea", ResponseID: "resp-new"}
	aiStub := &captureRegenerateAIClient{
		recipe: &newResult,
	}

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Date(2026, time.May, 22, 0, 0, 0, 0, time.UTC))
	params.Directive = "Use the store's sale ingredients."
	params.Instructions = "make it brighter"
	params.Dismissed = []ai.Recipe{dismissed}

	g := newTestGenerator(t, aiStub, nil, seededStaples(t, params), noopstatuswriter{}, nil)
	_, err := g.GenerateRecipes(t.Context(), params)
	require.ErrorContains(t, err, "missing previous menu plan response ID for menu")

	if aiStub.createMenuPlanCount != 0 || aiStub.menuPlanCount != 0 {
		t.Fatalf("missing response ID should fail before menu planning calls, got create=%d regenerate=%d", aiStub.createMenuPlanCount, aiStub.menuPlanCount)
	}
}

func TestGenerateRecipes_RegenerateWithOnlySavedRecipesAddsOneRecipeByDefault(t *testing.T) {
	t.Parallel()
	saved := ai.Recipe{Title: "Saved Dinner", Description: "Keep this one"}
	newResult := ai.Recipe{Title: "One More Dinner", Description: "Fresh idea", ResponseID: "resp-new"}
	aiStub := &captureRegenerateAIClient{
		recipe: &newResult,
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{{
			Cuisine:          "test",
			AnchorIngredient: "One More Dinner",
			DishFormat:       "test",
		}}, ResponseID: "resp-menu-next"},
	}

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	params.Instructions = "make the next round brighter"
	params.Saved = []ai.Recipe{saved}
	params.PreviousMenuPlanResponseID = "resp-menu-old"

	g := newTestGenerator(t, aiStub, nil, seededStaples(t, params), noopstatuswriter{}, nil)
	got, err := g.GenerateRecipes(t.Context(), params)
	require.NoError(t, err)
	require.Len(t, got.Recipes, 2)
	require.Equal(t, "One More Dinner", got.Recipes[0].Title)
	require.Equal(t, saved.ComputeHash(), got.Recipes[1].ComputeHash())
	require.Equal(t, 1, aiStub.menuPlanCount)
	require.Equal(t, "resp-menu-old", aiStub.menuPlanResponseID)
}

func TestGenerateRecipes_RegenerateWithNoSelectionsAddsOneRecipeByDefault(t *testing.T) {
	t.Parallel()
	newResult := ai.Recipe{Title: "One More Dinner", Description: "Fresh idea", ResponseID: "resp-new"}
	aiStub := &captureRegenerateAIClient{
		recipe: &newResult,
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{{
			Cuisine:          "test",
			AnchorIngredient: "One More Dinner",
			DishFormat:       "test",
		}}, ResponseID: "resp-menu-next"},
	}

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	params.Instructions = "more recipes"
	params.PreviousMenuPlanResponseID = "resp-menu-old"

	g := newTestGenerator(t, aiStub, nil, seededStaples(t, params), noopstatuswriter{}, nil)
	got, err := g.GenerateRecipes(t.Context(), params)
	require.NoError(t, err)
	require.Len(t, got.Recipes, 1)
	require.Equal(t, "One More Dinner", got.Recipes[0].Title)
	require.Equal(t, 1, aiStub.menuPlanCount)
	require.Equal(t, "resp-menu-old", aiStub.menuPlanResponseID)
}

func TestGenerateRecipes_UsesMenuPlanRecipeInstructionsInsteadOfSendingUserDirectionsToEveryRecipe(t *testing.T) {
	t.Parallel()
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	params.Directive = "Use sale ingredients."
	params.Instructions = "I have some anise."

	aniseRecipe := ai.Recipe{Title: "Anise Chicken", Description: "Uses the anise", ResponseID: "resp-anise"}
	plainRecipe := ai.Recipe{Title: "Plain Pasta", Description: "No anise", ResponseID: "resp-plain"}
	aiStub := &captureGenerateAIClient{
		shoppingList: &ai.ShoppingList{Recipes: []ai.Recipe{aniseRecipe, plainRecipe}},
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{
			{Cuisine: "test", AnchorIngredient: aniseRecipe.Title, DishFormat: "test", Category: ai.MealCategoryDifferent, RecipeInstructions: []string{"Use the user's anise in this recipe."}},
			{Cuisine: "test", AnchorIngredient: plainRecipe.Title, DishFormat: "test", Category: ai.MealCategoryHealthy},
		}, ResponseID: "resp-menu-plan"},
	}
	g := newTestGenerator(t, aiStub, nil, seededStaples(t, params), noopstatuswriter{}, nil)

	got, err := g.GenerateRecipes(t.Context(), params)
	require.NoError(t, err)
	require.Len(t, got.Recipes, 2)
	assert.Equal(t, ai.MealCategoryDifferent, got.Recipes[0].PlanCategory)
	assert.Equal(t, ai.MealCategoryHealthy, got.Recipes[1].PlanCategory)
	require.Len(t, aiStub.generateInstructions, 2)

	for _, instructions := range aiStub.generateInstructions {
		assert.NotContains(t, instructions, "I have some anise.")
		assert.NotContains(t, instructions, params.Directive)
	}

	aniseInstructions := instructionsForAnchor(t, aiStub.generateInstructions, aniseRecipe.Title)
	plainInstructions := instructionsForAnchor(t, aiStub.generateInstructions, plainRecipe.Title)
	assert.Contains(t, strings.Join(aniseInstructions, "\n"), "Different: emphasize lesser-known cuisines")
	assert.Contains(t, strings.Join(plainInstructions, "\n"), "Healthy: emphasize ancient or whole grains")
	assert.Contains(t, aniseInstructions, "User direction for this recipe: Use the user's anise in this recipe.")
	assert.NotContains(t, plainInstructions, "User direction for this recipe: Use the user's anise in this recipe.")
}

func TestGenerateRecipes_SortsMenuPlanIngredientsByGradeThenProductID(t *testing.T) {
	t.Parallel()
	grade := func(score int) *ai.IngredientGrade {
		return &ai.IngredientGrade{Score: score}
	}
	staples := fixedStaplesService{ingredients: []ai.InputIngredient{
		{ProductID: "ungraded"},
		{ProductID: "low", Grade: grade(2)},
		{ProductID: "product-c", Description: "C", Grade: grade(9)},
		{ProductID: "product-b", Description: "B", Grade: grade(7)},
		{ProductID: "product-a", Description: "A", Grade: grade(7)},
		{ProductID: "product-d", Description: "D", Grade: grade(8)},
	}}
	aiStub := &captureGenerateAIClient{}
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	g := newTestGenerator(t, aiStub, nil, staples, noopstatuswriter{}, nil)

	_, err := g.GenerateRecipes(t.Context(), params)
	require.NoError(t, err)
	require.Equal(t, []ai.InputIngredient{
		{ProductID: "product-a", Description: "A", Grade: grade(7)},
		{ProductID: "product-b", Description: "B", Grade: grade(7)},
		{ProductID: "product-d", Description: "D", Grade: grade(8)},
		{ProductID: "product-c", Description: "C", Grade: grade(9)},
	}, aiStub.ingredients)
}

func instructionsForAnchor(t *testing.T, calls [][]string, title string) []string {
	t.Helper()
	for _, instructions := range calls {
		if recipeInstructionsContainAnchor(instructions, title) {
			return instructions
		}
	}
	t.Fatalf("missing generate call for %q in %v", title, calls)
	return nil
}

func TestGenerateRecipes_CritiquesGeneratedRecipes(t *testing.T) {
	t.Parallel()
	generated := []ai.Recipe{
		{Title: "Roast Chicken", Description: "Crisp and simple", Instructions: []string{"Roast the chicken."}, ResponseID: "resp-chicken"},
		{Title: "Pasta Primavera", Description: "Vegetable pasta", Instructions: []string{"Boil pasta.", "Toss with vegetables."}, ResponseID: "resp-pasta"},
	}

	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}

	aiStub := &captureGenerateAIClient{
		shoppingList: &ai.ShoppingList{
			Recipes: generated,
		},
	}
	critiquer := &captureCritiqueService{}
	saver := &captureRecipeSaver{}
	g := newTestGenerator(t, aiStub, critiquer, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, noopstatuswriter{}, saver)

	got, err := g.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if got == nil || len(got.Recipes) != len(generated) {
		t.Fatalf("expected generated recipes, got %+v", got)
	}
	if len(critiquer.recipes) != len(generated) {
		t.Fatalf("expected %d critiques, got %d", len(generated), len(critiquer.recipes))
	}
	critiquedByTitle := map[string]ai.Recipe{}
	for _, recipe := range critiquer.recipes {
		critiquedByTitle[recipe.Title] = recipe
	}
	for _, want := range generated {
		recipe, ok := critiquedByTitle[want.Title]
		if !ok {
			t.Fatalf("expected recipe %q to be critiqued, got %+v", want.Title, critiquer.recipes)
		}
		if recipe.OriginHash != params.Hash() {
			t.Fatalf("expected critiqued recipe to include origin hash %q, got %+v", params.Hash(), recipe)
		}
	}
}

func TestGenerateRecipes_EnrichesGeneratedIngredientsFromCatalogProductID(t *testing.T) {
	t.Parallel()
	generated := []ai.Recipe{
		{
			Title:       "Roast Chicken",
			Description: "Crisp and simple",
			Ingredients: []ai.Ingredient{
				{ProductID: "chicken-1", Name: "Chicken thighs", Quantity: "1 lb", Price: "$99.99"},
				{Name: "Salt", Quantity: "1 tsp"},
			},
			Instructions: []string{"Roast the chicken."},
			ResponseID:   "resp-chicken",
		},
	}

	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	regularPrice := float32(8.99)
	salePrice := float32(6.49)
	require.NoError(t, io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{
		ProductID:    "chicken-1",
		Description:  "Chicken thighs",
		AisleNumber:  "7",
		PriceRegular: &regularPrice,
		PriceSale:    &salePrice,
	}}))

	aiStub := &captureGenerateAIClient{
		shoppingList: &ai.ShoppingList{
			Recipes: generated,
		},
	}
	saver := &captureRecipeSaver{}
	critiquer := &captureCritiqueService{}
	g := newTestGenerator(t, aiStub, critiquer, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, noopstatuswriter{}, saver)

	got, err := g.GenerateRecipes(t.Context(), params)
	require.NoError(t, err)
	require.Len(t, got.Recipes, 1)
	require.Len(t, got.Recipes[0].Ingredients, 2)
	assert.Equal(t, "chicken-1", got.Recipes[0].Ingredients[0].ProductID)
	assert.Equal(t, "7", got.Recipes[0].Ingredients[0].AisleNumber)
	assert.Equal(t, "$6.49", got.Recipes[0].Ingredients[0].Price)
	assert.Empty(t, got.Recipes[0].Ingredients[1].ProductID)
	assert.Empty(t, got.Recipes[0].Ingredients[1].AisleNumber)
	assert.Empty(t, got.Recipes[0].Ingredients[1].Price)

	require.Len(t, saver.recipes, 1)
	assert.Equal(t, "$6.49", saver.recipes[0].Ingredients[0].Price)
	require.Len(t, critiquer.recipes, 1)
	assert.Equal(t, "7", critiquer.recipes[0].Ingredients[0].AisleNumber)
}

type noopstatuswriter = NoProgress

func seededStaples(t *testing.T, params *GeneratorParams) staplesService {
	t.Helper()
	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}
	return &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}
}

func TestGenerateRecipes_RegenerateCritiquesOnlyFreshRecipes(t *testing.T) {
	t.Parallel()
	alreadySaved := ai.Recipe{Title: "Already Saved", Description: "Saved earlier"}
	dismissed := ai.Recipe{Title: "Dismissed Dinner", Description: "Passed on", ResponseID: "resp-123"}
	newResult := ai.Recipe{Title: "Brand New Dinner", Description: "Fresh idea", ResponseID: "resp-new"}

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	params.Saved = []ai.Recipe{alreadySaved}
	params.Dismissed = []ai.Recipe{dismissed}
	params.PreviousMenuPlanResponseID = "resp-menu-old"

	critiquer := &captureCritiqueService{}
	aiStub := &captureRegenerateAIClient{
		recipe: &newResult,
		menuPlan: &ai.MenuPlan{Plans: []ai.RecipePlan{{
			Cuisine:          "test",
			AnchorIngredient: "Brand New Dinner",
			DishFormat:       "test",
		}}},
	}
	g := newTestGenerator(t, aiStub, critiquer, seededStaples(t, params), noopstatuswriter{}, nil)

	got, err := g.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if got == nil || len(got.Recipes) != 2 {
		t.Fatalf("expected regenerated list plus saved recipes, got %+v", got)
	}
	if len(critiquer.recipes) != 1 || critiquer.recipes[0].Title != "Brand New Dinner" {
		t.Fatalf("expected only the newly generated recipe to be critiqued, got %+v", critiquer.recipes)
	}
	if aiStub.createMenuPlanCount != 0 {
		t.Fatalf("expected regeneration not to create a fresh menu plan, got %d calls", aiStub.createMenuPlanCount)
	}
	if aiStub.menuPlanResponseID != "resp-menu-old" {
		t.Fatalf("expected menu plan response ID %q, got %q", "resp-menu-old", aiStub.menuPlanResponseID)
	}
}

func TestGenerateRecipes_RetriesLowScoringGeneratedRecipesOnce(t *testing.T) {
	t.Parallel()
	initial := ai.Recipe{Title: "Weak Dinner", Description: "Needs work", ResponseID: "resp-initial"}
	retried := ai.Recipe{Title: "Better Dinner", Description: "Improved", ResponseID: "resp-retried"}

	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}

	aiStub := &sequenceAIClient{
		generateResponses: []*ai.ShoppingList{{
			Recipes: []ai.Recipe{initial},
		}},
		regenerateResponses: []*ai.Recipe{&retried},
	}
	critiquer := &captureCritiqueService{
		fn: func(recipe ai.Recipe) (*ai.RecipeCritique, error) {
			switch recipe.Title {
			case "Weak Dinner":
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   6,
					Summary:        "Needs a cleaner finish.",
					Strengths:      []string{"solid idea"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "high", Category: "clarity", Detail: "The sauce step is vague."}},
					SuggestedFixes: []string{"clarify when to reduce the sauce"},
				}, nil
			case "Better Dinner":
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   8,
					Summary:        "Ready to cook.",
					Strengths:      []string{"clear direction"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "low", Category: "timing", Detail: "Could shave a minute or two."}},
					SuggestedFixes: []string{"tighten the simmer time"},
				}, nil
			default:
				t.Fatalf("unexpected recipe critique request for %q", recipe.Title)
				return nil, nil
			}
		},
	}

	saver := &captureRecipeSaver{}
	progress := status.NewStore(cacheStore)
	require.NoError(t, progress.Start(t.Context(), params.Hash(), ""))
	g := newTestGenerator(t, aiStub, critiquer, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, progress, saver)

	got, err := g.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	published, progressErr := progress.Meals(t.Context(), got.Plan.Plans)
	require.NoError(t, progressErr)
	require.Len(t, published, 1)
	assert.Equal(t, retried.ComputeHash(), published[0].RecipeHash)
	assert.NotEqual(t, initial.ComputeHash(), published[0].RecipeHash)

	if got == nil || len(got.Recipes) != 1 || got.Recipes[0].Title != "Better Dinner" {
		t.Fatalf("expected retried shopping list, got %+v", got)
	}
	if aiStub.regenerateCalls != 1 {
		t.Fatalf("expected one critique-driven regenerate call, got %d", aiStub.regenerateCalls)
	}
	wantInstructions := []string{
		"Revise recipe. Description should focus on selling the dish not these corrections.",
		"scored 6/10.\n Issues: [clarity/high] The sauce step is vague.\n Suggested fixes: clarify when to reduce the sauce",
	}
	if got := aiStub.regenerateInstructions[0]; !slices.Equal(got, wantInstructions) {
		t.Fatalf("unexpected critique retry instructions: got %v want %v", got, wantInstructions)
	}
	if got := aiStub.regenerateResponseIDs; !slices.Equal(got, []string{"resp-initial"}) {
		t.Fatalf("unexpected critique retry response IDs: got %v", got)
	}
	require.Eventually(t, func() bool {
		return len(critiquer.critiqueRecipes()) == 2
	}, time.Second, time.Millisecond)
	critiquedRecipes := critiquer.critiqueRecipes()
	if got := critiquedRecipes[1].Title; got != "Better Dinner" {
		t.Fatalf("expected retried recipe to be critiqued again, got %q", got)
	}
	if got := saver.titles(); !slices.Equal(got, []string{"Weak Dinner", "Better Dinner"}) {
		t.Fatalf("expected original and retried recipes to be saved, got %v", got)
	}
}

func TestGenerateRecipes_RetryKeepsHighScoringRecipes(t *testing.T) {
	t.Parallel()
	weak := ai.Recipe{Title: "Weak Dinner", Description: "Needs work", ResponseID: "resp-weak"}
	good := ai.Recipe{Title: "Solid Dinner", Description: "Already fine"}
	retried := ai.Recipe{Title: "Better Dinner", Description: "Improved", ResponseID: "resp-retried"}

	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}

	aiStub := &sequenceAIClient{
		generateResponses: []*ai.ShoppingList{{
			Recipes: []ai.Recipe{weak, good},
		}},
		regenerateResponses: []*ai.Recipe{&retried},
	}
	critiquer := &captureCritiqueService{
		fn: func(recipe ai.Recipe) (*ai.RecipeCritique, error) {
			switch recipe.Title {
			case "Weak Dinner":
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   6,
					Summary:        "Needs a cleaner finish.",
					Strengths:      []string{"solid idea"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "high", Category: "clarity", Detail: "The sauce step is vague."}},
					SuggestedFixes: []string{"clarify when to reduce the sauce"},
				}, nil
			case "Solid Dinner", "Better Dinner":
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   8,
					Summary:        "Ready to cook.",
					Strengths:      []string{"clear direction"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "low", Category: "timing", Detail: "Could shave a minute or two."}},
					SuggestedFixes: []string{"tighten the simmer time"},
				}, nil
			default:
				t.Fatalf("unexpected recipe critique request for %q", recipe.Title)
				return nil, nil
			}
		},
	}
	g := newTestGenerator(t, aiStub, critiquer, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, noopstatuswriter{}, nil)

	got, err := g.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if got == nil || len(got.Recipes) != 2 {
		t.Fatalf("expected retried recipe plus preserved good recipe, got %+v", got)
	}
	if got.Recipes[0].Title != "Better Dinner" || got.Recipes[1].Title != "Solid Dinner" {
		t.Fatalf("unexpected recipe order after partial retry: %+v", got.Recipes)
	}
}

func TestGenerateRecipes_DoesNotRetryWhenCritiquesMeetThreshold(t *testing.T) {
	t.Parallel()
	steady := ai.Recipe{Title: "Steady Dinner", Description: "Good enough", ResponseID: "resp-stable"}

	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}

	aiStub := &sequenceAIClient{
		generateResponses: []*ai.ShoppingList{{
			Recipes: []ai.Recipe{steady},
		}},
	}
	g := newTestGenerator(t, aiStub, &captureCritiqueService{}, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, noopstatuswriter{}, nil)

	got, err := g.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if got == nil || len(got.Recipes) != 1 || got.Recipes[0].Title != "Steady Dinner" {
		t.Fatalf("unexpected shopping list: %+v", got)
	}
	if aiStub.regenerateCalls != 0 {
		t.Fatalf("expected no critique-driven regenerate calls, got %d", aiStub.regenerateCalls)
	}
}

type statusCounter struct {
	noopstatuswriter
	status []string
}

func (s *statusCounter) Update(_ context.Context, _, stat string) error {
	s.status = append(s.status, stat)
	return nil
}

func TestGenerateRecipes_WritesStatusStagesForInitialGeneration(t *testing.T) {
	t.Parallel()
	steady := ai.Recipe{Title: "Steady Dinner", Description: "Good enough"}

	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}

	statuses := &statusCounter{}
	g := newTestGenerator(t, &sequenceAIClient{generateResponses: []*ai.ShoppingList{{Recipes: []ai.Recipe{steady}}}}, &captureCritiqueService{}, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, statuses, nil)

	_, err := g.GenerateRecipes(t.Context(), params)
	require.NoError(t, err)
	assert.Equal(t, 3, len(statuses.status), "got statuses %v", statuses.status)
}

func TestGenerateRecipes_RegenerateRetriesLowScoringRecipesOnce(t *testing.T) {
	t.Parallel()
	alreadySaved := ai.Recipe{Title: "Already Saved", Description: "Saved earlier"}
	dismissed := ai.Recipe{Title: "Original Dinner", Description: "Original", ResponseID: "resp-original"}
	initial := ai.Recipe{Title: "Needs Work Dinner", Description: "First pass", ResponseID: "resp-first-pass"}
	retried := ai.Recipe{Title: "Ready Dinner", Description: "Second pass", ResponseID: "resp-second-pass"}

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	params.Instructions = "make it vegetarian"
	params.Saved = []ai.Recipe{alreadySaved}
	params.Dismissed = []ai.Recipe{dismissed}
	params.PreviousMenuPlanResponseID = "resp-menu-original"

	aiStub := &sequenceAIClient{
		plannedRecipes:      []ai.Recipe{initial},
		menuPlanResponses:   []*ai.MenuPlan{{Plans: []ai.RecipePlan{{AnchorIngredient: initial.Title, Category: ai.MealCategoryFancy, AllowAlcoholicPairings: true}}, ResponseID: "resp-menu-plan"}},
		regenerateResponses: []*ai.Recipe{&retried},
	}
	critiquer := &captureCritiqueService{
		fn: func(recipe ai.Recipe) (*ai.RecipeCritique, error) {
			switch recipe.Title {
			case "Needs Work Dinner":
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   5,
					Summary:        "Too loose for a weeknight cook.",
					Strengths:      []string{"promising flavors"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "medium", Category: "timing", Detail: "Cooking times are inconsistent."}},
					SuggestedFixes: []string{"make the timing consistent"},
				}, nil
			case "Ready Dinner":
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   8,
					Summary:        "Clear and usable.",
					Strengths:      []string{"better pacing"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "low", Category: "presentation", Detail: "Could add garnish detail."}},
					SuggestedFixes: []string{"mention a finishing garnish"},
				}, nil
			default:
				t.Fatalf("unexpected recipe critique request for %q", recipe.Title)
				return nil, nil
			}
		},
	}
	g := newTestGenerator(t, aiStub, critiquer, seededStaples(t, params), noopstatuswriter{}, nil)

	images := make(chan ai.Recipe, 2)
	g.postJobs = recipeImageStarterFunc(func(_ context.Context, recipe ai.Recipe) { images <- recipe })
	got, err := g.GenerateRecipes(t.Context(), params)
	require.Len(t, images, 1, "only the final replacement needs a new image")
	assert.Equal(t, "Ready Dinner", (<-images).Title)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if got == nil || len(got.Recipes) != 2 {
		t.Fatalf("expected regenerated list plus saved recipe, got %+v", got)
	}
	if got.Recipes[0].Title != "Ready Dinner" || got.Recipes[1].Title != "Already Saved" {
		t.Fatalf("unexpected recipe order after critique retry: %+v", got.Recipes)
	}
	assert.Equal(t, ai.MealCategoryFancy, got.Recipes[0].PlanCategory)
	require.NoError(t, uuid.Validate(got.Plan.Plans[0].GenerationID))
	assert.Equal(t, got.Plan.Plans[0].GenerationID, got.Recipes[0].GenerationID)
	if got.Recipes[0].ParentHash != initial.ComputeHash() {
		t.Fatalf("expected retried recipe to point to the first-pass recipe, got %+v", got.Recipes[0])
	}
	if got := aiStub.menuPlanResponseIDs; !slices.Equal(got, []string{"resp-menu-original"}) {
		t.Fatalf("unexpected menu plan response IDs: got %v", got)
	}
	if got := aiStub.menuPlanCounts; !slices.Equal(got, []int{1}) {
		t.Fatalf("unexpected menu plan counts: got %v", got)
	}
	if aiStub.regenerateCalls != 1 {
		t.Fatalf("expected one critique retry, got %d calls", aiStub.regenerateCalls)
	}
	if got := aiStub.generateMenuResponseIDs; !slices.Equal(got, []string{"resp-menu-plan"}) {
		t.Fatalf("unexpected replacement menu response IDs: got %v", got)
	}
	if got := aiStub.regenerateResponseIDs; !slices.Equal(got, []string{"resp-first-pass"}) {
		t.Fatalf("unexpected regenerate response IDs: got %v", got)
	}
	wantRetryInstructions := []string{
		"Revise recipe. Description should focus on selling the dish not these corrections.",
		"scored 5/10.\n Issues: [timing/medium] Cooking times are inconsistent.\n Suggested fixes: make the timing consistent",
	}
	if got := aiStub.regenerateInstructions[0]; !slices.Equal(got, wantRetryInstructions) {
		t.Fatalf("unexpected critique retry instructions: got %v want %v", got, wantRetryInstructions)
	}
}

func TestGenerateRecipes_CritiqueRetryPointsToImmediateParent(t *testing.T) {
	t.Parallel()
	dismissed := ai.Recipe{Title: "Original Dinner", Description: "Original", ResponseID: "resp-original"}
	firstPass := ai.Recipe{Title: "First Pass Dinner", Description: "Needs work", ResponseID: "resp-first-pass"}
	retried := ai.Recipe{Title: "Second Pass Dinner", Description: "Improved", ResponseID: "resp-second-pass"}

	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	params.Instructions = "make it fresher"
	params.Dismissed = []ai.Recipe{dismissed}
	params.PreviousMenuPlanResponseID = "resp-menu-original"

	aiStub := &sequenceAIClient{
		generateResponses: []*ai.ShoppingList{{
			Recipes: []ai.Recipe{firstPass},
		}},
		regenerateResponses: []*ai.Recipe{&retried},
	}
	critiquer := &captureCritiqueService{
		fn: func(recipe ai.Recipe) (*ai.RecipeCritique, error) {
			if recipe.Title == "First Pass Dinner" {
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   6,
					Summary:        "Needs revision.",
					Strengths:      []string{"good bones"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "medium", Category: "clarity", Detail: "Need clearer steps."}},
					SuggestedFixes: []string{"clarify the steps"},
				}, nil
			}
			return &ai.RecipeCritique{
				SchemaVersion:  "recipe-critique-v1",
				OverallScore:   8,
				Summary:        "Ready to cook.",
				Strengths:      []string{"clear direction"},
				Issues:         []ai.RecipeCritiqueIssue{{Severity: "low", Category: "timing", Detail: "Minor timing cleanup."}},
				SuggestedFixes: []string{"tighten the simmer time"},
			}, nil
		},
	}
	g := newTestGenerator(t, aiStub, critiquer, seededStaples(t, params), noopstatuswriter{}, nil)

	got, err := g.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if got == nil || len(got.Recipes) != 1 {
		t.Fatalf("expected one retried recipe, got %+v", got)
	}
	if got.Recipes[0].ParentHash != firstPass.ComputeHash() {
		t.Fatalf("expected retried recipe parent hash %q, got %q", firstPass.ComputeHash(), got.Recipes[0].ParentHash)
	}
}

func TestGenerateRecipes_CritiqueRetryMatchesParentByTitleWords(t *testing.T) {
	t.Parallel()
	firstPassChicken := ai.Recipe{Title: "Lemon Chicken Pasta", Description: "Needs work", ResponseID: "resp-chicken"}
	firstPassTacos := ai.Recipe{Title: "Spicy Bean Tacos", Description: "Needs work", ResponseID: "resp-tacos"}
	retriedTacos := ai.Recipe{Title: "Weeknight Bean Tacos", Description: "Improved", ResponseID: "resp-retried-tacos"}
	retriedChicken := ai.Recipe{Title: "Bright Lemon Chicken Pasta", Description: "Improved", ResponseID: "resp-retried-chicken"}

	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}

	aiStub := &sequenceAIClient{
		generateResponses: []*ai.ShoppingList{{
			Recipes: []ai.Recipe{firstPassChicken, firstPassTacos},
		}},
		regenerateResponses: []*ai.Recipe{&retriedChicken, &retriedTacos},
	}
	critiquer := &captureCritiqueService{
		fn: func(recipe ai.Recipe) (*ai.RecipeCritique, error) {
			switch recipe.Title {
			case "Lemon Chicken Pasta", "Spicy Bean Tacos":
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   6,
					Summary:        "Needs revision.",
					Strengths:      []string{"good idea"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "medium", Category: "clarity", Detail: "Needs cleaner steps."}},
					SuggestedFixes: []string{"clarify the method"},
				}, nil
			default:
				return &ai.RecipeCritique{
					SchemaVersion:  "recipe-critique-v1",
					OverallScore:   8,
					Summary:        "Ready to cook.",
					Strengths:      []string{"clear direction"},
					Issues:         []ai.RecipeCritiqueIssue{{Severity: "low", Category: "timing", Detail: "Minor cleanup only."}},
					SuggestedFixes: []string{"tighten the timing"},
				}, nil
			}
		},
	}
	g := newTestGenerator(t, aiStub, critiquer, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, noopstatuswriter{}, nil)

	got, err := g.GenerateRecipes(t.Context(), params)
	if err != nil {
		t.Fatalf("GenerateRecipes returned error: %v", err)
	}
	if got == nil || len(got.Recipes) != 2 {
		t.Fatalf("expected two retried recipes, got %+v", got)
	}
	if got.Recipes[0].ParentHash != firstPassChicken.ComputeHash() {
		t.Fatalf("expected chicken retry to match chicken parent, got %+v", got.Recipes[0])
	}
	if got.Recipes[1].ParentHash != firstPassTacos.ComputeHash() {
		t.Fatalf("expected tacos retry to match tacos parent, got %+v", got.Recipes[1])
	}
}

func TestGenerateRecipes_RetriesAtMostOnceEvenIfRetryStillScoresLow(t *testing.T) {
	t.Parallel()
	initial := ai.Recipe{Title: "First Try", Description: "Low score", ResponseID: "resp-one"}
	retried := ai.Recipe{Title: "Second Try", Description: "Still low", ResponseID: "resp-two"}

	cacheStore := cache.NewFileCache(t.TempDir())
	io := IO(cacheStore)
	params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
	if err := io.SaveIngredients(t.Context(), params.LocationHash(), []ai.InputIngredient{{ProductID: "chicken-1", Description: "Chicken"}}); err != nil {
		t.Fatalf("failed to seed ingredients cache: %v", err)
	}

	aiStub := &sequenceAIClient{
		generateResponses: []*ai.ShoppingList{{
			Recipes: []ai.Recipe{initial},
		}},
		regenerateResponses: []*ai.Recipe{&retried},
	}
	critiquer := &captureCritiqueService{
		fn: func(recipe ai.Recipe) (*ai.RecipeCritique, error) {
			return &ai.RecipeCritique{
				SchemaVersion:  "recipe-critique-v1",
				OverallScore:   6,
				Summary:        "Still not ready.",
				Strengths:      []string{"salvageable"},
				Issues:         []ai.RecipeCritiqueIssue{{Severity: "high", Category: "cookability", Detail: "The method still has gaps."}},
				SuggestedFixes: []string{"rewrite the method more clearly"},
			}, nil
		},
	}
	g := newTestGenerator(t, aiStub, critiquer, &cachedStaplesService{cache: io, grader: ingredientgrading.NewManager(nil, nil, nil)}, noopstatuswriter{}, nil)

	got, err := g.GenerateRecipes(t.Context(), params)
	require.NoError(t, err)
	require.Len(t, got.Recipes, 1)
	assert.Equal(t, "Second Try", got.Recipes[0].Title)
	if aiStub.regenerateCalls != 1 {
		t.Fatalf("expected exactly one critique-driven retry, got %d", aiStub.regenerateCalls)
	}
}

func TestNewlySaved(t *testing.T) {
	t.Parallel()
	foo := ai.Recipe{Title: "foo", Description: "blah"}
	salmon := ai.Recipe{Title: "Salmon", Description: "previusly saved"}
	hash := foo.ComputeHash()

	got := newlySaved(
		[]ai.Recipe{foo, salmon, salmon},
		[]string{hash},
	)

	want := []string{salmon.Title}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected saved avoid instruction: got %q want %q", got, want)
	}
}

func TestGenerateRecipesPublishesDraftBeforeCritique(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "initial", true: "replacement"}[replacement], func(t *testing.T) {
			params := DefaultParams(&locations.Location{ID: "70004001", Name: "Store"}, time.Now())
			if replacement {
				params.PreviousMenuPlanResponseID = "previous-menu"
			}
			initial := ai.Recipe{Title: "First dinner", ResponseID: "first-response"}
			revised := ai.Recipe{Title: "Revised dinner", ResponseID: "revised-response"}
			store := cache.NewInMemoryCache()
			progress := status.NewStore(store)
			saver := IO(store)
			require.NoError(t, progress.Start(t.Context(), params.Hash(), ""))
			critiquer := &captureCritiqueService{fn: func(recipe ai.Recipe) (*ai.RecipeCritique, error) {
				if recipe.Title == initial.Title {
					menu, err := saver.menuPlanFromCache(t.Context(), params.Hash())
					if err != nil {
						return nil, err
					}
					published, err := progress.Meals(t.Context(), menu.Plans)
					assert.NoError(t, err)
					if assert.Len(t, published, 1) {
						assert.Equal(t, recipe.ComputeHash(), published[0].RecipeHash)
						assert.False(t, published[0].Reviewed)
					}
					persisted, err := saver.SingleFromCache(t.Context(), recipe.ComputeHash())
					assert.NoError(t, err)
					assert.NotNil(t, persisted)
					return &ai.RecipeCritique{OverallScore: 1}, nil
				}
				return &ai.RecipeCritique{OverallScore: 10}, nil
			}}
			client := &sequenceAIClient{generateResponses: []*ai.ShoppingList{{Recipes: []ai.Recipe{initial}}}, regenerateResponses: []*ai.Recipe{&revised}}
			g := newTestGenerator(t, client, critiquer, seededStaples(t, params), progress, saver)
			list, err := g.GenerateRecipes(t.Context(), params)
			require.NoError(t, err)
			published, err := progress.Meals(t.Context(), list.Plan.Plans)
			require.NoError(t, err)
			require.Len(t, published, 1)
			assert.Equal(t, revised.ComputeHash(), published[0].RecipeHash)
			assert.True(t, published[0].Reviewed)
		})
	}
}

func TestRegenerateRecipeRunsCompletionWithoutPersisting(t *testing.T) {
	for _, failCompletion := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "completion failure"}[failCompletion], func(t *testing.T) {
			p := DefaultParams(&locations.Location{ID: "70100023", Name: "Store"}, time.Now())
			replacement := &ai.Recipe{Title: "Replacement", ResponseID: "response"}
			saver := &captureRecipeSaver{}
			client := &sequenceAIClient{regenerateResponses: []*ai.Recipe{replacement}}
			g := newTestGenerator(t, client, nil, nil, nil, saver)
			failure := errors.New("completion failed")
			completed := false
			g.postJobs = postRecipeFunc(func(_ context.Context, recipe ai.Recipe, location string, date time.Time) error {
				completed = true
				assert.Equal(t, *replacement, recipe)
				assert.Equal(t, p.Location.ID, location)
				assert.True(t, p.Date.Equal(date))
				if failCompletion {
					return failure
				}
				return nil
			})
			got, err := g.RegenerateRecipe(t.Context(), p, []string{"make it vegetarian"}, ai.ResponseRef{ID: "previous"}, nil)
			if failCompletion {
				require.ErrorIs(t, err, failure)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				assert.Equal(t, replacement, got)
			}
			assert.True(t, completed)
			assert.Empty(t, saver.recipes, "the controller owns persistence after setting provenance")
		})
	}
}

func TestMockRegenerationLeavesPersistenceToController(t *testing.T) {
	saver := &captureRecipeSaver{}
	generator := NewMockGenerator(saver, &captureCritiqueService{}, noopstatuswriter{}, noopRecipeImages{})
	p := DefaultParams(&locations.Location{ID: "70100023", Name: "Store"}, time.Now())
	recipe, err := generator.RegenerateRecipe(t.Context(), p, []string{"make it vegetarian"}, ai.ResponseRef{ID: "previous"}, nil)
	require.NoError(t, err)
	require.NotNil(t, recipe)
	assert.Empty(t, saver.recipes)
}

func TestGenerateRecipes_SavesPendingMealsWithoutRestartingTheirWorkers(t *testing.T) {
	ctx := t.Context()
	p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
	p.PreviousMenuPlanResponseID = "prior"
	p.Pending = []ai.RecipePlan{{GenerationID: "pending", DishFormat: "Soup"}}
	store := cache.NewInMemoryCache()
	rio, progress := IO(store), status.NewStore(store)
	require.NoError(t, progress.Start(ctx, p.Hash(), ""))
	require.NoError(t, progress.RecipeFailed(ctx, "pending", errors.New("original worker failed")))
	client := &sequenceAIClient{
		generateResponses: []*ai.ShoppingList{{Recipes: []ai.Recipe{{Title: "New dinner"}}}},
	}
	g := newTestGenerator(t, client, &captureCritiqueService{}, fixedStaplesService{}, progress, rio)
	list, err := g.GenerateRecipes(ctx, p)
	require.NoError(t, err)
	require.Len(t, list.Recipes, 1)
	require.Len(t, client.generateInstructions, 1)
	saved, err := rio.menuPlanFromCache(ctx, p.Hash())
	require.NoError(t, err)
	require.Len(t, saved.Plans, 2)
	assert.Equal(t, list.Recipes[0].GenerationID, saved.Plans[0].GenerationID)
	assert.Equal(t, p.Pending[0], saved.Plans[1])
	assert.Equal(t, saved, list.Plan)
	meals, err := progress.Meals(ctx, saved.Plans)
	require.NoError(t, err)
	assert.True(t, meals[0].Reviewed)
	assert.Equal(t, "original worker failed", meals[1].Error)
}

type failedPlanSaver struct{ noopRecipeSaver }

func (failedPlanSaver) saveMenuPlan(context.Context, string, *ai.MenuPlan) (*ai.MenuPlan, error) {
	return nil, errors.New("plan storage unavailable")
}

func TestGenerateRecipes_StoredMenuDrivesWorkers(t *testing.T) {
	for _, action := range []string{"initial", "regenerate"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			p := DefaultParams(&locations.Location{ID: "70000123"}, time.Now())
			p.Directive = "Prefer fresh herbs."
			if action == "regenerate" {
				p.PreviousMenuPlanResponseID = "prior"
			}
			cacheStore := cache.NewInMemoryCache()
			rio, progress := IO(cacheStore), status.NewStore(cacheStore)
			require.NoError(t, progress.Start(ctx, p.Hash(), ""))
			client := &sequenceAIClient{generateResponses: []*ai.ShoppingList{{Recipes: []ai.Recipe{{Title: "Soup"}, {Title: "Pasta"}}}}}
			staples := fixedStaplesService{ingredients: []ai.InputIngredient{{ProductID: "ungraded", AisleNumber: "7"}}}
			g := newTestGenerator(t, client, &captureCritiqueService{}, staples, progress, failedPlanSaver{})
			list, err := g.GenerateRecipes(ctx, p)
			require.ErrorContains(t, err, "plan storage unavailable")
			assert.Nil(t, list)
			_, err = rio.menuPlanFromCache(ctx, p.Hash())
			require.ErrorIs(t, err, cache.ErrNotFound)
			assert.Empty(t, client.generateInstructions)

			winner := &ai.MenuPlan{ResponseID: "winner", Plans: []ai.RecipePlan{{GenerationID: "pasta", AnchorIngredient: "Pasta"}, {GenerationID: "soup", AnchorIngredient: "Soup"}}}
			require.NoError(t, progress.Plan(ctx, p.Hash(), winner.Plans))
			_, err = rio.saveMenuPlan(ctx, p.Hash(), winner)
			require.NoError(t, err)
			client.generateResponses = []*ai.ShoppingList{{Recipes: []ai.Recipe{
				{Title: "Soup", Ingredients: []ai.Ingredient{{ProductID: "ungraded"}}},
				{Title: "Pasta"},
			}}}
			g.saver = rio
			list, err = g.GenerateRecipes(ctx, p)
			require.NoError(t, err)
			assert.Equal(t, winner, list.Plan)
			require.Len(t, list.Recipes, 2)
			for i, plan := range winner.Plans {
				assert.Equal(t, plan.GenerationID, list.Recipes[i].GenerationID)
			}
			assert.Equal(t, "Pasta", list.Recipes[0].Title)
			assert.Equal(t, "Soup", list.Recipes[1].Title)
			assert.Equal(t, []string{"winner", "winner"}, client.generateMenuResponseIDs)
			instructions := instructionsForAnchor(t, client.generateInstructions, "Soup")
			require.Len(t, list.Recipes[1].Ingredients, 1)
			assert.Equal(t, "7", list.Recipes[1].Ingredients[0].AisleNumber)
			assert.Equal(t, winner.Plans[1].Instructions(), instructions)
		})
	}
}

func TestMockAddsOneMealWithoutReprocessingSavedRecipes(t *testing.T) {
	saver := &captureRecipeSaver{}
	generator := NewMockGenerator(saver, &captureCritiqueService{}, noopstatuswriter{}, noopRecipeImages{})
	p := DefaultParams(&locations.Location{ID: "70100023"}, time.Now())
	p.Saved = []ai.Recipe{{Title: "Soup"}, {Title: "Salad"}, {Title: "Stew"}}
	list, err := generator.GenerateRecipes(t.Context(), p)
	require.NoError(t, err)
	require.Len(t, list.Recipes, 4)
	assert.Equal(t, p.Saved, list.Recipes[1:])
	assert.Len(t, saver.recipes, 1)
}
