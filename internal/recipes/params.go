package recipes

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"careme/internal/ai"
	"careme/internal/ingredients/cachekey"
	"careme/internal/locations"

	"github.com/samber/lo"
)

const (
	legacyRecipeHashSeed      = "recipe"
	legacyIngredientsHashSeed = "ingredients"
)

var nowFn = time.Now

type generatorParams struct {
	Location     *locations.Location `json:"location,omitempty"`
	Date         time.Time           `json:"date"`
	Instructions string              `json:"instructions,omitempty"`
	Directive    string              `json:"directive,omitempty"` // this is the new one that will be used. Can remove GenerationPrompt after a while.
	LastRecipes  []string            `json:"-"`                   // this doesn't get populated until after save.
	Fork         *mealFork           `json:"meal_fork,omitempty"`
	RetryOf      string              `json:"retry_of,omitempty"`
	// UserID         string      `json:"user_id,omitempty"`
	// ideally this would be a section and we'd fetch titles and other things as needed
	// as is this records a selectio at the time of a regeneration
	Saved     []ai.Recipe `json:"saved_recipes,omitempty"`
	Dismissed []ai.Recipe `json:"dismissed_recipes,omitempty"`

	// regeneration-only context from the origin params; not hashed
	PriorSavedHashes               []string `json:"-"`
	PreviousMenuPlanResponseID     string   `json:"previous_menu_plan_response_id,omitempty"`
	PreviousMenuPlanPromptCacheKey string   `json:"previous_menu_plan_prompt_cache_key,omitempty"`
}

func (g *generatorParams) previousMenuPlanResponse() ai.ResponseRef {
	return ai.ResponseRef{
		ID:             g.PreviousMenuPlanResponseID,
		PromptCacheKey: g.PreviousMenuPlanPromptCacheKey,
	}
}

// exist for mail's interface be careful please.
type GeneratorParams = generatorParams

func DefaultParams(l *locations.Location, date time.Time) *generatorParams {
	return &generatorParams{Date: date, Location: l}
}

func (g *generatorParams) String() string {
	return fmt.Sprintf("%s on %s", g.Location.ID, g.Date.Format("2006-01-02"))
}

// Hash this is how we find shoppinglists and params
// intentionally not including ResponseID to preserve old hashes
func (g *generatorParams) Hash() string {
	fnv := cachekey.HashForStore(g.Location.ID, g.Date)
	lo.Must(io.WriteString(fnv, g.Instructions)) // rethink this? if they're all in convo should we have one id and ability to walk back?
	lo.Must(io.WriteString(fnv, g.Directive))
	for _, saved := range g.Saved {
		lo.Must(io.WriteString(fnv, "saved"+saved.ComputeHash()))
	}
	for _, dismissed := range g.Dismissed {
		lo.Must(io.WriteString(fnv, "dismissed"+dismissed.ComputeHash()))
	}
	if f := g.Fork; f != nil {
		lo.Must(io.WriteString(fnv, "fork:"))
		// Snapshot contents may change as the parent completes. Identity depends
		// only on the action and the selection the viewer carries forward.
		lo.Must0(json.NewEncoder(fnv).Encode([]any{f.ParentHash, f.Index, strings.TrimSpace(f.Note), f.Selection.SavedHashes, f.Selection.DismissedHashes}))
	}
	if g.RetryOf != "" {
		lo.Must(io.WriteString(fnv, "retry:"+g.RetryOf))
	}
	return base64.RawURLEncoding.EncodeToString(fnv.Sum(nil))
}

func (g *generatorParams) LocationHash() string {
	return cachekey.ForStore(g.Location.ID, g.Date)
}

func legacyHashToCurrent(hash string, seed string) (string, bool) {
	decoded, err := base64.URLEncoding.DecodeString(hash)
	if err != nil {
		return hash, false
	}
	seedBytes := []byte(seed)
	if !bytes.HasPrefix(decoded, seedBytes) || len(decoded) == len(seedBytes) {
		return hash, false
	}
	return base64.RawURLEncoding.EncodeToString(decoded[len(seedBytes):]), true
}

func parseGenerationForm(ctx context.Context, r *http.Request, ls locServer) (*generatorParams, error) {
	loc := r.FormValue("location")
	if loc == "" {
		return nil, errors.New("must provide location id")
	}
	if ls == nil {
		return nil, errors.New("location lookup is required")
	}

	l, err := ls.GetLocationByID(ctx, loc)
	if err != nil {
		return nil, err
	}
	date, err := locations.StoreTime(ctx, nowFn(), l)
	if err != nil {
		return nil, err
	}
	if dateStr := r.FormValue("date"); dateStr != "" {
		date, err = time.ParseInLocation("2006-01-02", dateStr, date.Location())
		if err != nil {
			return nil, err
		}
	}

	p := DefaultParams(l, date)
	p.Instructions = r.FormValue("instructions")

	return p, nil
}
