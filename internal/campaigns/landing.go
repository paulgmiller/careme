package campaigns

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"careme/internal/auth"
	"careme/internal/httpx"
	"careme/internal/static"
	"careme/internal/templates"
	utypes "careme/internal/users/types"
)

type landingCampaign struct {
	Label         string
	ImageURL      string
	ImageAlt      string
	Title         string
	Blurb         string
	Instructions  string
	AskGuestCount bool
	Healthy       bool
}

// Add dinner campaigns here; each uses the same landing page.
var dinnerCampaigns = map[string]landingCampaign{
	"healthy": {
		Healthy:  true,
		Label:    "New year, fresh dinners",
		Title:    "Plan a healthier week of dinners.",
		Blurb:    "Get three dinner ideas built around vegetables and protein, plus a shopping list for your local store.",
		ImageURL: static.AssetPath + "healthy.webp",
		ImageAlt: "Lemon and dill salmon with white beans, green beans and roasted tomatoes",
	},
	"vegetarian": {
		Label:    "Vegetarian dinners",
		Title:    "Vegetarian dinners worth gathering for.",
		ImageURL: "https://test.careme.cooking/recipe/ypaq_eTdA-kcqsFBMzhu8g==/image",
		// alternate? try both or rotate?
		// https://test.careme.cooking/recipe/zI5K_3qSEW68oYS-gsggPQ==
		ImageAlt: "Quinoa-Stuffed Acorn Squash with Sage-Walnut Butter",
		Blurb:    "Plan satisfying, vegetable-forward dinners with ingredients from your local store.",
		Instructions: `Plan dinners that are vegetarian and plant-forward. Exclude meat, poultry, fish, seafood, and ingredients made from them, such as meat stocks and fish sauce. Eggs and dairy are welcome; meals do not need to be vegan.
Build satisfying meals around vegetables, beans, lentils, whole grains, mushrooms, tofu, eggs, dairy, nuts, and seeds rather than trying to imitate meat in every dish. Prioritize substantial mains with enough protein and variety to feel like complete dinners.
Favor naturally vegetarian dishes from cuisines where vegetables and legumes already play a central role.
`,
	},
	"mediterranean": {
		Label:    "Mediterranean dinners",
		Title:    "Bring Mediterranean flavor to your weeknight.",
		ImageURL: "https://test.careme.cooking/recipe/ow5OI8HH1fVzMmOlSwdaxQ==/image",
		ImageAlt: "Sicilian Coho with Lemon-Oregano Sauce",
		Blurb:    "Plan bright, flavorful dinners with colorful vegetables, fresh herbs, and ingredients from your local store.",
		Instructions: `Plan dinners inspired by a Mediterranean eating pattern. Favor vegetables, legumes, whole grains, fish, poultry, olive oil, nuts, herbs, yogurt, and modest amounts of cheese. Use red meat and highly processed foods sparingly.
Prefer simple, flavorful dishes inspired by Mediterranean cuisines rather than generic healthy food. Keep meals practical enough for normal weeknight cooking.
`,
	},
	"low-carb": {
		Label:    "Lower-carb dinners",
		Title:    "Less starch. Plenty to love at dinner.",
		ImageURL: "https://test.careme.cooking/recipe/8cP4ytgJI2IjqPzsFy_eNw==/image",
		ImageAlt: "Chilean-Inspired Steak with Pebre & Peppers",
		Blurb:    "Plan satisfying dinners with plenty of protein, vegetables, and flavor, using ingredients from your local store.",
		Instructions: `Plan satisfying lower-carbohydrate dinners by emphasizing protein, vegetables, healthy fats, and flavorful sauces while reducing reliance on bread, pasta, rice, potatoes, and other starch-heavy sides.
Prefer dishes that are naturally low in carbohydrates rather than awkward substitutions. Do not assume strict ketogenic macros or eliminate carbohydrates entirely.
`,
	},
	"budget": {
		Label: "Budget-friendly dinners",
		Title: "Good dinners. Smaller grocery bills.",
		Blurb: "Plan satisfying dinners around affordable ingredients at your local store.",
		// too adventurous for budget shoppers?
		ImageURL: "https://test.careme.cooking/recipe/KOkQwF_Ayu5grbyo7EWM2Q==/image",
		ImageAlt: "Persian-Inspired Beef & Lentil-Stuffed Squash",
		// This had a problem with doubling down on lentils as a non protein was used in anchor ingredient
		// Could modify menuplan https://github.com/paulgmiller/careme/pull/938
		// Also could benefit from size info https://github.com/paulgmiller/careme/pull/807
		Instructions: `Minimize the total grocery bill as the top priority. Use available prices rather than assumptions about what is usually cheap.
Favor good-value proteins, inexpensive produce, and ingredients that can be reused across multiple dinners. Encourage bulk or value-pack items when they can be spread across distinct meals. Consider the full package cost, not just the amount used in one recipe, and avoid costly one-off ingredients.
Unless dietary preferences require otherwise, use meat, poultry, or fish as the main protein in more than half of dinners. Keep portions economical and stretch proteins with lower-cost ingredients when useful.
When multiple plans work, prefer the one with the lower total grocery spend, even if it repeats some ingredients. Do not invent prices, discounts, or savings.
`,
	},
	"fancy": {
		AskGuestCount: true,
		Label:         "A little more special",
		ImageURL:      "https://test.careme.cooking/recipe/unvnQMT4FdW5tkJR3JACOQ==/image",
		ImageAlt:      "Seared chops with roasted squash and a rich pan sauce.",
		Title:         "Make dinner an occasion.",
		Blurb:         "Plan a memorable date night or dinner party with ingredients from your local store.",
		Instructions: `Plan elevated dinners for date nights or dinner parties. Favor dishes that feel special, look impressive, and introduce approachable techniques that build cooking skills without becoming overly difficult.
Allow somewhat higher-cost ingredients, premium cuts, richer sauces, and more elaborate sides when they meaningfully improve the meal. Prefer thoughtful presentation and restaurant-style touches over expense for its own sake.
When multiple plans work, prefer the one that feels more distinctive and occasion-worthy, even if it costs somewhat more or takes a little longer.
`,
	},
	"thanksgiving": {
		AskGuestCount: true,
		Label:         "Thanksgiving dinner",
		Title:         "Bring everyone to the Thanksgiving table.",
		Blurb:         "Tell us how many people are coming. Build a Thanksgiving menu and shopping list with ingredients from your local store.",
		ImageURL:      "https://test.careme.cooking/recipe/lqi74zXNvQNoFdRTrIBD2g==/image",
		ImageAlt:      "A slice of pumpkin pie topped with whipped cream.",
		Instructions: holidayDinner("Thanksgiving", `Plan one cohesive Thanksgiving dinner, not a week of separate dinners. Create 6 recipes to serve together: one turkey centerpiece (or a vegetarian main if requested), four complementary holiday sides, and one dessert.
Favor Thanksgiving classics such as stuffing, mashed potatoes, seasonal vegetables, cranberry sauce, and pumpkin pie, using ingredients available at the selected store. Size the main appropriately for the party rather than assuming a whole turkey is always needed.
`),
	},
	"christmas": {
		AskGuestCount: true,
		Label:         "Christmas dinner",
		Title:         "Gather around the Christmas table.",
		Blurb:         "Tell us how many people are coming. Get a Christmas menu with a main, four sides, and dessert, plus a shopping list for your local store.",
		ImageURL:      static.AssetPath + "christmas.webp",
		ImageAlt:      "Sliced glazed ham with oranges and rosemary.",
		Instructions: holidayDinner("Christmas", `Plan one cohesive Christmas dinner, not a week of separate dinners. Create 6 recipes to serve together. Return exactly six separate recipe plans: plan 1 is a festive centerpiece such as glazed ham or roast beef (or a vegetarian main if requested), plans 2 through 5 are four distinct vegetarian sides, and plan 6 is dessert. Only the centerpiece may contain meat or seafood. Give each side and dessert its own plan even though all six dishes share one table.
Choose a roast or smaller cut suited to the guest count and ingredients available at the selected store. Balance rich dishes like potato gratin with bright winter vegetables and a citrus salad. Finish with a festive dessert such as gingerbread cake or spiced pears.
`),
	},
}

