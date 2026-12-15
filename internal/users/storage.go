package users

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"careme/internal/auth"
	"careme/internal/cache"

	utypes "careme/internal/users/types"

	"github.com/samber/lo"
)

type Storage struct {
	cache cache.ListCache
}

var (
	errNotFound                = errors.New("user not found")
	errPartnerNotFound         = errors.New("partner account not found")
	errPartnerSelf             = errors.New("user cannot partner with themselves")
	errUserAlreadyHasPartner   = errors.New("user already has a partner")
	errPartnerUnavailable      = errors.New("partner is unavailable")
	errNoPartner               = errors.New("user does not have a partner")
	errNoIncomingPartner       = errors.New("user does not have an incoming partner request")
	errPartnershipInconsistent = errors.New("partnership is not reciprocal")
)

const (
	cookieName         = "careme_user"
	userPrefix         = "users/"
	emailPrefix        = "email2user/"
	shoppingListLimit  = 2
	shoppingListWindow = 7 * 24 * time.Hour
)

func NewStorage(c cache.ListCache) *Storage {
	return &Storage{cache: c}
}

// obviously needs to be better
func (s *Storage) List(ctx context.Context) ([]utypes.User, error) {
	userids, err := s.cache.List(ctx, userPrefix, "")
	if err != nil {
		return nil, err
	}
	var users []utypes.User
	for _, id := range userids {
		user, err := s.GetByID(id)
		if err != nil {
			return nil, err
		}
		users = append(users, *user)
	}
	return users, nil
}

func (s *Storage) GetByID(id string) (*utypes.User, error) {
	userBytes, err := s.cache.Get(context.TODO(), userPrefix+id)
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			return nil, errNotFound
		}
		return nil, err
	}
	defer func() {
		if err := userBytes.Close(); err != nil {
			slog.Error("failed to close user reader", "error", err)
		}
	}()
	decoder := json.NewDecoder(userBytes)

	var user utypes.User
	if err := decoder.Decode(&user); err != nil {
		return nil, fmt.Errorf("failed to unmarshal user: %w", err)
	}
	pruneDismissedRecipes(&user, time.Now())
	if err := normalizeShoppingLists(&user, time.Now()); err != nil {
		return nil, fmt.Errorf("invalid user shopping lists: %w", err)
	}
	return &user, nil
}

func (s *Storage) GetByEmail(email string) (*utypes.User, error) {
	normalized := normalizeEmail(email)
	id, err := s.cache.Get(context.TODO(), emailPrefix+normalized)
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			return nil, errNotFound
		}
		return nil, err
	}
	defer func() {
		if err := id.Close(); err != nil {
			slog.Error("failed to close user email reader", "error", err, "email", normalized)
		}
	}()
	data, err := io.ReadAll(id)
	if err != nil {
		return nil, fmt.Errorf("failed to read user ID: %w", err)
	}
	return s.GetByID(string(data))
}

type emailFetcher interface {
	GetUserEmail(ctx context.Context, userID string) (string, error)
}

func (s *Storage) FromRequest(ctx context.Context, r *http.Request, authClient auth.AuthClient) (*utypes.User, error) {
	clerkUserID, ok := authClient.GetUserIDFromRequest(r)
	if !ok {
		return nil, auth.ErrNoSession
	}
	return s.findOrCreateFromClerk(ctx, clerkUserID, authClient)
}

// interface for clerk client
func (s *Storage) findOrCreateFromClerk(ctx context.Context, clerkUserID string, emailFetcher emailFetcher) (*utypes.User, error) {
	user, err := s.GetByID(clerkUserID)
	if err == nil {
		return user, nil
	}

	if err != nil && !errors.Is(err, errNotFound) {
		return nil, err
	}

	primaryEmail, err := emailFetcher.GetUserEmail(ctx, clerkUserID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch user email from clerk: %w", err)
	}

	newUser := utypes.User{
		ID:          clerkUserID, // do we need this o be independent for housholds?
		Email:       []string{normalizeEmail(primaryEmail)},
		CreatedAt:   time.Now(),
		ShoppingDay: time.Saturday.String(),
	}
	if err := s.Update(&newUser); err != nil {
		return nil, fmt.Errorf("failed to create new user: %w", err)
	}
	if err := s.cache.Put(context.TODO(), emailPrefix+newUser.Email[0], newUser.ID, cache.Unconditional()); err != nil {
		return nil, fmt.Errorf("failed to index new user by email: %w", err)
	}
	slog.InfoContext(ctx, "created new user", "id", clerkUserID, "email", primaryEmail)
	return &newUser, nil
}

func (s *Storage) Update(user *utypes.User) error {
	return s.writeUser(user)
}

