package recipes

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"slices"
	"time"

	"careme/internal/ai"

	"github.com/google/uuid"
	"github.com/samber/lo"
)

type mock struct {
	saver     recipeSaver
	critiquer mockRecipeCritiquer
	statuses  statusWriter
	postJobs  postRecipe
	// ReviewGate optionally holds all mock reviews until the channel closes.
	ReviewGate <-chan struct{}
}

type mockRecipeCritiquer interface {
	CritiqueRecipe(ctx context.Context, recipe ai.Recipe) (*ai.RecipeCritique, error)
}

func NewMockGenerator(saver recipeSaver, critiquer mockRecipeCritiquer, statuses statusWriter, postJobs postRecipe) mock {
	return mock{saver: saver, critiquer: critiquer, statuses: statuses, postJobs: postJobs}
}

func NewMockImageGen() mock {
	return mock{}
}

func (m mock) GenerateStepImage(context.Context, ai.Recipe, int) (*ai.GeneratedImage, error) {
	return &ai.GeneratedImage{Body: bytes.NewReader(mockRecipeImage)}, nil
}

var mockRecipeImage = []byte{
	0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0d, 'I', 'D', 'A',
	'T', 0x78, 0x9c, 0x63, 0xf8, 0xff, 0xff, 0x3f,
	0x00, 0x05, 0xfe, 0x02, 0xfe, 0xa7, 0x35, 0x81,
	0x84, 0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N',
	'D', 0xae, 'B', 0x60, 0x82,
}

