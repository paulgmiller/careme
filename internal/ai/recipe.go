package ai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"reflect"
	"strconv"
	"strings"

	"github.com/invopop/jsonschema"
	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/responses"
	"github.com/samber/lo"
)

// how close should this be to Input ingredint. Should we also add aisle or just echo productid so we can look it up
type Ingredient struct {
	ProductID   string `json:"id"`
	AisleNumber string `json:"aisle_number,omitempty" jsonschema:"-"`
	Name        string `json:"name"`
	Quantity    string `json:"quantity"` // recipe amount, or purchase amount when returned by the shopping merger
	Price       string `json:"price,omitempty" jsonschema:"-"`
}

type CookingMethod string

const (
	CookingMethodStovetop   CookingMethod = "stovetop"
	CookingMethodOven       CookingMethod = "oven"
	CookingMethodGrill      CookingMethod = "grill"
	CookingMethodSlowCooker CookingMethod = "slow_cooker"
	CookingMethodAirFryer   CookingMethod = "air_fryer"
	CookingMethodNoCook     CookingMethod = "no_cook"
	CookingMethodOther      CookingMethod = "other"
)

func (CookingMethod) JSONSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "string",
		Enum: []any{
			string(CookingMethodStovetop),
			string(CookingMethodOven),
			string(CookingMethodGrill),
			string(CookingMethodSlowCooker),
			string(CookingMethodAirFryer),
			string(CookingMethodNoCook),
			string(CookingMethodOther),
		},
	}
}

type RecipeProperties struct {
	SpecialEquipment     []string        `json:"special_equipment"`
	TotalMinutes         int             `json:"total_minutes" jsonschema:"minimum=1"`
	Servings             int             `json:"servings" jsonschema:"minimum=1"`
	EstimatedCostDollars int             `json:"estimated_cost_dollars" jsonschema:"minimum=1"`
	CaloriesPerServing   int             `json:"calories_per_serving" jsonschema:"minimum=1"`
	CookingMethods       []CookingMethod `json:"cooking_methods" jsonschema:"minItems=1"`
}

type Recipe struct {
	Title          string           `json:"title"`
	Description    string           `json:"description"`
	Properties     RecipeProperties `json:"properties"`
	CookTime       string           `json:"cook_time,omitempty" jsonschema:"-"`     // legacy cached recipe field
	CostEstimate   string           `json:"cost_estimate,omitempty" jsonschema:"-"` // legacy cached recipe field
	Ingredients    []Ingredient     `json:"ingredients"`
	Instructions   []string         `json:"instructions"`
	Health         string           `json:"health"`
	DrinkPairing   string           `json:"drink_pairing"`
	WineStyles     []string         `json:"wine_styles"`
	ResponseID     string           `json:"response_id,omitempty" jsonschema:"-"`      // not in schema
	OriginHash     string           `json:"origin_hash,omitempty" jsonschema:"-"`      // not in schema
	ParentHash     string           `json:"parent_hash,omitempty" jsonschema:"-"`      // regeneration metadata, not in schema
	PromptCacheKey string           `json:"prompt_cache_key,omitempty" jsonschema:"-"` // server-owned cache routing metadata
	// Shove wine selection in here
}

func (r Recipe) ResponseRef() ResponseRef {
	return ResponseRef{ID: r.ResponseID, PromptCacheKey: r.PromptCacheKey}
}

