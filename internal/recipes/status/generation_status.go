package status

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"careme/internal/ai"
	"careme/internal/cache"
)

const (
	recipeStatusPrefix          = "meal_status/"
	generationStatusCachePrefix = "generation_status/"
	recipeGenerationTimeout     = 10 * time.Minute
)

// Slot keeps meal-plan order while recipes finish concurrently.
type Slot struct {
	Plan       ai.RecipePlan `json:"plan"`
	RecipeHash string        `json:"recipe_hash,omitempty"`
	Reviewed   bool          `json:"reviewed,omitempty"`
}

type Status struct {
	Slots    []Slot
	Message  string
	Failed   string
	Redirect string
}

type payload struct {
	Slots     []Slot    `json:"slots,omitempty"`
	Message   string    `json:"message,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Error     string    `json:"error,omitempty"`
	Redirect  string    `json:"redirect,omitempty"`
}

func (p payload) failed() string {
	if strings.TrimSpace(p.Redirect) != "" {
		return ""
	}
	if p.Error != "" {
		return p.Error
	}
	if time.Since(p.StartedAt) >= recipeGenerationTimeout {
		return "Recipe generation timed out."
	}

	return ""
}

// ID returns the stable, URL-safe identifier for a regeneration attempt.
func ID(oldHash, responseID string) string {
	h := fnv.New128a()
	_, _ = io.WriteString(h, strings.TrimSpace(oldHash))
	_, _ = io.WriteString(h, strings.TrimSpace(responseID))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// IsValidID reports whether id is a canonical regeneration identifier.
func IsValidID(id string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil && len(raw) == 16 && base64.RawURLEncoding.EncodeToString(raw) == id
}

type Store struct {
	// only upodate, and recipe ready use mutex. Rest have single caller.
	// Need to replace with etags
	mu    sync.Mutex
	cache cache.Cache
	now   func() time.Time
}

func NewStore(c cache.Cache) *Store {
	return &Store{cache: c, now: time.Now}
}

// Start  creates or resets an existing
// TODO take a cache option so we can do this oon not exists.
func (ss *Store) Start(ctx context.Context, hash, message string) error {
	return ss.save(ctx, hash, payload{
		StartedAt: ss.now().UTC(),
		Message:   message,
	})
}

func (ss *Store) Fail(ctx context.Context, hash string, err error) error {
	if err == nil {
		return fmt.Errorf("generation failure is required")
	}

	status, loadErr := ss.load(ctx, hash)
	if loadErr != nil {
		return loadErr
	}
	if status.Redirect != "" {
		return fmt.Errorf("fail generation %s: already completed", hash)
	}
	status.Error = err.Error()
	return ss.save(ctx, hash, status)
}

func (ss *Store) Update(ctx context.Context, hash, message string) error {
	// this is kind of a joke since it only protects same process updates but that happens during recipe generatipm
	// should be using etags
	ss.mu.Lock()
	defer ss.mu.Unlock()

	status, err := ss.load(ctx, hash)
	if err != nil {
		return err
	}
	status.Message = prependStatus(message, status.Message)
	return ss.save(ctx, hash, status)
}

func (ss *Store) Complete(ctx context.Context, hash, newHash string) error {
	newHash = strings.TrimSpace(newHash)
	if newHash == "" {
		return fmt.Errorf("completed generation hash is required")
	}

	status, err := ss.load(ctx, hash)
	if err != nil {
		return err
	}
	if status.Error != "" {
		return fmt.Errorf("complete generation %s: already failed: %s", hash, status.Error)
	}
	if completedHash := strings.TrimSpace(status.Redirect); completedHash != "" {
		if completedHash == newHash {
			return nil
		}
		return fmt.Errorf("complete generation %s: already completed with hash %s", hash, completedHash)
	}
	status.Redirect = newHash
	return ss.save(ctx, hash, status)
}

type recipeProgress struct {
	RecipeHash string    `json:"recipe_hash,omitempty"`
	Reviewed   bool      `json:"reviewed,omitempty"`
	Error      string    `json:"error,omitempty"`
	StartedAt  time.Time `json:"started_at"`
}

func (ss *Store) saveRecipe(ctx context.Context, id string, progress recipeProgress, opts cache.PutOptions) error {
	raw, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	return ss.cache.Put(ctx, recipeStatusPrefix+id, string(raw), opts)
}

func (ss *Store) recipe(ctx context.Context, id string) (recipeProgress, error) {
	var progress recipeProgress
	r, err := ss.cache.Get(ctx, recipeStatusPrefix+id)
	if err != nil {
		return progress, fmt.Errorf("load meal %s: %w", id, err)
	}
	defer func() { _ = r.Close() }()
	if err := json.NewDecoder(r).Decode(&progress); err != nil {
		return progress, fmt.Errorf("decode meal %s: %w", id, err)
	}
	return progress, nil
}

// Plan publishes placeholders before any recipe workers start.
func (ss *Store) Plan(ctx context.Context, hash string, plans []ai.RecipePlan) error {
	stored, err := ss.load(ctx, hash)
	if err != nil {
		return err
	}
	if stored.failed() != "" || stored.Redirect != "" {
		return fmt.Errorf("generation %s is no longer running", hash)
	}
	stored.Slots = make([]Slot, len(plans))
	for i, plan := range plans {
		if plan.GenerationID != "" {
			err := ss.saveRecipe(ctx, plan.GenerationID, recipeProgress{StartedAt: ss.now().UTC()}, cache.IfNoneMatch())
			if err != nil && !errors.Is(err, cache.ErrAlreadyExists) {
				return fmt.Errorf("initialize meal %s: %w", plan.GenerationID, err)
			}
		}
		stored.Slots[i].Plan = plan
	}
	return ss.save(ctx, hash, stored)
}

func (ss *Store) RecipeFailed(ctx context.Context, id string, cause error) error {
	if id == "" {
		return nil
	}
	return ss.saveRecipe(ctx, id, recipeProgress{Error: cause.Error()}, cache.Unconditional())
}

// RecipeDraft makes a persisted recipe visible while critique is still running.
func (ss *Store) RecipeDraft(ctx context.Context, hash string, index int, recipeHash string) error {
	return ss.publishRecipe(ctx, hash, index, recipeHash, false)
}

// RecipeReady enables saving the final, reviewed recipe in a slot.
func (ss *Store) RecipeReady(ctx context.Context, hash string, index int, recipeHash string) error {
	return ss.publishRecipe(ctx, hash, index, recipeHash, true)
}

func (ss *Store) publishRecipe(ctx context.Context, hash string, index int, recipeHash string, reviewed bool) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	stored, err := ss.load(ctx, hash)
	if err != nil {
		return err
	}
	if stored.failed() != "" || stored.Redirect != "" {
		return fmt.Errorf("generation %s is no longer running", hash)
	}
	if index < 0 || index >= len(stored.Slots) || recipeHash == "" {
		return fmt.Errorf("invalid ready recipe slot %d", index)
	}
	if id := stored.Slots[index].Plan.GenerationID; id != "" {
		return ss.saveRecipe(ctx, id, recipeProgress{RecipeHash: recipeHash, Reviewed: reviewed, StartedAt: stored.StartedAt}, cache.Unconditional())
	}
	stored.Slots[index].RecipeHash = recipeHash
	stored.Slots[index].Reviewed = reviewed
	return ss.save(ctx, hash, stored)
}

func (ss *Store) Load(ctx context.Context, hash string) (Status, error) {
	stored, err := ss.load(ctx, hash)
	if err != nil {
		return Status{}, err
	}
	for i, slot := range stored.Slots {
		if slot.Plan.GenerationID == "" {
			continue
		}
		progress, err := ss.recipe(ctx, slot.Plan.GenerationID)
		if err != nil {
			return Status{}, err
		}
		stored.Slots[i].RecipeHash = progress.RecipeHash
		stored.Slots[i].Reviewed = progress.Reviewed
	}
	return Status{
		Slots:    stored.Slots,
		Message:  stored.Message,
		Failed:   stored.failed(),
		Redirect: stored.Redirect,
	}, nil
}

func (ss *Store) load(ctx context.Context, hash string) (payload, error) {
	statusReader, err := ss.cache.Get(ctx, generationStatusCachePrefix+hash)
	if err != nil {
		return payload{}, fmt.Errorf("get generation status for hash %s: %w", hash, err)
	}
	defer func() {
		if err := statusReader.Close(); err != nil {
			slog.ErrorContext(ctx, "failed to close generation status reader", "hash", hash, "error", err)
		}
	}()

	var stored payload
	if err := json.NewDecoder(statusReader).Decode(&stored); err != nil {
		return payload{}, err
	}
	return stored, nil
}

func (ss *Store) save(ctx context.Context, hash string, status payload) error {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return fmt.Errorf("generation hash is required")
	}
	raw, err := json.Marshal(status)
	if err != nil {
		return fmt.Errorf("marshal generation status: %w", err)
	}
	if err := ss.cache.Put(ctx, generationStatusCachePrefix+hash, string(raw), cache.Unconditional()); err != nil {
		return fmt.Errorf("save generation status for hash %s: %w", hash, err)
	}
	return nil
}

func prependStatus(message, previous string) string {
	lines := strings.Split(strings.TrimSpace(message), "\n")
	if strings.TrimSpace(message) == "" {
		lines = nil
	}
	if previous = strings.TrimSpace(previous); previous != "" {
		lines = append(lines, strings.Split(previous, "\n")...)
	}
	if len(lines) > 5 {
		lines = lines[:5]
	}
	return strings.Join(lines, "\n")
}
