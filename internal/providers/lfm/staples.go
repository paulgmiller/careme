package lfm

import (
	"context"
	"fmt"
	"net/http"

	"careme/internal/ai"
	"careme/internal/providers/localfoodmarketplace"
)

type catalogClient interface {
	Fetch(context.Context, string, localfoodmarketplace.Selection) ([]ai.InputIngredient, error)
}

type staplesProvider struct {
	identityProvider
	client catalogClient
}

func NewStaplesProvider(httpClient *http.Client) staplesProvider {
	return staplesProvider{client: localfoodmarketplace.NewClient(httpClient)}
}

func catalogStore(id string) (store, error) {
	s, ok := lookupStore(id)
	if !ok || !s.publicInventory {
		return store{}, fmt.Errorf("no public LFM catalog for location %q", id)
	}
	return s, nil
}

func (p staplesProvider) FetchStaples(ctx context.Context, id string) ([]ai.InputIngredient, error) {
	s, err := catalogStore(id)
	if err != nil {
		return nil, err
	}
	return p.fetch(ctx, s, localfoodmarketplace.Selection{})
}

func (p staplesProvider) FetchWines(ctx context.Context, id string, _ []string) ([]ai.InputIngredient, error) {
	s, err := catalogStore(id)
	if err != nil {
		return nil, err
	}
	// Wine pairing is optional for markets without an alcoholic beverage category.
	if len(s.drinks.CategoryIDs) == 0 && len(s.drinks.SubcategoryIDs) == 0 {
		return nil, nil
	}
	return p.fetch(ctx, s, s.drinks)
}

func (p staplesProvider) fetch(ctx context.Context, s store, selection localfoodmarketplace.Selection) ([]ai.InputIngredient, error) {
	items, err := p.client.Fetch(ctx, s.baseURL, selection)
	if err != nil {
		return nil, fmt.Errorf("fetch LFM catalog for %s: %w", s.id, err)
	}
	return items, nil
}
