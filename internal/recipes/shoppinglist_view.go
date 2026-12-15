package recipes

import (
	"context"
	"fmt"
	"html/template"
	"net/url"
	"strings"

	ordertypes "careme/internal/orders/types"

	"careme/internal/ai"
	"careme/internal/locations"
	"careme/internal/recipes/status"
	"careme/internal/templates"
	utypes "careme/internal/users/types"
)

// shoppingRecipeView is a thin wrapper around ai.Recipe for the shopping list page.
//
// We keep ingredient expansion in Go instead of the template because the same derived
// list is used both for card rendering and for the combined shopping list below.
// The remaining extra fields are shopping-list-specific UI state that ai.Recipe
// should not own.
type shoppingRecipeView struct {
	ai.Recipe
	// Keep using the plan hash until a pending dismissal is restored, even after review.
	Hash    string
	Pending bool
	// ShoppingListHash identifies the surrounding /recipes?h=... page and is
	// used anywhere the card needs to refer back to the full list state.
	ShoppingListHash   string
	ServerSignedIn     bool
	DisplayIngredients []ai.Ingredient // merged food and wine
	Badges             []recipeBadge
	InstructionsHTML   []template.HTML
	Saved              bool
	Dismissed          bool
	HasImage           bool
	WineRecommendation *ai.WineSelection
}

// DOMID is a CSS-safe identifier; recipe URLs and cache keys keep their full hash.
//
//unexport:ignore called by html/template
func (v shoppingRecipeView) DOMID() string {
	return "shopping-recipe-" + strings.TrimRight(v.Hash, "=")
}

//unexport:ignore called by html/template
func (v shoppingRecipeView) Image() recipeImageView {
	return recipeImageView{Hash: v.Hash, HasImage: v.HasImage, Thumbnail: true}
}

type shoppingProgress struct {
	StatusMessage string
	Slots         []status.Slot        // meal-plan order, with hashes once drafts are cached
	Finished      map[string]ai.Recipe // drafts and reviewed recipes referenced by slots
	// Generating stays true until the final shopping list is cached; the slots
	// are also empty before planning finishes.
	Generating bool
	// Fragment renders only shopping_content for an HTMX outerHTML swap of
	// #shopping-content, including the final poll that removes polling controls.
	// Ordinary page requests render the full shoppinglist.html document.
	Fragment bool
}

type shoppingListPageView struct {
	templates.Page
	StatusMessage        string
	Generating           bool
	HasMenuPlan          bool
	Location             locations.Location
	Date                 string
	DateDisplay          string
	Instructions         string
	PendingInstructions  string
	HelpMessage          string
	Hash                 string
	Recipes              []shoppingRecipeView
	Purchases            []shoppingPurchaseGroup
	HasSavedRecipes      bool
	Finalized            bool
	ServerSignedIn       bool
	User                 *utypes.User
	AuthReturnTo         string
	UseTodaysIngredients bool
	AdminURL             string
	Order                *ordertypes.OrderView
}

type shoppingListViewInput struct {
	purchases            []shoppingPurchaseGroup
	params               *generatorParams
	list                 ai.ShoppingList
	wineRecommendations  map[string]*ai.WineSelection
	recipeImages         map[string]bool
	currentUser          *utypes.User
	hash                 string
	selection            recipeSelection
	helpMessage          string
	pendingInstructions  string
	progress             shoppingProgress
	useTodaysIngredients bool
}

func newShoppingListPageView(ctx context.Context, input shoppingListViewInput) (shoppingListPageView, error) {
	serverSignedIn := input.currentUser != nil
	instructions := strings.TrimSpace(input.params.Instructions)
	if instructions == "" && input.list.Plan != nil {
		instructions = input.list.Plan.ChefNoteSuggestion
	}
	recipeViews, err := shoppingRecipeViews(input)
	if err != nil {
		return shoppingListPageView{}, fmt.Errorf("recipe rendering error: %w", err)
	}
	data := shoppingListPageView{
		Page:                 templates.NewPage(ctx),
		StatusMessage:        input.progress.StatusMessage,
		Generating:           input.progress.Generating,
		HasMenuPlan:          len(input.progress.Slots) > 0,
		Location:             *input.params.Location,
		Date:                 input.params.Date.Format("2006-01-02"),
		DateDisplay:          input.params.Date.Format("January 2, 2006"),
		Instructions:         instructions,
		PendingInstructions:  input.pendingInstructions,
		HelpMessage:          strings.TrimSpace(input.helpMessage),
		Hash:                 input.hash,
		Recipes:              recipeViews,
		HasSavedRecipes:      len(input.selection.SavedHashes) > 0,
		Finalized:            input.purchases != nil,
		Purchases:            shoppingPurchaseGroupsForDisplay(input.purchases),
		ServerSignedIn:       serverSignedIn,
		User:                 input.currentUser,
		AuthReturnTo:         "/recipes?h=" + input.hash,
		UseTodaysIngredients: input.useTodaysIngredients,
		AdminURL:             "/admin/mealplan/" + input.hash,
	}

	data.Title = "Recipes for " + data.Location.Name
	data.Description = shoppingListMetaDescription(input.list.Recipes, data.Date)
	if len(input.list.Recipes) > 0 {
		recipe := input.list.Recipes[0]
		data.Social = &templates.SocialPreview{
			Path:      "/recipes?h=" + url.QueryEscape(input.hash),
			ImageHash: recipe.ComputeHash(),
			ImageAlt:  "Generated image of " + recipe.Title,
		}
	}

	return data, nil
}

