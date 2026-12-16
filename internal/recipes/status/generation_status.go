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
	"careme/internal/parallelism"
)

const (
	recipeStatusPrefix          = "meal_status/"
	generationStatusCachePrefix = "generation_status/"
	recipeGenerationTimeout     = 10 * time.Minute
)

type Status struct {
	Message  string
	Failed   string
	Redirect string
}

type payload struct {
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
	// Serialize concurrent message updates within this process.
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

type RecipeProgress struct {
	Plan       ai.RecipePlan `json:"-"` // supplied by the saved menu
	RecipeHash string        `json:"recipe_hash,omitempty"`
	Reviewed   bool          `json:"reviewed,omitempty"`
	Error      string        `json:"error,omitempty"`
	StartedAt  time.Time     `json:"started_at"`
}

func (ss *Store) saveRecipe(ctx context.Context, id string, progress RecipeProgress, opts cache.PutOptions) error {
	raw, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	return ss.cache.Put(ctx, recipeStatusPrefix+id, string(raw), opts)
}

func (ss *Store) recipe(ctx context.Context, id string) (RecipeProgress, error) {
	var progress RecipeProgress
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

// Background records completed meals for reuse without imposing the interactive
// generation timeout on campaign and mail jobs.
type Background struct{ *Store }

func (Background) Plan(context.Context, string, []ai.RecipePlan) error { return nil }
func (Background) RecipeDraft(context.Context, string, string) error   { return nil }
func (Background) Update(context.Context, string, string) error        { return nil }
func (Background) RecipeFailed(context.Context, string, error) error   { return nil }

func (b Background) RecipeReady(ctx context.Context, id, recipeHash string) error {
	err := b.saveRecipe(ctx, id, RecipeProgress{RecipeHash: recipeHash, Reviewed: true}, cache.IfNoneMatch())
	if errors.Is(err, cache.ErrAlreadyExists) {
		return nil
	}
	return err
}

// ReuseRecipe returns a reviewed hash or waits for the original worker.
// An empty hash authorizes the caller to generate this meal.
func (ss *Store) ReuseRecipe(ctx context.Context, id string, inherited, retry bool) (string, error) {
	for {
		progress, err := ss.recipe(ctx, id)
		if err != nil {
			return "", err
		}
		if progress.Reviewed {
			return progress.RecipeHash, nil
		}
		if progress.Error != "" || ss.now().Sub(progress.StartedAt) >= recipeGenerationTimeout {
			if !retry {
				if progress.Error == "" {
					return "", fmt.Errorf("meal %s timed out", id)
				}
				return "", fmt.Errorf("meal %s failed: %s", id, progress.Error)
			}
			return "", ss.saveRecipe(ctx, id, RecipeProgress{StartedAt: ss.now().UTC()}, cache.Unconditional())
		}
		if !inherited {
			return "", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Plan initializes progress before the menu becomes visible.
func (ss *Store) Plan(ctx context.Context, hash string, plans []ai.RecipePlan) error {
	stored, err := ss.load(ctx, hash)
	if err != nil {
		return err
	}
	if stored.failed() != "" || stored.Redirect != "" {
		return fmt.Errorf("generation %s is no longer running", hash)
	}
	for _, plan := range plans {
		if plan.GenerationID == "" {
			return fmt.Errorf("menu %s contains a meal without a generation ID", hash)
		}
		err := ss.saveRecipe(ctx, plan.GenerationID, RecipeProgress{StartedAt: ss.now().UTC()}, cache.IfNoneMatch())
		if err != nil && !errors.Is(err, cache.ErrAlreadyExists) {
			return fmt.Errorf("initialize meal %s: %w", plan.GenerationID, err)
		}
	}
	return nil
}

func (ss *Store) RecipeFailed(ctx context.Context, id string, cause error) error {
	return ss.saveRecipe(ctx, id, RecipeProgress{Error: cause.Error(), StartedAt: ss.now().UTC()}, cache.Unconditional())
}

// RecipeDraft makes a persisted recipe visible while critique is still running.
func (ss *Store) RecipeDraft(ctx context.Context, id, recipeHash string) error {
	return ss.publishRecipe(ctx, id, recipeHash, false)
}

// RecipeReady enables saving the final, reviewed recipe.
func (ss *Store) RecipeReady(ctx context.Context, id, recipeHash string) error {
	return ss.publishRecipe(ctx, id, recipeHash, true)
}

func (ss *Store) publishRecipe(ctx context.Context, id, recipeHash string, reviewed bool) error {
	progress, err := ss.recipe(ctx, id)
	if err != nil {
		return err
	}
	if progress.Reviewed || progress.Error != "" || ss.now().Sub(progress.StartedAt) >= recipeGenerationTimeout {
		return fmt.Errorf("meal %s is no longer running", id)
	}
	if recipeHash == "" {
		return fmt.Errorf("meal %s has no recipe hash", id)
	}
	progress.RecipeHash = recipeHash
	progress.Reviewed = reviewed
	return ss.saveRecipe(ctx, id, progress, cache.Unconditional())
}

func (ss *Store) Load(ctx context.Context, hash string) (Status, error) {
	stored, err := ss.load(ctx, hash)
	if err != nil {
		return Status{}, err
	}
	return Status{
		Message:  stored.Message,
		Failed:   stored.failed(),
		Redirect: stored.Redirect,
	}, nil
}

// Meals joins a saved menu with live recipe progress in display order.
func (ss *Store) Meals(ctx context.Context, plans []ai.RecipePlan) ([]RecipeProgress, error) {
	meals, err := parallelism.MapWithErrors(plans, func(plan ai.RecipePlan) (RecipeProgress, error) {
		progress, err := ss.recipe(ctx, plan.GenerationID)
		progress.Plan = plan
		return progress, err
	})
	if err != nil {
		return nil, err
	}
	return meals, nil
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