func (s *Storage) writeUser(user *utypes.User) error {
	if err := user.Validate(); err != nil {
		return fmt.Errorf("invalid user: %w", err)
	}
	pruneDismissedRecipes(user, time.Now())
	if err := normalizeShoppingLists(user, time.Now()); err != nil {
		return fmt.Errorf("invalid user: %w", err)
	}

	userBytes, err := json.Marshal(user)
	if err != nil {
		return fmt.Errorf("failed to marshal user: %w", err)
	}
	if err := s.cache.Put(context.TODO(), userPrefix+user.ID, string(userBytes), cache.Unconditional()); err != nil {
		return fmt.Errorf("failed to update user: %w", err)
	}
	return nil
}

// partner returns the other user in a pending or accepted partnership.
// It returns (nil, nil) when the user has no partnership.
func (s *Storage) partner(user *utypes.User) (*utypes.User, error) {
	if user == nil {
		return nil, fmt.Errorf("user is required")
	}

	partnerID := user.PartnerID
	if user.PendingPartnerID != "" {
		partnerID = user.PendingPartnerID
	}
	if partnerID == "" {
		return nil, nil
	}
	partner, err := s.GetByID(partnerID)
	if err != nil {
		return nil, fmt.Errorf("load partner: %w", errors.Join(errPartnershipInconsistent, err))
	}
	// Both records must describe the same pending or accepted relationship. A
	// one-sided reference can be left behind because the cache cannot update the
	// two user records atomically.
	if partnershipStageFor(user, partner) == partnershipStageNone {
		return nil, errPartnershipInconsistent
	}
	return partner, nil
}

type partnershipStage string

const (
	partnershipStageNone     partnershipStage = "none"
	partnershipStageOutgoing partnershipStage = "outgoing"
	partnershipStageIncoming partnershipStage = "incoming"
	partnershipStageLinked   partnershipStage = "linked"
)

func partnershipStageFor(user, partner *utypes.User) partnershipStage {
	if user == nil || partner == nil {
		return partnershipStageNone
	}
	switch {
	case user.PartnerID == partner.ID && partner.PartnerID == user.ID:
		return partnershipStageLinked
	case user.PartnerID == partner.ID && partner.PendingPartnerID == user.ID:
		return partnershipStageOutgoing
	case user.PendingPartnerID == partner.ID && partner.PartnerID == user.ID:
		return partnershipStageIncoming
	default:
		return partnershipStageNone
	}
}

func (s *Storage) requestPartner(currentUser *utypes.User, email string) error {
	partner, err := s.GetByEmail(email)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return errPartnerNotFound
		}
		return fmt.Errorf("find partner by email: %w", err)
	}
	if currentUser.ID == partner.ID {
		return errPartnerSelf
	}
	if currentUser.PartnerID != "" || currentUser.PendingPartnerID != "" {
		return errUserAlreadyHasPartner
	}
	if partner.PartnerID != "" || partner.PendingPartnerID != "" {
		return errPartnerUnavailable
	}

	currentUser.PartnerID = partner.ID
	// TODO: Partnership updates span two user records and are not atomic. Concurrent
	// requests handled by different servers can leave the relationship inconsistent.
	// Move this to transactional storage or use ETags for conditional writes.
	if err := s.writeUser(currentUser); err != nil {
		return fmt.Errorf("save outgoing partner request: %w", err)
	}
	partner.PendingPartnerID = currentUser.ID
	if err := s.writeUser(partner); err != nil {
		currentUser.PartnerID = ""
		rollbackErr := s.writeUser(currentUser)
		return fmt.Errorf("save incoming partner request: %w", errors.Join(err, rollbackErr))
	}
	return nil
}

func (s *Storage) acceptPartner(currentUser *utypes.User) error {
	if currentUser.PendingPartnerID == "" || currentUser.PartnerID != "" {
		return errNoIncomingPartner
	}
	partner, err := s.GetByID(currentUser.PendingPartnerID)
	if err != nil {
		return fmt.Errorf("load partner: %w", errors.Join(errPartnershipInconsistent, err))
	}
	if partnershipStageFor(currentUser, partner) != partnershipStageIncoming {
		return errPartnershipInconsistent
	}

	currentUser.PartnerID = currentUser.PendingPartnerID
	currentUser.PendingPartnerID = ""
	if err := s.writeUser(currentUser); err != nil {
		return fmt.Errorf("accept partner: %w", err)
	}
	return nil
}

func (s *Storage) unlinkPartner(currentUser *utypes.User) error {
	partnerID := currentUser.PartnerID
	if currentUser.PendingPartnerID != "" {
		partnerID = currentUser.PendingPartnerID
	}
	if partnerID == "" {
		return errNoPartner
	}
	partner, err := s.GetByID(partnerID)
	if err != nil {
		return fmt.Errorf("load partner: %w", errors.Join(errPartnershipInconsistent, err))
	}
	if partnershipStageFor(currentUser, partner) == partnershipStageNone {
		return errPartnershipInconsistent
	}

	currentPartnerID := currentUser.PartnerID
	currentPendingPartnerID := currentUser.PendingPartnerID
	currentUser.PartnerID = ""
	currentUser.PendingPartnerID = ""
	if err := s.writeUser(currentUser); err != nil {
		return fmt.Errorf("unlink current user: %w", err)
	}
	partner.PartnerID = ""
	partner.PendingPartnerID = ""
	if err := s.writeUser(partner); err != nil {
		currentUser.PartnerID = currentPartnerID
		currentUser.PendingPartnerID = currentPendingPartnerID
		rollbackErr := s.writeUser(currentUser)
		return fmt.Errorf("unlink partner: %w", errors.Join(err, rollbackErr))
	}
	return nil
}