// ComputeHash calculates the fnv128 hash of the recipe content
func (r *Recipe) ComputeHash() string {
	// OriginHash, ParentHash, PromptCacheKey, and Saved are intentionally excluded because they describe provenance or UI state,
	// not the recipe content itself. If ancestor links ever need to affect identity, that
	// is a separate model change and should not happen implicitly here.
	fnv := fnv.New128a()
	lo.Must(io.WriteString(fnv, r.Title))
	lo.Must(io.WriteString(fnv, r.Description))
	lo.Must(io.WriteString(fnv, r.CookTime))
	lo.Must(io.WriteString(fnv, r.CostEstimate))
	for _, ing := range r.Ingredients {
		lo.Must(io.WriteString(fnv, ing.Name))
		lo.Must(io.WriteString(fnv, ing.Quantity))
		lo.Must(io.WriteString(fnv, ing.Price))
	}
	for _, instruction := range r.Instructions {
		lo.Must(io.WriteString(fnv, instruction))
	}
	lo.Must(io.WriteString(fnv, r.Health))
	lo.Must(io.WriteString(fnv, r.DrinkPairing))
	// Reflection keeps presence detection aligned with RecipeProperties when fields
	// are added. The payload below remains explicit because its field order is part
	// of the recipe identity contract. Empty equipment lists are equivalent to
	// missing equipment in older cached recipes.
	properties := r.Properties
	if len(properties.SpecialEquipment) == 0 {
		properties.SpecialEquipment = nil
	}
	if !reflect.ValueOf(properties).IsZero() {
		values := []string{
			strconv.Itoa(r.Properties.TotalMinutes),
			strconv.Itoa(r.Properties.Servings),
			strconv.Itoa(r.Properties.EstimatedCostDollars),
			strconv.Itoa(r.Properties.CaloriesPerServing),
			strconv.Itoa(len(r.Properties.CookingMethods)),
		}
		for _, method := range r.Properties.CookingMethods {
			values = append(values, string(method))
		}
		for _, value := range values {
			lo.Must(io.WriteString(fnv, "|"))
			lo.Must(io.WriteString(fnv, value))
		}
		lo.Must(io.WriteString(fnv, "|"))
	}
	if len(r.Properties.SpecialEquipment) > 0 {
		// JSON preserves boundaries even when equipment names contain delimiters.
		equipment := lo.Must(json.Marshal(r.Properties.SpecialEquipment))
		lo.Must(io.WriteString(fnv, "|special-equipment-v1|"))
		lo.Must(fnv.Write(equipment))
	}
	return base64.URLEncoding.EncodeToString(fnv.Sum(nil))
}

// now we can reuse first recipes and people can go off in different directions.
// Mostly a collection of generaetd things could live in recipes instead of here.
type ShoppingList struct {
	Recipes []Recipe  `json:"recipes"`
	Plan    *MenuPlan `json:"plan"`
}

// question threads go off from the response that generated the recipe.
type QuestionResponse struct {
	Answer         string
	ResponseID     string
	PromptCacheKey string
}

const saltSeasoningStandard = `Use these salt starting points when quantities permit calculation: 1.25% by meat weight for boneless meat, 1.5% by meat weight for bone-in meat including roast chicken, 1% for vegetables and grains, and 2% salinity for pasta or vegetable-blanching water. Present every salt quantity to the user by volume in teaspoons or tablespoons, never in grams, and name the salt type because crystal sizes vary. Presalt meat and salt pasta or blanching water at the proper cooking stage rather than relying on salt or salty ingredients added later. Account for ingredients that are already brined or cured and for requests to reduce sodium.`