func plannedRecipe(plan ai.RecipePlan) *ai.Recipe {
	return &ai.Recipe{
		PlanHash:    plan.ComputeHash(),
		Title:       strings.TrimSpace(plan.Cuisine + " " + plan.DishFormat),
		Description: "using " + plan.AnchorIngredient + " and " + plan.SideVegetable,
	}
}

func pendingRecipeView(plan ai.RecipePlan, listHash string) shoppingRecipeView {
	return shoppingRecipeView{
		Recipe:           *plannedRecipe(plan),
		Badges:           categoryBadges(plan.Category),
		ShoppingListHash: listHash,
		Pending:          true,
		Hash:             plan.ComputeHash(),
	}
}

// shoppingRecipeViews renders slots first, followed by the list's recipes.
// During generation the list contains saved recipes and completed parent meals.
// Completed lists contain every recipe and have no slots.
func shoppingRecipeViews(input shoppingListViewInput) ([]shoppingRecipeView, error) {
	viewForRecipe := func(recipe ai.Recipe, ready bool, planHash string) (shoppingRecipeView, error) {
		hash := recipe.ComputeHash()
		view, err := newShoppingRecipeView(recipe, shoppingRecipeInput{
			ShoppingListHash:   input.hash,
			ServerSignedIn:     input.currentUser != nil,
			Saved:              input.selection.isSaved(hash),
			Dismissed:          input.selection.isDismissed(hash),
			HasImage:           input.recipeImages[hash],
			WineRecommendation: input.wineRecommendations[hash],
		})
		if err != nil {
			return shoppingRecipeView{}, fmt.Errorf("render recipe %s: %w", hash, err)
		}
		if !ready || input.selection.isDismissed(planHash) {
			view.Pending = true
			view.Hash = planHash
			view.Dismissed = input.selection.isDismissed(planHash)
		}
		return view, nil
	}

	progress, recipes := input.progress, input.list.Recipes
	views := make([]shoppingRecipeView, 0, len(progress.Slots)+len(recipes))
	for _, slot := range progress.Slots {
		if slot.RecipeHash == "" {
			view := pendingRecipeView(slot.Plan, input.hash)
			view.ServerSignedIn = input.currentUser != nil
			view.Dismissed = input.selection.isDismissed(view.Hash)
			views = append(views, view)
			continue
		}
		view, err := viewForRecipe(progress.Finished[slot.RecipeHash], slot.Reviewed, slot.Plan.ComputeHash())
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	for _, recipe := range recipes {
		view, err := viewForRecipe(recipe, true, recipe.PlanHash)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, nil
}

func shoppingListMetaDescription(recipes []ai.Recipe, date string) string {
	titles := make([]string, 0, len(recipes))
	for _, recipe := range recipes {
		title := strings.TrimSpace(recipe.Title)
		if title != "" {
			titles = append(titles, title)
		}
	}
	if len(titles) == 0 {
		return date + "."
	}
	return fmt.Sprintf("%s: %s.", date, strings.Join(titles, ", "))
}

// shoppingRecipeInput is the card state supplied by the controller or list builder.
type shoppingRecipeInput struct {
	ShoppingListHash   string
	ServerSignedIn     bool
	Saved              bool
	Dismissed          bool
	HasImage           bool
	WineRecommendation *ai.WineSelection
}

func newShoppingRecipeView(recipe ai.Recipe, state shoppingRecipeInput) (shoppingRecipeView, error) {
	instructionsHTML, err := renderRecipeInstructions(recipe.Instructions)
	if err != nil {
		return shoppingRecipeView{}, fmt.Errorf("render instructions: %w", err)
	}
	data := shoppingRecipeView{
		Recipe:             recipe,
		Hash:               recipe.ComputeHash(),
		ShoppingListHash:   state.ShoppingListHash,
		ServerSignedIn:     state.ServerSignedIn,
		DisplayIngredients: ingredientsForDisplay(recipe.Ingredients, state.WineRecommendation),
		Badges:             recipeBadges(recipe),
		InstructionsHTML:   instructionsHTML,
		Saved:              state.Saved,
		Dismissed:          state.Dismissed,
		HasImage:           state.HasImage,
		WineRecommendation: state.WineRecommendation,
	}
	return data, nil
}
