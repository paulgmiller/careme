package dinner

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

type healthyOptions struct {
	Calories int
	Diet     string
	Details  string
}

func parseHealthy(form url.Values) (*healthyOptions, error) {
	p := &healthyOptions{Diet: form.Get("diet")}
	if raw := strings.TrimSpace(form.Get("calories")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 200 || n > 2000 {
			return nil, errors.New("enter calories per serving as a whole number from 200 to 2000")
		}
		p.Calories = n
	}
	switch p.Diet {
	case "", "mediterranean", "low-carb", "vegetarian":
	case "other":
		p.Details = strings.TrimSpace(form.Get("details"))
		if p.Details == "" || utf8.RuneCountInString(p.Details) > 300 {
			return nil, errors.New("describe your eating style in 1–300 characters")
		}
	default:
		return nil, errors.New("choose an eating style from the list")
	}
	return p, nil
}

func (p healthyOptions) instructions() string {
	text := "Choose the healthy category for most dinners on the menu (at least two of three). Build satisfying dinners around vegetables and protein, using lighter preparations. Apply the eating style and calorie target, when provided, to every dinner."
	switch p.Diet {
	case "mediterranean":
		text += " Follow a Mediterranean eating pattern with olive oil, legumes, vegetables, whole grains and fish. Limit red meat."
	case "low-carb":
		text += " Make it low-carb with non-starchy vegetables instead of bread, rice, grains, pasta or potatoes."
	case "vegetarian":
		text += " Make it vegetarian. Exclude meat, poultry, fish, seafood and their derivatives, including stocks and fish sauce."
	case "other":
		text += " Follow this eating style: " + p.Details
	}
	if p.Calories != 0 {
		text += fmt.Sprintf(" Aim for about %d calories per serving including all sides and sauces. Adjust quantities to fit and estimate calories from the actual ingredients and yield.", p.Calories)
	}
	return text + " Keep every dinner alcohol-free, including cooking and drink pairings."
}

func (p healthyOptions) suggestion() string {
	text := "Make most dinners healthy, with plenty of vegetables and protein."
	switch p.Diet {
	case "other":
		text += "\n" + p.Details
	case "":
	default:
		text += "\n" + Catalog[p.Diet].SuggestedDirective
	}
	if p.Calories > 0 {
		text += fmt.Sprintf("\nAim for about %d calories per serving at dinner.", p.Calories)
	}
	return text
}
