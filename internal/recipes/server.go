package recipes

import (
	"context"
	"fmt"
	"io"
	"sync"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/config"
	"careme/internal/locations"
	"careme/internal/recipes/critique"
	"careme/internal/recipes/status"
	"careme/internal/routing"
	"careme/internal/users"
)

type locServer interface {
	GetLocationByID(ctx context.Context, locationID string) (*locations.Location, error)
}

type generator interface {
	generateRecipes(ctx context.Context, p *generatorParams, save savePlan) (*ai.ShoppingList, error)
	regenerateRecipe(ctx context.Context, p *generatorParams, instructions []string, previous ai.ResponseRef) (*ai.Recipe, error)
	askQuestion(ctx context.Context, question string, previous ai.ResponseRef) (*ai.QuestionResponse, error)
}

type ExtGenerator = generator

// should probably be in ai package?
type ImageGen interface {
	GenerateRecipeImage(ctx context.Context, recipe ai.Recipe) (*ai.GeneratedImage, error)
	GenerateStepImage(ctx context.Context, recipe ai.Recipe, step int) (*ai.GeneratedImage, error)
}

type ImageStore interface {
	Exists(ctx context.Context, hash string) (bool, error)
	FromCache(ctx context.Context, hash string) (io.ReadCloser, error)
	Save(ctx context.Context, hash string, image *ai.GeneratedImage) error
}

type server struct {
	recipeio
	images             ImageStore
	imagegen           ImageGen
	generationStatuses *status.Store
	cfg                *config.Config
	storage            *users.Storage
	generator          generator
	locServer          locServer
	// should generation have this?
	wg             sync.WaitGroup
	clerk          auth.AuthClient
	critiques      critiqueStore
	shoppingMerger ShoppingQuantityMerger
	orderView      orderViewBuilder
}

type critiqueStore interface {
	Load(ctx context.Context, hash string) (*ai.RecipeCritique, error)
}

// NewHandler returns an http.Handler serving the recipe endpoints under /recipes.
// cache must be connected to generator or this will not work. Should we enfroce that by getting cache from generator?
func NewHandler(cfg *config.Config, storage *users.Storage, generator generator, locServer locServer, c cache.ListCache, images ImageStore, imagegen ImageGen, clerkClient auth.AuthClient, shoppingMerger ShoppingQuantityMerger, orderView orderViewBuilder) (*server, error) {
	if cfg == nil {
		return nil, fmt.Errorf("recipe config is required")
	}
	if orderView == nil {
		return nil, fmt.Errorf("order view builder is required")
	}
	s := &server{
		recipeio:           IO(c),
		images:             images,
		imagegen:           imagegen,
		generationStatuses: status.NewStore(c),
		cfg:                cfg,
		storage:            storage,
		generator:          generator,
		locServer:          locServer,
		clerk:              clerkClient,
		critiques:          critique.NewStore(c),
		shoppingMerger:     shoppingMerger,
		orderView:          orderView,
	}
	return s, nil
}

func (s *server) Register(mux routing.Registrar) {
	s.registerRecipeRoutes(mux)
	s.registerShoppingListRoutes(mux)
	// save/dimsiss
	s.registerSelectionRoutes(mux)
}

func (s *server) Wait() {
	s.wg.Wait()
}
