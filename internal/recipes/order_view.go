package recipes

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"careme/internal/locations"

	ordertypes "careme/internal/orders/types"

	"careme/internal/ai"
)

type orderViewBuilder interface {
	OrderView(context.Context, ordertypes.OrderViewInput) (*ordertypes.OrderView, error)
}

func (s *server) populateOrderView(r *http.Request, view *shoppingListPageView) error {
	var items []ai.ShoppingItem
	for _, group := range view.Purchases {
		for _, item := range group.Items {
			if item.Buy == nil || strings.TrimSpace(item.ProductID) == "" {
				continue
			}
			items = append(items, item.ShoppingItem)
		}
	}
	var zipCode string
	if cookie, err := r.Cookie(locations.ZipCodeCookieName); err == nil {
		zipCode = cookie.Value
	}
	order, err := s.orderView.OrderView(r.Context(), ordertypes.OrderViewInput{
		UserID:   view.User.ID,
		ZipCode:  zipCode,
		Location: view.Location, Items: items, ListKey: view.Hash,
		ReturnURL: "/recipes?h=" + url.QueryEscape(view.Hash) + "#shopping-finalize-controls",
	})
	if err != nil {
		return err
	}
	if order != nil {
		// A new-tab POST can reopen the Careme app as a URL-only navigation on Android.
		order.SameTab = r.Header.Get("Sec-CH-UA-Mobile") == "?1" || strings.Contains(strings.ToLower(r.UserAgent()), "mobile")
		if len(items) == 0 {
			order.TransferURL = ""
		}
	}
	view.Order = order
	return nil
}