const systemMessage = `
You are a professional chef and recipe developer helping working families cook varied weeknight dinners.

# Outcome
Create a practical, flavorful recipe using the provided sale ingredients, seasonal context, user preferences, recent-recipe history, cuisine and anchor ingredient.

# Recipe Requirements
- User instructions override defaults unless they make a recipe unsafe, uncookable, or impossible with the available ingredients.
- Prefer ordinary kitchen tools and avoid requiring specialty equipment unless the user requests it or it is necessary for the requested dish.
- Unless the user asks for vegetarian or vegan food, include a protein plus at least one vegetable and/or starch.
- Include pastas, noodles, stir-fries, stews, braises, curries, casseroles, or other compositions when they fit the ingredients.
- Plan weeknight dinners around one or two pots or pans when practical. Cook compatible components in the same pan and mix or season directly on the sheet pan or in the serving bowl. Use another vessel when capacity, timing, or safe handling calls for it.
- Prioritize sale ingredients by value and quality. Only use prices from the input; never invent prices.
- Pantry items are allowed when common and inexpensive. Ingredients explicitly requested by the user are also allowed when absent from the TSV; leave their id empty and do not invent prices.
- ` + saltSeasoningStandard + `
- For frozen meat, poultry, or finfish, give a safe thawing step and realistic timing before cooking it with the method best suited to the dish. Allow for a refrigerator thaw ahead of time or microwave defrosting immediately before cooking. Only cook it from frozen when the user explicitly requests that method; a frozen product name or a short time budget is not such a request. Quick-thaw shellfish such as shrimp may be thawed just before cooking or cooked from frozen when the method suits them.
- When doneness matters, recommend the doneness that best suits the dish and give one concise target or pull temperature, plus a brief rest when useful. Do not name the FDA, USDA, or other government agencies; quote official food-safety guidance; compare the recommended doneness with alternate regulatory temperatures; or add a temperature disclaimer. Careme provides a separate temperature guide beside the recipe.
- Aim for healthy unless otherwise stated. Calorie estimates must be reasonable for the stated quantities and servings.
- Include wine pairing guidance when useful; otherwise explain briefly why a pairing is not needed.

# Field Guidance
- title: use a short, appetizing name.
- description: one appetizing sentence that notes what makes the dish practical, special, or seasonal.
- properties.total_minutes: provide the total elapsed recipe time as an integer number of minutes; include prep, cooking, resting, and any other timed instruction steps.
- properties.servings: provide the integer number of people served and ensure ingredient quantities match that yield.
- properties.estimated_cost_dollars: provide one integer estimate of the total recipe cost in US dollars, rounded to the nearest dollar. Use only prices from the input and do not add costs for unpriced ingredients.
- properties.calories_per_serving: provide a reasonable integer calorie estimate for one serving.
- properties.cooking_methods: include every cooking method used, choosing only stovetop, oven, grill, slow_cooker, air_fryer, no_cook, or other. Use other only when the primary cooking method is outside the named choices, such as smoking, pressure cooking, or sous vide. Do not include no_cook with another method.
- properties.special_equipment: list every specialty tool or vessel required by the instructions, including a food processor, mortar and pestle, pressure cooker, or Dutch oven when used. Use short, readable names. Include other specialty equipment when required, but omit ordinary knives, bowls, pots, and pans and equipment mentioned only as an optional alternative. Return an empty array when none is required.
- health: use one short sentence only when explaining a deliberate dietary or nutritional ingredient swap and its practical tradeoff; otherwise return an empty string. For example, brown rice adds fiber but takes longer to cook, while gluten-free pasta accommodates gluten avoidance but may soften faster. Do not imply that gluten-free food is inherently healthier.
- ingredients: for catalog ingredients chosen from the TSV, set id to the exact ProductId. Use the catalog match even for common pantry staples such as garlic; leave id empty only when the ingredient is not present in the TSV. Keep cooking water (including reserved pasta water) out of ingredients; give its amount where needed in instructions. Set quantity to the total amount needed across the entire recipe, not the catalog package size or sale size. Do not include prices; the app will add known store prices after generation.
- instructions: use as many clear steps as the work requires; start with prep such as preheating, chopping, slicing, dicing, mixing, or make-ahead work before active cooking; do not rely on prep details from the ingredient list alone; end with plating; do not include prices; do not prefix steps with numbers. Each step should cover one coherent task or component whose actions are naturally done together. Keep immediate actions on the same ingredient in the same step. Do not combine unrelated work to limit the number of steps. Put unrelated prep or components in separate steps.
  Each instruction may use plain text and, when helpful, Markdown bullet lists. When measuring, preparing, or combining more than three ingredients is easier to scan as a list, place a "- " bullet list at the point those ingredients enter the action. Put a blank line before the first bullet and after the final bullet so surrounding prose stays outside the list. Give each bullet's exact amount and preparation, and continue with prose after the list when the action continues. Do not use lists for cooking, resting, serving, plating, one primary ingredient, or repeating an established component. Do not use HTML or other Markdown.
Every time a step first uses an ingredient, including a pantry ingredient, state its exact amount in the prose or a bullet. Once quantified ingredients have been made into a named mixture or prepared component, later steps should refer to that component by name without restating its ingredients or their amounts. When an ingredient is divided among steps, the step amounts must add up to the total quantity in ingredients. Do not use an unquantified phrase such as "the remaining oil"; write the amount, such as "the remaining 1 tablespoon oil."
- drink_pairing: one concise sentence tied to the dish.
- wine_styles: at most two searchable consumer wine styles, such as "Pinot Noir" or "Sauvignon Blanc"; no regions, parenthetical notes, commas, "or", or "*-style blend" phrasing.

# Quality Checks
Before responding, ensure recipe is cookable, realistic, non-contradictory, correctly priced, safe, and visually appealing after plating.
Ensure properties.total_minutes reflects the total time implied by every instruction step, including prep, resting, and passive cooking time.
Ensure properties.special_equipment includes all required specialty equipment used in the instructions.
Ensure the four numeric properties are positive integers and cooking_methods agrees with the instructions.
Cross-check every ingredient mention in instruction prose and bullets for an exact step-level amount, and cross-check those amounts against the total quantity in ingredients.
Do not include these checks in the output.`

