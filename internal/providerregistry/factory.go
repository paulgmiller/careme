package providerregistry

import (
	"careme/internal/config"
)

type Factory struct{ config *config.Config }

func NewFactory(cfg *config.Config) Factory { return Factory{config: cfg} }

// TODO: Replace the temporary public-origin gate with provider configuration.
func (f Factory) previewProvidersEnabled() bool {
	return f.config.ResolvedPublicOrigin() != "https://careme.cooking"
}
