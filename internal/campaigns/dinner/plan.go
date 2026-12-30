package dinner

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
)

// Plan is the campaign snapshot for one menu, including any replacements.
// Only the suggested directive is intended for a cook's profile.
type Plan struct {
	Name               string `json:"name"`
	Instructions       string `json:"instructions"`
	SuggestedDirective string `json:"suggested_directive,omitempty"`
	HealthyMajority    bool   `json:"healthy_majority,omitempty"`
}

// Selection carries just the validated form fields and display copy through
// store search. Always rebuild the plan on the server at generation time.
type Selection struct {
	Plan    Plan
	Summary string
	Fields  map[string]string
}

func Parse(form url.Values) (*Selection, error) {
	name := form.Get("campaign")
	c, ok := Catalog[name]
	if !ok {
		return nil, errors.New("unknown dinner campaign")
	}
	s := &Selection{
		Plan:    Plan{Name: name, Instructions: c.Instructions, SuggestedDirective: c.SuggestedDirective},
		Summary: c.Label,
		Fields:  map[string]string{"campaign": name},
	}
	if c.AskGuestCount {
		guests, err := strconv.Atoi(form.Get("guests"))
		if err != nil || guests < 1 || guests > 100 {
			return nil, errors.New("tell us how many people are coming (1–100)")
		}
		s.Fields["guests"] = strconv.Itoa(guests)
		s.Summary += fmt.Sprintf(" · Party of %d", guests)
		s.Plan.Instructions += fmt.Sprintf("\nCook for %d people. Use this as the guest count when planning portions.", guests)
	}
	if c.Healthy {
		p, err := parseHealthy(form)
		if err != nil {
			return nil, err
		}
		s.Plan.Instructions = p.instructions()
		s.Plan.SuggestedDirective = p.suggestion()
		s.Plan.HealthyMajority = true
		s.Summary = "Healthy dinners"
		if p.Diet != "" {
			s.Fields["diet"] = p.Diet
			s.Summary += " · " + map[string]string{"mediterranean": "Mediterranean", "low-carb": "Low carb", "vegetarian": "Vegetarian", "other": "Custom diet"}[p.Diet]
		}
		if p.Details != "" {
			s.Fields["details"] = p.Details
		}
		if p.Calories != 0 {
			s.Fields["calories"] = strconv.Itoa(p.Calories)
			s.Summary += fmt.Sprintf(" · About %d calories per serving", p.Calories)
		}
	}
	return s, nil
}
