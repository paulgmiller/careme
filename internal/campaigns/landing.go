package campaigns

import (
	"context"
	"errors"
	"net/http"

	"careme/internal/auth"
	"careme/internal/campaigns/dinner"
	"careme/internal/httpx"
	"careme/internal/templates"
	utypes "careme/internal/users/types"
)

type landingUserLookup interface {
	FromRequest(context.Context, *http.Request, auth.AuthClient) (*utypes.User, error)
}

type landingHandler struct {
	campaign   dinner.Campaign
	name       string
	users      landingUserLookup
	authClient auth.AuthClient
}

func (h landingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, err := h.users.FromRequest(ctx, r, h.authClient)
	if err != nil && !errors.Is(err, auth.ErrNoSession) {
		httpx.InternalError(ctx, w, err, "unable to load account", "step", "get campaign user")
		return
	}
	data := struct {
		templates.Page
		Campaign       dinner.Campaign
		User           *utypes.User
		ServerSignedIn bool
		CampaignName   string
	}{
		Page:           templates.NewPage(ctx),
		Campaign:       h.campaign,
		User:           user,
		ServerSignedIn: user != nil,
		CampaignName:   h.name,
	}
	data.Title = h.campaign.Title
	data.Description = h.campaign.Blurb
	if err := templates.CampaignLanding.Execute(w, data); err != nil {
		httpx.InternalError(ctx, w, err, "template error", "step", "campaign template execute error")
	}
}

// Preserve links from older landing forms. New forms post directly to store search.
type planHandler struct {
	name string
}

func (h planHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	query.Set("campaign", h.name)
	query.Del("instructions")
	if _, err := dinner.Parse(query); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/locations?"+query.Encode(), http.StatusFound)
}