func holidayDinner(holiday, menu string) string {
	return menu + fmt.Sprintf(`Size the menu as one shared meal for the guest count, not six complete dinners per person. Allocate a sensible share of the meal to the main, each side, and dessert. Choose each recipe's yield and portion size based on its role and the other dishes, with smaller tasting portions for multiple sides and modest leftovers. Do not blindly give every recipe the guest count in full dinner-sized servings, or divide the guest count equally by six; everyone should have enough to eat across the whole menu.
In each recipe plan's recipe_instructions, state that it is part of the same six-dish %s meal, the total guest count, its role, and a concrete yield with portion sizes or total quantities for that dish. Carry these portion targets into the final recipe quantities and servings; a side may have a different serving count from the main. Do not add a separate full meal or extra sides to each recipe.
Include practical make-ahead steps, oven temperatures, and cooking times so the cook can coordinate the meal with a normal home kitchen and limited oven space.
`, holiday)
}

type landingUserLookup interface {
	FromRequest(context.Context, *http.Request, auth.AuthClient) (*utypes.User, error)
}

type landingHandler struct {
	campaign   landingCampaign
	name       string
	users      landingUserLookup
	authClient auth.AuthClient
}

func (h landingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, err := h.users.FromRequest(ctx, r, h.authClient)
	if err != nil && !errors.Is(err, auth.ErrNoSession) {
		httpx.InternalError(ctx, w, err, "unable to load account", "step", "get campaign user")
		return
	}
	data := struct {
		templates.Page
		Campaign       landingCampaign
		User           *utypes.User
		ServerSignedIn bool
		CampaignName   string
	}{
		Page:           templates.NewPage(ctx),
		Campaign:       h.campaign,
		User:           user,
		ServerSignedIn: user != nil,
		CampaignName:   h.name,
	}
	data.Title = h.campaign.Title
	data.Description = h.campaign.Blurb
	if err := templates.CampaignLanding.Execute(w, data); err != nil {
		httpx.InternalError(ctx, w, err, "template error", "step", "campaign template execute error")
	}
}

type planHandler struct {
	campaign landingCampaign
}

func (h planHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	instructions := h.campaign.Instructions
	if h.campaign.AskGuestCount {
		guests, err := strconv.Atoi(query.Get("guests"))
		if err != nil || guests < 1 || guests > 100 {
			http.Error(w, "Tell us how many people are coming (1–100).", http.StatusBadRequest)
			return
		}
		instructions += fmt.Sprintf("\nCook for %d people. Use this as the guest count when planning portions.", guests)
	}
	query.Set("instructions", instructions)
	query.Del("guests")
	http.Redirect(w, r, "/locations?"+query.Encode(), http.StatusFound)
}