func (s *Storage) removeRecipe(user *utypes.User, recipeHash string) (bool, error) {
	recipeHash = strings.TrimSpace(recipeHash)
	if recipeHash == "" {
		return false, fmt.Errorf("invalid recipe hash")
	}
	if user == nil {
		return false, fmt.Errorf("user is required")
	}

	filtered := lo.Filter(user.LastRecipes, func(recipe utypes.Recipe, _ int) bool {
		return recipe.Hash != recipeHash
	})
	if len(filtered) == len(user.LastRecipes) {
		return false, nil // not found
	}

	user.LastRecipes = filtered
	if err := s.Update(user); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Storage) ReplaceRecipe(user *utypes.User, oldHash string, replacement utypes.Recipe) (bool, error) {
	oldHash = strings.TrimSpace(oldHash)
	replacement.Hash = strings.TrimSpace(replacement.Hash)
	if oldHash == "" || replacement.Hash == "" {
		return false, fmt.Errorf("invalid recipe hash")
	}
	if user == nil {
		return false, fmt.Errorf("user is required")
	}

	replaced := false
	for i := range user.LastRecipes {
		if user.LastRecipes[i].Hash == oldHash {
			user.LastRecipes[i] = replacement
			replaced = true
			break
		}
	}
	if !replaced {
		return false, nil
	}
	if err := s.Update(user); err != nil {
		return false, err
	}
	return true, nil
}

func normalizeShoppingLists(user *utypes.User, now time.Time) error {
	if user == nil {
		return fmt.Errorf("user is required")
	}
	for i := range user.ShoppingLists {
		user.ShoppingLists[i].Hash = strings.TrimSpace(user.ShoppingLists[i].Hash)
		user.ShoppingLists[i].Name = strings.TrimSpace(user.ShoppingLists[i].Name)
		if user.ShoppingLists[i].Hash == "" || user.ShoppingLists[i].Name == "" || user.ShoppingLists[i].CompletedAt.IsZero() {
			return fmt.Errorf("shopping list at index %d is invalid", i)
		}
	}

	cutoff := now.Add(-shoppingListWindow)
	recent := lo.Filter(user.ShoppingLists, func(shoppingList utypes.ShoppingList, _ int) bool {
		return !shoppingList.CompletedAt.Before(cutoff)
	})
	slices.SortFunc(recent, func(a, b utypes.ShoppingList) int {
		return b.CompletedAt.Compare(a.CompletedAt)
	})

	unique := make([]utypes.ShoppingList, 0, min(len(recent), shoppingListLimit))
	for _, shoppingList := range recent {
		if _, found := lo.Find(unique, func(existing utypes.ShoppingList) bool {
			return strings.EqualFold(existing.Name, shoppingList.Name)
		}); found {
			continue
		}
		unique = append(unique, shoppingList)
		if len(unique) == shoppingListLimit {
			break
		}
	}
	user.ShoppingLists = unique
	return nil
}

func normalizeEmail(email string) string {
	// remove . from before @? or +<suffix?
	return strings.TrimSpace(strings.ToLower(email))
}

// SetRecipesSaved records the menu's decisions in a single profile update.
func (s *Storage) SetRecipesSaved(user *utypes.User, saved bool, recipes ...utypes.Recipe) error {
	if len(recipes) == 0 {
		return nil
	}
	if user == nil {
		return fmt.Errorf("user is required")
	}
	for _, recipe := range recipes {
		if strings.TrimSpace(recipe.Hash) == "" {
			return fmt.Errorf("recipe hash is required")
		}
		user.LastRecipes = slices.DeleteFunc(user.LastRecipes, func(r utypes.Recipe) bool { return r.Hash == recipe.Hash })
		user.DismissedRecipes = slices.DeleteFunc(user.DismissedRecipes, func(r utypes.Recipe) bool { return r.Hash == recipe.Hash })
		if saved {
			user.LastRecipes = append(user.LastRecipes, recipe)
		} else {
			user.DismissedRecipes = append(user.DismissedRecipes, recipe)
		}
	}
	return s.Update(user)
}

func pruneDismissedRecipes(user *utypes.User, now time.Time) {
	// Retain twice the cooldown window to leave a buffer around its boundary.
	cutoff := now.Add(-2 * utypes.RecipeCooldownWindow)
	user.DismissedRecipes = slices.DeleteFunc(user.DismissedRecipes, func(r utypes.Recipe) bool {
		return !r.CreatedAt.After(cutoff)
	})
}