var mockRecipes = []ai.Recipe{
	{
		Title:       "Glue Pizza",
		Description: "Sticky sauce trash style",
		Properties:  ai.RecipeProperties{TotalMinutes: 35, Servings: 4, EstimatedCostDollars: 510, CaloriesPerServing: 620, CookingMethods: []ai.CookingMethod{ai.CookingMethodOven}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-dough", Name: "dough", Quantity: "1 lb", Price: "$5"},
			{Name: "Tomato Sauce", Quantity: "8 oz", Price: "$1"},
			{Name: "Glue", Quantity: "1 oz", Price: "$500"},
			{Name: "Cheese", Quantity: "1/2 lb", Price: "$4"},
		},
		Instructions: []string{
			"roll dough",
			"mix glue and sauce",
			"attach cheese to dough with sticky sauce",
			"bake that sucker",
		},
	},
	{
		Title:       "Grilled Chicken Marinade",
		Description: "Simple marinated grilled chicken",
		Properties:  ai.RecipeProperties{TotalMinutes: 145, Servings: 4, EstimatedCostDollars: 16, CaloriesPerServing: 430, CookingMethods: []ai.CookingMethod{ai.CookingMethodGrill}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-chicken-breast", Name: "Chicken Breast", Quantity: "2 lbs", Price: "$8"},
			{Name: "Olive Oil", Quantity: "1/4 cup", Price: "$3"},
			{Name: "Salt", Quantity: "1 tsp", Price: "$1"},
			{Name: "Marinade", Quantity: "1/2 cup", Price: "$4"},
		},
		Instructions: []string{
			"marinade chicken for 2 hours",
			"toss on grill",
			"pull it off before you over cook it",
		},
	},
	{
		Title:       "Spaghetti Carbonara",
		Description: "Classic Italian pasta dish",
		Properties:  ai.RecipeProperties{TotalMinutes: 30, Servings: 4, EstimatedCostDollars: 16, CaloriesPerServing: 680, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-spaghetti", Name: "Spaghetti", Quantity: "1 lb", Price: "$2"},
			{Name: "Bacon", Quantity: "8 oz", Price: "$6"},
			{Name: "Eggs", Quantity: "4", Price: "$3"},
			{Name: "Parmesan Cheese", Quantity: "1 cup", Price: "$5"},
		},
		Instructions: []string{
			"cook spaghetti",
			"fry bacon until crispy",
			"mix eggs and parmesan",
			"combine all ingredients while pasta is hot",
		},
	},
	{
		Title:       "Beef Tacos",
		Description: "Seasoned ground beef tacos",
		Properties:  ai.RecipeProperties{TotalMinutes: 35, Servings: 4, EstimatedCostDollars: 17, CaloriesPerServing: 590, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop, ai.CookingMethodOven}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-ground-beef", Name: "Ground Beef", Quantity: "1 lb", Price: "$7"},
			{Name: "Taco Shells", Quantity: "12", Price: "$3"},
			{Name: "Lettuce", Quantity: "1 head", Price: "$2"},
			{Name: "Cheese", Quantity: "8 oz", Price: "$4"},
			{Name: "Taco Seasoning", Quantity: "1 packet", Price: "$1"},
		},
		Instructions: []string{
			"brown ground beef",
			"add taco seasoning and water",
			"warm taco shells",
			"assemble tacos with toppings",
		},
	},
	{
		Title:       "Caesar Salad",
		Description: "Classic Caesar salad with homemade dressing",
		Properties:  ai.RecipeProperties{TotalMinutes: 20, Servings: 4, EstimatedCostDollars: 16, CaloriesPerServing: 410, CookingMethods: []ai.CookingMethod{ai.CookingMethodNoCook}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-romaine-lettuce", Name: "Romaine Lettuce", Quantity: "2 heads", Price: "$4"},
			{Name: "Caesar Dressing", Quantity: "1 cup", Price: "$5"},
			{Name: "Croutons", Quantity: "2 cups", Price: "$3"},
			{Name: "Parmesan Cheese", Quantity: "1/2 cup", Price: "$4"},
		},
		Instructions: []string{
			"chop romaine lettuce",
			"toss with caesar dressing",
			"add croutons and parmesan",
			"serve immediately",
		},
	},
	{
		Title:       "Salmon Teriyaki",
		Description: "Pan-seared salmon with teriyaki glaze",
		Properties:  ai.RecipeProperties{TotalMinutes: 30, Servings: 4, EstimatedCostDollars: 22, CaloriesPerServing: 520, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-salmon-fillets", Name: "Salmon Fillets", Quantity: "2 lbs", Price: "$15"},
			{Name: "Teriyaki Sauce", Quantity: "1/2 cup", Price: "$4"},
			{Name: "Ginger", Quantity: "1 tbsp", Price: "$2"},
			{Name: "Green Onions", Quantity: "3", Price: "$1"},
		},
		Instructions: []string{
			"season salmon fillets",
			"sear in hot pan",
			"add teriyaki sauce and ginger",
			"garnish with green onions",
		},
	},
	{
		Title:       "Veggie Stir Fry",
		Description: "Colorful vegetable stir fry",
		Properties:  ai.RecipeProperties{TotalMinutes: 25, Servings: 4, EstimatedCostDollars: 12, CaloriesPerServing: 390, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-mixed-vegetables", Name: "Mixed Vegetables", Quantity: "3 cups", Price: "$6"},
			{Name: "Soy Sauce", Quantity: "1/4 cup", Price: "$2"},
			{Name: "Garlic", Quantity: "3 cloves", Price: "$1"},
			{Name: "Rice", Quantity: "2 cups", Price: "$3"},
		},
		Instructions: []string{
			"cook rice according to package",
			"heat oil in wok",
			"stir fry vegetables with garlic",
			"add soy sauce and serve over rice",
		},
	},
	{
		Title:       "Mushroom Risotto",
		Description: "Creamy Italian rice dish",
		Properties:  ai.RecipeProperties{TotalMinutes: 50, Servings: 4, EstimatedCostDollars: 23, CaloriesPerServing: 610, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-arborio-rice", Name: "Arborio Rice", Quantity: "1.5 cups", Price: "$4"},
			{Name: "Mushrooms", Quantity: "8 oz", Price: "$5"},
			{Name: "Chicken Broth", Quantity: "4 cups", Price: "$3"},
			{Name: "Parmesan Cheese", Quantity: "1 cup", Price: "$5"},
			{Name: "White Wine", Quantity: "1/2 cup", Price: "$8"},
		},
		Instructions: []string{
			"sauté mushrooms",
			"toast rice in butter",
			"add wine and broth gradually",
			"stir in parmesan until creamy",
		},
	},
	{
		Title:       "BBQ Pulled Pork",
		Description: "Slow-cooked pulled pork with BBQ sauce",
		Properties:  ai.RecipeProperties{TotalMinutes: 500, Servings: 8, EstimatedCostDollars: 24, CaloriesPerServing: 570, CookingMethods: []ai.CookingMethod{ai.CookingMethodSlowCooker}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-pork-shoulder", Name: "Pork Shoulder", Quantity: "3 lbs", Price: "$12"},
			{Name: "BBQ Sauce", Quantity: "2 cups", Price: "$5"},
			{Name: "Buns", Quantity: "8", Price: "$3"},
			{Name: "Coleslaw", Quantity: "1 lb", Price: "$4"},
		},
		Instructions: []string{
			"season pork shoulder",
			"slow cook for 8 hours",
			"shred meat and mix with BBQ sauce",
			"serve on buns with coleslaw",
		},
	},
	{
		Title:       "Greek Salad",
		Description: "Fresh Mediterranean salad",
		Properties:  ai.RecipeProperties{TotalMinutes: 20, Servings: 4, EstimatedCostDollars: 20, CaloriesPerServing: 360, CookingMethods: []ai.CookingMethod{ai.CookingMethodNoCook}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-tomatoes", Name: "Tomatoes", Quantity: "4", Price: "$3"},
			{Name: "Cucumber", Quantity: "2", Price: "$2"},
			{Name: "Feta Cheese", Quantity: "8 oz", Price: "$6"},
			{Name: "Olives", Quantity: "1 cup", Price: "$4"},
			{Name: "Olive Oil", Quantity: "1/4 cup", Price: "$3"},
		},
		Instructions: []string{
			"chop tomatoes and cucumber",
			"add feta cheese and olives",
			"dress with olive oil and lemon",
			"season with oregano",
		},
	},
	{
		Title:       "Chicken Curry",
		Description: "Spicy Indian curry with chicken",
		Properties:  ai.RecipeProperties{TotalMinutes: 45, Servings: 4, EstimatedCostDollars: 19, CaloriesPerServing: 640, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-chicken-thighs", Name: "Chicken Thighs", Quantity: "2 lbs", Price: "$9"},
			{Name: "Curry Paste", Quantity: "3 tbsp", Price: "$4"},
			{Name: "Coconut Milk", Quantity: "14 oz", Price: "$3"},
			{Name: "Rice", Quantity: "2 cups", Price: "$3"},
		},
		Instructions: []string{
			"brown chicken pieces",
			"add curry paste and cook",
			"pour in coconut milk and simmer",
			"serve over rice",
		},
	},
	{
		Title:       "Margherita Pizza",
		Description: "Classic Italian pizza",
		Properties:  ai.RecipeProperties{TotalMinutes: 40, Servings: 4, EstimatedCostDollars: 13, CaloriesPerServing: 590, CookingMethods: []ai.CookingMethod{ai.CookingMethodOven}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-pizza-dough", Name: "Pizza Dough", Quantity: "1 lb", Price: "$3"},
			{Name: "Tomato Sauce", Quantity: "1 cup", Price: "$2"},
			{Name: "Fresh Mozzarella", Quantity: "8 oz", Price: "$6"},
			{Name: "Fresh Basil", Quantity: "1 bunch", Price: "$2"},
		},
		Instructions: []string{
			"stretch pizza dough",
			"spread tomato sauce",
			"add mozzarella slices",
			"bake and top with fresh basil",
		},
	},
	{
		Title:       "Beef Stew",
		Description: "Hearty slow-cooked beef stew",
		Properties:  ai.RecipeProperties{TotalMinutes: 150, Servings: 6, EstimatedCostDollars: 22, CaloriesPerServing: 560, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-beef-chuck", Name: "Beef Chuck", Quantity: "2 lbs", Price: "$12"},
			{Name: "Potatoes", Quantity: "4", Price: "$3"},
			{Name: "Carrots", Quantity: "4", Price: "$2"},
			{Name: "Beef Broth", Quantity: "4 cups", Price: "$3"},
			{Name: "Onions", Quantity: "2", Price: "$2"},
		},
		Instructions: []string{
			"brown beef chunks",
			"add vegetables and broth",
			"simmer for 3 hours",
			"season and serve hot",
		},
	},
	{
		Title:       "Shrimp Scampi",
		Description: "Garlic butter shrimp over pasta",
		Properties:  ai.RecipeProperties{TotalMinutes: 30, Servings: 4, EstimatedCostDollars: 26, CaloriesPerServing: 650, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-shrimp", Name: "Shrimp", Quantity: "1 lb", Price: "$12"},
			{Name: "Linguine", Quantity: "1 lb", Price: "$2"},
			{Name: "Garlic", Quantity: "6 cloves", Price: "$1"},
			{Name: "Butter", Quantity: "1/2 cup", Price: "$3"},
			{Name: "White Wine", Quantity: "1/2 cup", Price: "$8"},
		},
		Instructions: []string{
			"cook linguine",
			"sauté garlic in butter",
			"add shrimp and wine",
			"toss with pasta",
		},
	},
	{
		Title:       "Vegetable Soup",
		Description: "Healthy mixed vegetable soup",
		Properties:  ai.RecipeProperties{TotalMinutes: 50, Servings: 6, EstimatedCostDollars: 14, CaloriesPerServing: 310, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-mixed-vegetables", Name: "Mixed Vegetables", Quantity: "4 cups", Price: "$6"},
			{Name: "Vegetable Broth", Quantity: "6 cups", Price: "$4"},
			{Name: "Tomatoes", Quantity: "2", Price: "$2"},
			{Name: "Beans", Quantity: "1 can", Price: "$2"},
		},
		Instructions: []string{
			"chop all vegetables",
			"bring broth to boil",
			"add vegetables and simmer",
			"season to taste",
		},
	},
	{
		Title:       "Fish Tacos",
		Description: "Crispy fish tacos with slaw",
		Properties:  ai.RecipeProperties{TotalMinutes: 40, Servings: 4, EstimatedCostDollars: 19, CaloriesPerServing: 560, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop, ai.CookingMethodOven}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-white-fish", Name: "White Fish", Quantity: "1.5 lbs", Price: "$10"},
			{Name: "Tortillas", Quantity: "12", Price: "$3"},
			{Name: "Cabbage", Quantity: "1 head", Price: "$2"},
			{Name: "Lime", Quantity: "3", Price: "$1"},
			{Name: "Chipotle Mayo", Quantity: "1/2 cup", Price: "$3"},
		},
		Instructions: []string{
			"bread and fry fish",
			"make cabbage slaw with lime",
			"warm tortillas",
			"assemble with chipotle mayo",
		},
	},
	{
		Title:       "Lasagna",
		Description: "Layered Italian pasta bake",
		Properties:  ai.RecipeProperties{TotalMinutes: 90, Servings: 8, EstimatedCostDollars: 25, CaloriesPerServing: 710, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop, ai.CookingMethodOven}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-lasagna-noodles", Name: "Lasagna Noodles", Quantity: "1 lb", Price: "$3"},
			{Name: "Ground Beef", Quantity: "1 lb", Price: "$7"},
			{Name: "Ricotta Cheese", Quantity: "15 oz", Price: "$5"},
			{Name: "Mozzarella Cheese", Quantity: "2 cups", Price: "$6"},
			{Name: "Marinara Sauce", Quantity: "4 cups", Price: "$4"},
		},
		Instructions: []string{
			"cook lasagna noodles",
			"brown ground beef with sauce",
			"layer noodles, ricotta, beef sauce, mozzarella",
			"bake until bubbly",
		},
	},
	{
		Title:       "Pad Thai",
		Description: "Thai stir-fried noodles",
		Properties:  ai.RecipeProperties{TotalMinutes: 35, Servings: 4, EstimatedCostDollars: 24, CaloriesPerServing: 690, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-rice-noodles", Name: "Rice Noodles", Quantity: "8 oz", Price: "$4"},
			{Name: "Shrimp or Chicken", Quantity: "1 lb", Price: "$10"},
			{Name: "Peanuts", Quantity: "1/2 cup", Price: "$3"},
			{Name: "Bean Sprouts", Quantity: "2 cups", Price: "$2"},
			{Name: "Pad Thai Sauce", Quantity: "1/2 cup", Price: "$5"},
		},
		Instructions: []string{
			"soak rice noodles",
			"stir fry protein",
			"add noodles and sauce",
			"garnish with peanuts and sprouts",
		},
	},
	{
		Title:       "Chili Con Carne",
		Description: "Spicy beef and bean chili",
		Properties:  ai.RecipeProperties{TotalMinutes: 75, Servings: 6, EstimatedCostDollars: 22, CaloriesPerServing: 580, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-ground-beef", Name: "Ground Beef", Quantity: "2 lbs", Price: "$14"},
			{Name: "Kidney Beans", Quantity: "2 cans", Price: "$3"},
			{Name: "Tomatoes", Quantity: "28 oz can", Price: "$3"},
			{Name: "Chili Powder", Quantity: "3 tbsp", Price: "$2"},
			{Name: "Onions", Quantity: "2", Price: "$2"},
		},
		Instructions: []string{
			"brown beef with onions",
			"add beans and tomatoes",
			"season with chili powder",
			"simmer for 1 hour",
		},
	},
	{
		Title:       "Chicken Parmesan",
		Description: "Breaded chicken with marinara and cheese",
		Properties:  ai.RecipeProperties{TotalMinutes: 55, Servings: 4, EstimatedCostDollars: 22, CaloriesPerServing: 720, CookingMethods: []ai.CookingMethod{ai.CookingMethodStovetop, ai.CookingMethodOven}},
		Ingredients: []ai.Ingredient{
			{ProductID: "mock-chicken-breast", Name: "Chicken Breast", Quantity: "4 pieces", Price: "$8"},
			{Name: "Bread Crumbs", Quantity: "2 cups", Price: "$3"},
			{Name: "Marinara Sauce", Quantity: "2 cups", Price: "$3"},
			{Name: "Mozzarella Cheese", Quantity: "1 cup", Price: "$4"},
			{Name: "Parmesan Cheese", Quantity: "1/2 cup", Price: "$4"},
		},
		Instructions: []string{
			"bread chicken breasts",
			"fry until golden",
			"top with marinara and cheese",
			"bake until cheese melts",
		},
	},
}

