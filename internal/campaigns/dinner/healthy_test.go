package dinner

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDinnerPreferences(t *testing.T) {
	for _, tt := range []struct {
		diet, want string
	}{
		{"", "vegetables and protein"},
		{"mediterranean", "Mediterranean"},
		{"low-carb", "non-starchy vegetables"},
		{"vegetarian", "Exclude meat"},
		{"other", "Pescatarian"},
	} {
		t.Run(tt.diet, func(t *testing.T) {
			p, err := parseHealthy(url.Values{"diet": {tt.diet}, "details": {" Pescatarian "}, "calories": {"550"}})
			require.NoError(t, err)
			assert.Contains(t, p.instructions(), tt.want)
			assert.Contains(t, p.instructions(), "550 calories per serving")
			if tt.diet != "other" {
				assert.Empty(t, p.Details)
			}
		})
	}
	p, err := parseHealthy(url.Values{})
	require.NoError(t, err)
	assert.NotContains(t, p.instructions(), "calories")
}

func TestInvalidPreferences(t *testing.T) {
	for _, raw := range []string{"-1", "0", "199", "500.5", "2001", "lots"} {
		_, err := parseHealthy(url.Values{"calories": {raw}})
		assert.Error(t, err, raw)
	}
	for _, details := range []string{"", "  ", strings.Repeat("é", 301)} {
		_, err := parseHealthy(url.Values{"diet": {"other"}, "details": {details}})
		assert.Error(t, err)
	}
	_, err := parseHealthy(url.Values{"diet": {"unknown"}})
	assert.Error(t, err)
}