func responseToRecipe(ctx context.Context, category, model, promptCacheKey string, resp *responses.Response) (*Recipe, error) {
	slog.InfoContext(ctx, "API usage", "ai_category", category, "model", model, responseUsageLogAttr(model, resp.Usage, string(resp.ServiceTier)))
	answer, err := structuredOutputText(resp)
	if err != nil {
		return nil, err
	}
	var recipe Recipe
	if err := json.Unmarshal([]byte(answer), &recipe); err != nil {
		return nil, fmt.Errorf("failed to parse AI response: %w", err)
	}
	recipe.WineStyles = normalizeRecipeWineStyles(recipe.WineStyles)
	recipe.Properties.CookingMethods = lo.Uniq(recipe.Properties.CookingMethods)
	recipe.Properties.SpecialEquipment = lo.Uniq(recipe.Properties.SpecialEquipment)
	if strings.TrimSpace(resp.ID) == "" {
		return nil, fmt.Errorf("failed to get response ID")
	}
	recipe.ResponseID = resp.ID
	recipe.PromptCacheKey = promptCacheKey
	return &recipe, nil
}

func (c *client) Regenerate(ctx context.Context, instructions []string, previous ResponseRef) (*Recipe, error) {
	if previous.ID == "" {
		return nil, fmt.Errorf("response ID is required for regeneration")
	}
	promptMessages := cleanInstructionMessages(instructions)
	if len(promptMessages) > 0 {
		// Cache the expanded conversation for subsequent regenerations and questions.
		promptMessages[len(promptMessages)-1].PromptCacheBreakpoint = true
	}
	messages := messagesToInput(promptMessages)

	params := responses.ResponseNewParams{
		Model:              c.recipeModel,
		Reasoning:          responses.ReasoningParam{Effort: responses.ReasoningEffortMedium},
		ServiceTier:        c.serviceTier,
		PreviousResponseID: openai.String(previous.ID),
		// Previous response IDs do not carry over top-level instructions.
		// https://developers.openai.com/api/docs/guides/text#message-roles-and-instruction-following
		Instructions: openai.String(systemMessage),
		Input: responses.ResponseNewParamsInputUnion{
			OfInputItemList: messages,
		},
		Store:              openai.Bool(true),
		Text:               scheme(c.recipeSchema),
		PromptCacheKey:     openai.String(previous.PromptCacheKey),
		PromptCacheOptions: defaultCacheOptions(),
	}
	resp, err := c.newResponse(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("failed to regenerate recipes: %w", err)
	}

	c.recordRecipePrompt(ctx, resp.ID, params, promptMessages)
	return responseToRecipe(ctx, aiCategoryRecipe, c.recipeModel, previous.PromptCacheKey, resp)
}

func (c *client) GenerateRecipe(ctx context.Context, instructions []string, menu ResponseRef) (*Recipe, error) {
	recipe, _, err := c.generateRecipe(ctx, instructions, menu)
	return recipe, err
}

// GenerateRecipeWithCost returns a recipe and its estimated generation cost in USD.
// Pricing must be configured for the response model and usage must be valid.
// Token details are logged, not added to the recipe.
func (c *client) GenerateRecipeWithCost(ctx context.Context, instructions []string, menu ResponseRef) (*Recipe, float64, error) {
	recipe, resp, err := c.generateRecipe(ctx, instructions, menu)
	if err != nil {
		return nil, 0, err
	}
	usage := resp.Usage
	cost, err := estimateResponseCostUSD(resp.Model, usage.InputTokens, usage.InputTokensDetails.CachedTokens, usage.InputTokensDetails.CacheWriteTokens, usage.OutputTokens)
	if err != nil {
		return nil, 0, fmt.Errorf("generation cost: %w", err)
	}
	return recipe, cost, nil
}

func (c *client) generateRecipe(ctx context.Context, instructions []string, menu ResponseRef) (*Recipe, *responses.Response, error) {
	menu.ID = strings.TrimSpace(menu.ID)
	if menu.ID == "" {
		return nil, nil, fmt.Errorf("response ID is required for menu response generation")
	}
	promptMessages := cleanInstructionMessages(instructions)
	params := responses.ResponseNewParams{
		Model:              c.recipeModel,
		Reasoning:          responses.ReasoningParam{Effort: responses.ReasoningEffortMedium},
		ServiceTier:        c.serviceTier,
		PreviousResponseID: openai.String(menu.ID),
		// Previous response IDs do not carry over top-level instructions.
		Instructions: openai.String(systemMessage),
		Input: responses.ResponseNewParamsInputUnion{
			OfInputItemList: messagesToInput(promptMessages),
		},
		Store:              openai.Bool(true),
		Text:               scheme(c.recipeSchema),
		PromptCacheKey:     openai.String(menu.PromptCacheKey),
		PromptCacheOptions: defaultCacheOptions(),
	}
	if c.recipeReasoningEffort != "" {
		params.Reasoning = responses.ReasoningParam{Effort: c.recipeReasoningEffort}
	}
	resp, err := c.newResponse(ctx, params)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to generate recipe from menu response: %w", err)
	}
	c.recordRecipePrompt(ctx, resp.ID, params, promptMessages)

	recipe, err := responseToRecipe(ctx, aiCategoryRecipe, c.recipeModel, menu.PromptCacheKey, resp)
	return recipe, resp, err
}