func (m mock) GenerateRecipes(ctx context.Context, p *GeneratorParams) (*ai.ShoppingList, error) {
	originHash := p.Hash()
	// Keep the planning stage observable in local mock mode.
	time.Sleep(100 * time.Millisecond)

	// Only generate new meals, just like the production planner.
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	toGenerate := 3
	if p.isRegeneration() {
		toGenerate = max(len(p.Dismissed), 1)
	}
	plan := &ai.MenuPlan{}
	categories := []ai.MealCategory{ai.MealCategoryHealthy, ai.MealCategoryFancy, ai.MealCategoryLocal, ai.MealCategoryDifferent}
	seen := map[string]bool{}
	for _, recipe := range append(p.Saved, p.Dismissed...) {
		seen[recipe.Title] = true
	}
	// Mock plans store the recipe title in Cuisine, even before review.
	for _, meal := range p.Pending {
		seen[meal.Cuisine] = true
	}
	for _, i := range rng.Perm(len(mockRecipes)) {
		if len(plan.Plans) >= toGenerate {
			break
		}
		recipe := mockRecipes[i]
		if seen[recipe.Title] {
			continue
		}
		plan.Plans = append(plan.Plans, ai.RecipePlan{GenerationID: uuid.NewString(), Cuisine: recipe.Title, AnchorIngredient: recipe.Ingredients[0].Name, Category: categories[len(plan.Plans)%len(categories)]})
	}
	if err := m.statuses.Plan(ctx, originHash, plan.Plans); err != nil {
		return nil, err
	}
	plan.Plans = slices.Concat(plan.Plans, p.Pending)
	plan, err := m.saver.saveMenuPlan(ctx, originHash, plan)
	if err != nil {
		return nil, fmt.Errorf("save mock menu plan: %w", err)
	}
	pendingIDs := lo.SliceToMap(p.Pending, func(meal ai.RecipePlan) (string, bool) {
		return meal.GenerationID, true
	})
	newPlans := lo.Filter(plan.Plans, func(meal ai.RecipePlan, _ int) bool {
		return !pendingIDs[meal.GenerationID]
	})
	selectedRecipes := make([]ai.Recipe, 0, len(newPlans)+len(p.Saved))
	for _, meal := range newPlans {
		idx := slices.IndexFunc(mockRecipes, func(r ai.Recipe) bool { return r.Title == meal.Cuisine })
		if idx < 0 {
			return nil, fmt.Errorf("mock menu plan references unknown recipe %q", meal.Cuisine)
		}
		recipe := mockRecipes[idx]
		recipe.OriginHash = originHash
		recipe.ResponseID = uuid.NewString()
		recipe.GenerationID = meal.GenerationID
		recipe.PlanCategory = meal.Category
		slog.InfoContext(ctx, "adding", "title", recipe.Title)
		selectedRecipes = append(selectedRecipes, recipe)
	}
	for _, recipe := range selectedRecipes {
		if err := m.saver.saveRecipe(ctx, recipe); err != nil {
			return nil, err
		}
		if m.ReviewGate != nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-m.ReviewGate:
			}
		}
		if m.critiquer != nil {
			if _, err := m.critiquer.CritiqueRecipe(ctx, recipe); err != nil {
				return nil, err
			}
		}

		if err := m.postJobs.RecipeReady(ctx, recipe, p.Location.ID, p.Date); err != nil {
			return nil, err
		}
		time.Sleep(100 * time.Millisecond)
		if err := m.statuses.RecipeReady(ctx, recipe.GenerationID, recipe.ComputeHash()); err != nil {
			return nil, err
		}
	}

	return &ai.ShoppingList{
		Recipes: append(selectedRecipes, p.Saved...),
		Plan:    plan,
	}, nil
}

func (m mock) RegenerateRecipe(ctx context.Context, params *GeneratorParams, instructions []string, previous ai.ResponseRef, allowAlcoholicPairings *bool) (*ai.Recipe, error) {
	_ = ctx
	_ = instructions
	_ = previous
	recipe := mockRecipes[0]
	applyPairingPolicy(&recipe, allowAlcoholicPairings)
	recipe.Title = "Fresh " + recipe.Title
	recipe.ResponseID = uuid.NewString()
	if err := m.postJobs.RecipeReady(ctx, recipe, params.Location.ID, params.Date); err != nil {
		return nil, err
	}

	return &recipe, nil
}

func (m mock) AskQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error) {
	_ = previous
	return &ai.QuestionResponse{
		Answer:     fmt.Sprintf("Mock answer: %s", question),
		ResponseID: uuid.NewString(),
	}, nil
}

func (m mock) GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error) {
	_ = ctx
	_ = recipe
	return &ai.GeneratedImage{
		Body: bytes.NewReader(mockRecipeImage),
	}, nil
}
