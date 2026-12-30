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
	"time"

	"careme/internal/ai"
	"careme/internal/campaigns/dinner"
	"careme/internal/ingredients/cachekey"
	"careme/internal/locations"

	"github.com/samber/lo"
)

const legacyRecipeHashSeed = "recipe"

var nowFn = time.Now

// GeneratorParams describes a menu generation or regeneration request.
type GeneratorParams struct {
	Location     *locations.Location `json:"location,omitempty"`
	Date         time.Time           `json:"date"`
	Instructions string              `json:"instructions,omitempty"`
	Campaign     *dinner.Plan        `json:"campaign,omitempty"`
	Directive    string              `json:"directive,omitempty"`
	LastRecipes  []string            `json:"-"` // this doesn't get populated until after save.
	// Saved contains finished recipes retained on the menu. Visible pending meals are excluded.
	Saved     []ai.Recipe `json:"saved_recipes,omitempty"`
	Dismissed []ai.Recipe `json:"dismissed_recipes,omitempty"`

	// Pending meals continue under their original generation IDs until review finishes.
	Pending []ai.RecipePlan `json:"pending,omitempty"`

	// regeneration-only context from the origin params; not hashed
	PriorSavedHashes               []string `json:"-"`
	PreviousMenuPlanResponseID     string   `json:"previous_menu_plan_response_id,omitempty"`
	PreviousMenuPlanPromptCacheKey string   `json:"previous_menu_plan_prompt_cache_key,omitempty"`
}

func (p *GeneratorParams) menuPlanInstructions() []string {
	instructions := []string{p.Directive, p.Instructions}
	if p.isRegeneration() {
		instructions = regenerateInstructions(p)
		if p.Campaign != nil {
			instructions = append(instructions, "Apply the campaign to the requested replacements. Any original dish count is for the full menu.")
		}
	}
	if p.Campaign != nil {
		instructions = append(instructions, p.Campaign.Instructions)
	}
	return instructions
}

func (g *GeneratorParams) previousMenuPlanResponse() ai.ResponseRef {
	return ai.ResponseRef{
		ID:             g.PreviousMenuPlanResponseID,
		PromptCacheKey: g.PreviousMenuPlanPromptCacheKey,
	}
}

func DefaultParams(l *locations.Location, date time.Time) *GeneratorParams {
	return &GeneratorParams{Date: date, Location: l}
}

func (g *GeneratorParams) String() string {
	return fmt.Sprintf("%s on %s", g.Location.ID, g.Date.Format("2006-01-02"))
}

// Hash this is how we find shoppinglists and params
// intentionally not including ResponseID to preserve old hashes
func (g *GeneratorParams) Hash() string {
	fnv := cachekey.HashForStore(g.Location.ID, g.Date)
	lo.Must(io.WriteString(fnv, g.Instructions)) // rethink this? if they're all in convo should we have one id and ability to walk back?
	lo.Must(io.WriteString(fnv, g.Directive))
	if g.Campaign != nil {
		lo.Must(io.WriteString(fnv, "\x00campaign:"))
		lo.Must0(json.NewEncoder(fnv).Encode(g.Campaign))
	}
	for _, saved := range g.Saved {
		lo.Must(io.WriteString(fnv, "saved"+saved.ComputeHash()))
	}
	for _, dismissed := range g.Dismissed {
		lo.Must(io.WriteString(fnv, "dismissed"+dismissed.ComputeHash()))
	}
	for _, meal := range g.Pending {
		lo.Must(io.WriteString(fnv, "pending"+meal.GenerationID))
	}
	return base64.RawURLEncoding.EncodeToString(fnv.Sum(nil))
}

func (g *GeneratorParams) LocationHash() string {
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

func parseGenerationForm(ctx context.Context, r *http.Request, ls locationByID) (*GeneratorParams, error) {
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
	if r.PostForm.Has("campaign") {
		selection, err := dinner.Parse(r.PostForm)
		if err != nil {
			return nil, err
		}
		p.Campaign = &selection.Plan
	}

	return p, nil
}
