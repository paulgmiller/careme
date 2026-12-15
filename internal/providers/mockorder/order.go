// Package mockorder saves simulated cart transfers locally for eligible stores.
package mockorder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/httpx"
	ordertypes "careme/internal/orders/types"
	"careme/internal/routing"
)

type destination struct {
	transferURL string
	cachePrefix string
	accepts     func(string) bool
}

func ForAllLocations() destination {
	return destination{
		transferURL: "/mock/order-transfers",
		cachePrefix: "mock_order_transfers/",
		accepts:     func(string) bool { return true },
	}
}

func ForLFM(hasInventory func(string) bool) destination {
	return destination{
		transferURL: "/lfm/mock/order-transfers",
		cachePrefix: "lfm_mock_order_transfers/",
		accepts:     hasInventory,
	}
}

type handler struct {
	destination
	cache cache.Cache
	auth  auth.AuthClient
}

func (d destination) Register(routes routing.Registrar, c cache.Cache, authClient auth.AuthClient) {
	h := handler{destination: d, cache: c, auth: authClient}
	routes.Handle("POST "+d.transferURL, http.NewCrossOriginProtection().Handler(http.HandlerFunc(h.transfer)))
	routes.HandleFunc("GET "+d.transferURL+"/{id}", h.cart)
}

func (d destination) transferKey(userID, id string) string {
	return d.cachePrefix + userID + "/" + id
}

func validKey(id string) bool {
	return strings.TrimSpace(id) != "" && len(id) <= 255 && !strings.ContainsAny(id, "/\\") && id != "." && id != ".."
}

func (d destination) readTransfer(ctx context.Context, c cache.Cache, userID, id string) (ordertypes.Transfer, error) {
	reader, err := c.Get(ctx, d.transferKey(userID, id))
	if err != nil {
		return ordertypes.Transfer{}, err
	}
	defer func() { _ = reader.Close() }()
	var transfer ordertypes.Transfer
	err = json.NewDecoder(reader).Decode(&transfer)
	return transfer, err
}

// OrderView offers the local cart only for locations this destination accepts.
func (d destination) OrderView(ctx context.Context, c cache.Cache, input ordertypes.OrderViewInput) (*ordertypes.OrderView, error) {
	if !d.accepts(input.Location.ID) {
		return nil, nil
	}
	if input.UserID == "" {
		return nil, fmt.Errorf("mock order view requires an authenticated user ID")
	}
	transfer, err := d.readTransfer(ctx, c, input.UserID, input.ListKey)
	if err == nil {
		switch transfer.Status {
		case ordertypes.TransferApplied, ordertypes.TransferPending:
			return &ordertypes.OrderView{ReviewCartURL: transfer.CartURL}, nil
		case ordertypes.TransferFailed:
			return &ordertypes.OrderView{TransferFailed: true}, nil
		default:
			return nil, fmt.Errorf("unknown mock transfer status %q", transfer.Status)
		}
	}
	if !errors.Is(err, cache.ErrNotFound) {
		return nil, fmt.Errorf("read mock transfer: %w", err)
	}
	body, err := json.Marshal(ordertypes.TransferRequest{Items: input.Items, Location: input.Location, ZipCode: input.ZipCode, ReturnURL: input.ReturnURL})
	if err != nil {
		return nil, fmt.Errorf("encode mock transfer: %w", err)
	}
	return &ordertypes.OrderView{TransferURL: d.transferURL, TransferLabel: "Add to mock cart", IdempotencyKey: input.ListKey, TransferRequestJSON: string(body)}, nil
}

func (h *handler) transfer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid mock transfer", http.StatusBadRequest)
		return
	}
	var input ordertypes.TransferRequest
	if err := json.Unmarshal([]byte(r.PostForm.Get("transfer_request")), &input); err != nil {
		http.Error(w, "Invalid mock transfer", http.StatusBadRequest)
		return
	}
	if !h.accepts(input.Location.ID) {
		http.Error(w, "Unsupported mock cart location", http.StatusBadRequest)
		return
	}
	id := r.PostForm.Get("idempotency_key")
	returnURL, err := url.Parse(input.ReturnURL)
	if err != nil || returnURL.IsAbs() || returnURL.Host != "" || !strings.HasPrefix(input.ReturnURL, "/") || strings.HasPrefix(returnURL.Path, "//") || strings.ContainsAny(returnURL.Path, "\\\r\n") || !validKey(id) || len(input.Items) == 0 {
		http.Error(w, "Invalid mock transfer", http.StatusBadRequest)
		return
	}
	userID, ok := h.auth.GetUserIDFromRequest(r)
	if !ok {
		http.Error(w, "Sign in to transfer your cart", http.StatusUnauthorized)
		return
	}
	transfer, err := h.readTransfer(r.Context(), h.cache, userID, id)
	if errors.Is(err, cache.ErrNotFound) {
		// The mock accepts purchase quantities without external product matching.
		transfer = ordertypes.Transfer{TransferID: id, Status: ordertypes.TransferApplied, CartURL: h.transferURL + "/" + url.PathEscape(id)}
		for _, item := range input.Items {
			quantity := item.PackageQuantity()
			if quantity == 0 {
				continue
			}
			transfer.Items = append(transfer.Items, ordertypes.TransferItem{ProductID: item.ProductID, Name: item.Name, AcceptedQuantity: quantity})
		}
		body, err := json.Marshal(transfer)
		if err != nil {
			httpx.InternalError(r.Context(), w, err, "Unable to encode mock transfer")
			return
		}
		if err := h.cache.Put(r.Context(), h.transferKey(userID, id), string(body), cache.IfNoneMatch()); err != nil && !errors.Is(err, cache.ErrAlreadyExists) {
			httpx.InternalError(r.Context(), w, err, "Unable to save mock transfer")
			return
		}
	} else if err != nil {
		httpx.InternalError(r.Context(), w, err, "Unable to read mock transfer")
		return
	}
	http.Redirect(w, r, transfer.Destination(input.ReturnURL), http.StatusSeeOther)
}

// cart lets the local Review cart link display the mock's saved result.
func (h *handler) cart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !validKey(r.PathValue("id")) {
		http.Error(w, "Invalid mock transfer ID", http.StatusBadRequest)
		return
	}
	userID, ok := h.auth.GetUserIDFromRequest(r)
	if !ok {
		http.Error(w, "Sign in to review your cart", http.StatusUnauthorized)
		return
	}
	transfer, err := h.readTransfer(r.Context(), h.cache, userID, r.PathValue("id"))
	if errors.Is(err, cache.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		httpx.InternalError(r.Context(), w, err, "Unable to read mock transfer")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(transfer)
}
