package dinner

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCampaignPlans(t *testing.T) {
	for _, tt := range []struct {
		name, preference string
	}{
		{"healthy", "550 calories per serving"},
		{"budget", "grocery bill"},
		{"low-carb", "lower-carb"},
		{"vegetarian", "vegetarian"},
		{"mediterranean", "Mediterranean"},
		{"fancy", ""},
		{"thanksgiving", ""},
		{"christmas", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := url.Values{"campaign": {tt.name}, "guests": {"12"}, "calories": {"550"}, "diet": {"other"}, "details": {"No dairy"}, "instructions": {"Leftover squash"}, "directive": {"override"}}
			s, err := Parse(input)
			require.NoError(t, err)
			assert.Equal(t, tt.name, s.Plan.Name)
			assert.Equal(t, tt.name == "healthy", s.Plan.AlcoholFree)
			assert.NotEmpty(t, s.Plan.Instructions)
			assert.NotContains(t, s.Plan.Instructions, "Leftover squash")
			assert.NotContains(t, s.Plan.SuggestedDirective, "override")
			assert.NotContains(t, s.Plan.SuggestedDirective, "Leftover squash")
			assert.NotContains(t, s.Fields, "instructions")
			assert.NotContains(t, s.Fields, "directive")
			if tt.preference == "" {
				assert.Empty(t, s.Plan.SuggestedDirective)
				assert.Contains(t, s.Plan.Instructions, "Cook for 12 people.")
				assert.Equal(t, "12", s.Fields["guests"])
			} else {
				assert.Contains(t, s.Plan.SuggestedDirective, tt.preference)
				assert.NotContains(t, s.Fields, "guests")
				assert.NotContains(t, s.Plan.Instructions, "Cook for 12 people.")
			}
			if tt.name == "christmas" || tt.name == "thanksgiving" {
				for _, want := range []string{"Create 6 recipes", "one cohesive " + strings.ToUpper(tt.name[:1]) + tt.name[1:] + " dinner", "a concrete yield with portion sizes or total quantities"} {
					assert.Contains(t, s.Plan.Instructions, want)
				}
			}
			if tt.name == "healthy" {
				assert.Contains(t, s.Plan.Instructions, "alcohol-free, including cooking and drink pairings")
				assert.NotContains(t, s.Plan.SuggestedDirective, "alcohol")
				assert.Contains(t, s.Plan.SuggestedDirective, "No dairy")
			} else {
				assert.NotContains(t, s.Fields, "details")
				assert.NotContains(t, s.Fields, "calories")
			}
			form := url.Values{}
			for key, value := range s.Fields {
				form.Set(key, value)
			}
			rebuilt, err := Parse(form)
			require.NoError(t, err)
			assert.Equal(t, s, rebuilt)
		})
	}
	_, err := Parse(url.Values{"campaign": {"invalid"}})
	require.Error(t, err)
}