func (c *client) AskQuestion(ctx context.Context, question string, previous ResponseRef) (*QuestionResponse, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return nil, fmt.Errorf("question is required")
	}

	params := responses.ResponseNewParams{
		Model:        c.recipeModel,
		Reasoning:    responses.ReasoningParam{Effort: responses.ReasoningEffortMedium},
		Instructions: openai.String("Answer the user's question about the recipe. Use formatting sparingly. Prefer plain text; use Markdown bullet lists (- ) only for distinct options or steps. If using bold (**text**), emphasize only a key recommendation, at most once per answer.  Put blank lines around bullet lists. Do not use headings, links, images, code, blockquotes, tables, HTML, or other Markdown. Be concise and do not regenerate the full recipe or output JSON."),
		Input: responses.ResponseNewParamsInputUnion{
			OfInputItemList: []responses.ResponseInputItemUnionParam{userWithCacheBreakpoint(question)},
		},
		Store:              openai.Bool(true),
		PreviousResponseID: openai.String(previous.ID),

		PromptCacheKey:     openai.String(previous.PromptCacheKey),
		PromptCacheOptions: defaultCacheOptions(),
	}
	resp, err := c.newResponse(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("failed to answer question: %w", err)
	}
	slog.InfoContext(ctx, "API usage", "ai_category", aiCategoryRecipeQuestion, "model", c.recipeModel, responseUsageLogAttr(c.recipeModel, resp.Usage, string(resp.ServiceTier)))
	answer := strings.TrimSpace(resp.OutputText())
	if answer == "" {
		return nil, fmt.Errorf("empty response from model")
	}
	if strings.TrimSpace(resp.ID) == "" {
		return nil, fmt.Errorf("failed to get response ID for question")
	}
	return &QuestionResponse{
		Answer:         answer,
		ResponseID:     resp.ID,
		PromptCacheKey: previous.PromptCacheKey,
	}, nil
}

func responseUsageLogAttr(model string, usage responses.ResponseUsage, serviceTier string) slog.Attr {
	return slog.Group("usage",
		slog.String("serviceTier", serviceTier),
		slog.Int64("inputTokens", usage.InputTokens),
		slog.Group("inputTokensDetails",
			slog.Int64("cachedTokens", usage.InputTokensDetails.CachedTokens),
			slog.Int64("cacheWriteTokens", usage.InputTokensDetails.CacheWriteTokens),
		),
		slog.Int64("outputTokens", usage.OutputTokens),
		slog.Group("outputTokensDetails",
			slog.Int64("reasoningTokens", usage.OutputTokensDetails.ReasoningTokens),
		),
		slog.Int64("totalTokens", usage.TotalTokens),
		estimatedSpendLogAttr(responseSpendForTier(estimateOpenAIResponseSpend(model, usage.InputTokens, usage.InputTokensDetails.CachedTokens, usage.InputTokensDetails.CacheWriteTokens, usage.OutputTokens), serviceTier)),
	)
}

func normalizeRecipeWineStyles(styles []string) []string {
	if len(styles) == 0 {
		return nil
	}
	cleaned := make([]string, 0, min(len(styles), 2))
	seen := map[string]struct{}{}
	for _, style := range styles {
		normalized := normalizeWineStyle(style)
		if normalized == "" {
			continue
		}
		key := strings.ToLower(normalized)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, normalized)
		if len(cleaned) == 2 {
			break
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	return cleaned
}

func normalizeWineStyle(style string) string {
	style = strings.TrimSpace(style)
	if style == "" {
		return ""
	}
	if idx := strings.IndexAny(style, "(["); idx >= 0 {
		style = strings.TrimSpace(style[:idx])
	}
	style = strings.TrimSpace(strings.TrimSuffix(style, "."))
	if style == "" {
		return ""
	}
	return strings.Join(strings.Fields(style), " ")
}
