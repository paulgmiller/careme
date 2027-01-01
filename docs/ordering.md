# Cart transfers

Careme's shopping list submits a normal browser form to its ordering destination.
The destination handler owns authentication, product matching, cart writes,
idempotency and redirects. The shopping list renders an “Add to cart” form,
a saved cart link, or a failure label,
using a provider lookup during server rendering. It never polls from the browser.

This browser contract differs from the [MN Food Club proposal](mnfoodclub-ordering.openapi.yaml),
which describes a server-to-server JSON API. The Food Club adapter receives
Careme’s form and calls that upstream API. Applied transfers open the partner cart. Unresolved customers open the partner login handoff.
Upstream states stay inside the adapter.

## Browser form

`POST /<destination>/order-transfers` accepts two URL-encoded hidden inputs:

- `transfer_request`: the complete JSON-serialized `orders/types.TransferRequest`,
  containing the displayed `items`, source `location`, and local `return_url`.
  Each shopping item includes its optional `variant_id` from the saved catalog
  snapshot.
- `idempotency_key`: identifies one intended addition for this shopper and
  destination, normally the finalized shopping-list hash.
  The finalized key identifies the items and location; repeated posts reuse the
  saved result without comparing payloads. Redirects use the current validated
  request’s return URL; OAuth callbacks use their saved continuation’s return URL.

`OrderView` supplies the POST URL, serialized request, idempotency key, and button
copy. The native form submits once. On mobile the form and saved cart links use
the current tab. On desktop they request a new tab. Providers redirect to
the cart or sign-in with HTTP 303. Instacart's HTTPS shopping-list URL supports
opening the installed Instacart app. Return URLs target `#shopping-finalize-controls`
to land at the cart controls. HTMX refreshes only the cart/build controls with a GET
when the window regains focus, the document becomes visible, or Back/Forward restores a
cached page. The GET reads the saved transfer without submitting products again;
recipe cards and unsent form input stay in place. Overlapping refreshes are dropped.
Finalized lists without ordering controls show “Shopping list ready.” instead of
offering Build again. The provider handles sign-in during the transfer.
A native form cannot set a custom header. The Food Club adapter derives its
upstream `Idempotency-Key` from the authenticated Careme user and form key, since
Food Club scopes keys across the whole integration rather than by shopper.

Ingredients without a store product ID appear under “Have at home” and stay
out of the cart form. Products keep their store aisle or appear under “To buy”
when no aisle is available. The model can estimate a purchase from typical
weights or yields, such as garlic cloves sold by the pound or parsley sold by
the bunch. The page uses that quantity even when the size field is empty.
Only when `buy` is missing does the page display one unit with an “Estimated
quantity” label and send `buy: 1` in the cart form.
These rules apply to saved lists without changing the stored snapshot.
A list containing only excluded ingredients has no Add to cart form.

The authenticated shopper comes from the verified Careme session, never from
submitted JSON. A shopper whose session has expired is redirected to sign in,
then back to the shopping list to submit again. `return_url` must be an
application-local path; it is used for sign-in return and for returning to the
shopping list after a transfer.

## Kroger navigation

### Product and item identity

Kroger catalog search selects one priced item per product, preferring HIGH stock,
then LOW, then unknown inventory. Temporarily out-of-stock items remain excluded;
ties preserve API order. The selected item's `itemId` is retained as
`InputIngredient.VariantID`, together with that item's size and prices.
`ProductID` remains the recipe reference. Shared deduplication still collapses
repeated product IDs across searches. Independently selecting multiple variants
would require broader changes to recipe identity and merging.

Size-based selection remains an alternative for
[#1051](https://github.com/paulgmiller/careme/issues/1051). Inventory ranking applies
when catalogs are fetched again; existing cached catalogs and finalized shopping
snapshots retain their selected items.

Finalization loads food ingredients and each saved recipe's first wine pick,
combines both catalogs into one product-ID lookup, and merges their quantities
once. Each wine pick contributes one bottle per recipe; repeated wines are merged
like repeated food ingredients. Catalog metadata (VariantID, size, aisle, and name)
is attached before the complete shopping snapshot is saved. Page rendering reads
that snapshot without loading wine catalogs, enriching items, or appending wine.
Existing finalized snapshots remain unchanged.

Saving a recipe starts wine picking in the background. Finalization polls the
shared wine recommendation cache every 500 ms, so picking can finish on another
server. A saved WineSelection, including an empty wines array, means picking is
complete. Finalization does not start another pick. Wine polling waits at most
30 seconds. Missing results are logged as errors and treated as no wine for that
recipe, including background picks that failed without saving a result. Food
and completed wine picks still finalize. Request cancellation, cache read errors,
and decoding errors return errors without saving a shopping snapshot. The AI
quantity merge runs after input preparation.

Wine recommendations retain their existing ingredient-shaped JSON and
`wine_recommendations/` keys. The full candidate InputIngredient catalog is stored
separately at `wine_selection_ingredients/v1/<recipe hash>`. Older picks remain displayable;
without a matching catalog product they have no ordering variant ID. Cart transfer
uses only persisted shopping-item identifiers and performs no product-detail
lookup or availability recheck.

Kroger's catalog identity now includes `item-upc-v1/` to refresh old staples and
pantry snapshots. Wine candidates retain `wines/` keys and recommendations retain
`wine_recommendations/`; selected catalog rows use the separate
`wine_selection_ingredients/v1/` prefix.
Existing finalized food snapshots remain immutable. Transfers containing any item
without a selected UPC fail before writing the cart; recreate those lists from a
refreshed catalog. There is no migration from product ID or product-level `upc`:
multiple item UPCs make the original choice impossible to reconstruct safely.

See the checked-in `products.productModel` and `products.productItemModel` schemas
in `internal/providers/kroger/products/openapi.json` and
[Kroger's response documentation](https://www.postman.com/kroger/the-kroger-co-s-public-workspace/documentation/nryx3kn/kroger-partner-apis?entity=request-4826685-c459db82-57d0-49d8-9bcd-1f6550558606).

### Transfer flow

1. The POST checks the shopper’s encrypted per-user token and refreshes it when needed.
2. If a Kroger connection is needed, the browser opens Kroger OAuth. The shopper does not have to click a separate connect button.
3. OAuth continuation data preserves the request separately from order transfers.
   `/kroger/callback` validates the state cookie, ownership, and ten-minute age. It exchanges the authorization code, saves the
   encrypted token, and resumes the saved request.
4. After authorization, the callback redirects to the cart on success or to the Careme list on failure.
   Expired access tokens are refreshed internally.

No products are added on shopping-list page load. There are no transfer-status
or separate connection GET routes. Reloading the shopping list reads the saved
handoff to choose the form, cart link, or failure label. Reposting consults the
saved transfer without resubmitting products.

Kroger rejects the entire form with HTTP 400 if any product ID is empty, before
saving a transfer or contacting Kroger.

Kroger sends the requested `buy` quantity for each product, rounding
up to whole packages. Items with no `buy` are excluded. Successful writes record
accepted package quantities for each displayed item; the shopper reviews amounts and checkout in Kroger's cart.
A cart transfer never checks out or places an order.

## Failures and duplicate protection

OAuth denial, a missing code, or token exchange/storage errors return ordinary
HTTP errors on the provider route. They do not create an order transfer.

After authentication succeeds, the handler creates a pending transfer. Missing
selected item UPCs and cart write errors are saved as failed.
Successful transfers open the banner’s cart. Failed transfers return to the shopping list.
The shopping list replaces the form with “Add to cart failed.” for a failed
transfer. There is no retry control, and repeated posts or OAuth callbacks reuse
the saved result without another cart submission.

Pending and applied records show the cart link. A failed final save returns an
HTTP error and leaves the record pending. A cart write error can occur after
Kroger accepts products; failed therefore means success was not confirmed.

Only the shared `Transfer` result is stored in the transfer record. The request
is used during submission; OAuth continuation data preserves it separately
while connecting an account. Shopper
tokens are encrypted and keyed by Careme user, not transfer. Their expiry comes
from Kroger’s `expires_in`; the handler refreshes them one minute before expiry.

TODO: use cache ETags and `IfMatch` for transitions. Updates are unconditional
for now: concurrent attempts can overwrite results and can duplicate additions.
A failed final save leaves the record pending. This is not a guarantee of
at-most-once cart writes across concurrent requests.

The typed `TransferStatus` values are `pending`, `failed`, and `applied`.
Pending covers an in-flight attempt or a saved partner handoff awaiting login.
There is no separate provider code or custom JSON decoding.

The shared `TransferRequest` and `Transfer` types describe the submitted request
and stored result inside the handler; they are not a browser JSON API. Kroger
and mock transfer IDs use the idempotency key directly; Food Club retains its
partner-issued transfer ID. Local cache keys are scoped to the Careme user and
form idempotency key.
Records have no automatic expiry; OAuth state expires logically after ten minutes.
See [cache layout](cache-layout.md) for storage details.

## MN Food Club partner API

Set both `MNFOODCLUB_ORDER_API_URL` and `MNFOODCLUB_ORDER_ACCESS_TOKEN` to enable
`POST /mnfoodclub/order-transfers` for MN Food Club, TC Farm, and Nelson Grass
Farm delivery locations. They are separate from BigCommerce catalog credentials.
The API remains a proposal; no production host or token is assumed. HTTPS is
required except for HTTP localhost endpoints used in tests.

The adapter sends JSON to `/v1/cart-transfers` with the partner bearer token and
an integration-wide idempotency key derived from the Careme user ID and list key.
The authenticated shopper’s account email and the ZIP saved in the
`careme_zip_code` cookie from their location search are sent as identity hints.
The shopping form carries this optional `zip_code` alongside `location`; it is
separate from the store’s ZIP and omitted when no ZIP cookie is present.
Careme IDs are never passed as Food Club customer IDs. Customer-ID and
storefront-brand hints are currently omitted.

Each product is sent once. Package counts come from `buy`, rounded up to whole
packages; items with no `buy` are excluded. The shopping list already combines
product IDs and quantities, so the adapter forwards them directly. Recipe
measurements such as “2 cups” are never converted to package
counts. Every submitted item must have a nonempty product ID. A request
containing an empty or whitespace-only ID fails with HTTP 400 before saving a transfer or
contacting the partner. The page excludes pantry ingredients and supplies estimates
before building the form. The adapter also excludes
items with no `buy` from submitted requests and rejects a request with no
purchase quantities before contacting the partner.
The selected catalog variant is included when available in the finalized
shopping snapshot. Older snapshots and items without a selected variant omit it,
using the partner’s documented default variant selection.

An `applied` response saves the shared transfer result and returns the browser
to the partner cart. The shared result contains each product’s accepted and
rejected package quantities and rejection reason directly from the partner.
Partial and all-rejected responses remain applied and retain the supplied cart
link. The partner’s product IDs, totals, statuses, and cart URLs must be valid;
incomplete results fail the transfer instead of silently omitting products.

The partner’s `pending_login` response is converted to the shared `pending`
status inside the Food Club adapter and immediately redirects the browser to
the partner’s opaque handoff URL. Loading the shopping list later performs one
server-side GET for the saved partner transfer ID.
Once applied, the result and cart URL are updated and no further GET is needed.
While login remains pending, Review cart opens the saved partner handoff URL.
Lookup errors, including HTTP 404, fail the page; they never create a new transfer.
There is no browser polling or callback route.

Transfers are reserved before the POST and never automatically retried.
Operational errors or invalid responses are saved as failed, and the browser
returns to the shopping list’s failure label. Item results record only confirmed
acceptance or rejection; an API failure does not invent product rejections. A failed save returns HTTP 500.
Repeated native posts reuse the saved outcome; pending transfers redirect to
the handoff again. No request wrapper or customer-ID mapping is persisted. The partner response
embeds the shared `Transfer` plus `user_id`; TODO: save that customer-ID mapping
for future identity hints.

## Instacart shopping lists

Set `INSTACART_API_KEY` to enable `POST /instacart/order-transfers`. The provider
registry offers Instacart for Kroger, Albertsons family stores (including Safeway
and Haggen), ALDI, H-E-B, and Publix. Configured Instacart replaces the native
Kroger shopping option; without an Instacart key, configured native Kroger
ordering remains available. Whole Foods is excluded. Mock
mode still uses only the mock provider. Localhost and loopback `PUBLIC_ORIGIN`
hosts always select `https://connect.dev.instacart.tools`, overriding an explicit
production endpoint; use a development key locally. For other origins,
`INSTACART_BASE_URL` defaults to `https://connect.instacart.com` and can explicitly
select the development endpoint. `deploy/deploy.sh` explicitly sets the development
endpoint for `caremetest` staging, which requires a development API key. Production
uses the production endpoint. Both namespaces load `INSTACART_API_KEY` from their
own `instacart` secret; provision a production key in the `careme` namespace
before deploying.

Instacart follows the same native form, sign-in return, conditional reservation,
and saved `Transfer` flow as Kroger and MN Food Club. The key is the finalized
list hash, scoped to the authenticated Careme user. Reposts reuse the saved
outcome without comparing the submitted payload. There are no query-string
statuses, browser polling, extra recipe-handler interfaces, or multiple ordering
forms. Existing native Kroger transfers and connections are retained, but do not
control the Instacart option. New links include a `retailer_key` hint derived from
the source chain: prefixed store IDs use their prefix, while numeric Kroger IDs
use the stored chain name, lowercased with spaces replaced by hyphens (for example,
`QFC` becomes `qfc` and `Fred Meyer` becomes `fred-meyer`). Kroger's `FRED` alias
also maps to `fred-meyer`; a missing Kroger chain uses `kroger`. The QFC,
Fred Meyer, and Kroger keys were checked against Instacart's nearby-retailers API.
ALDI and Publix use `aldi` and `publix`; H-E-B's `heb` prefix maps to `h-e-b`.
These keys were also verified with the nearby-retailers API.
The hint is documented for recipe links; support on shopping-list links remains
experimental. Existing cached links retain their saved URLs. Shoppers can change
their retailer on Instacart. The cache-bound view reads the saved
result and supplies the existing form, review link, or failure label. View
rendering never calls Instacart.

Both the creation button and saved link use “Shop on Instacart” with the official
full-color carrot and approved dark CTA styling. Other providers retain their
existing controls.

The API request creates a shopping-list page with the products from the cart
form, including selected wines and items with estimated quantities. The full Careme return URL is sent both
in `instructions` and as `partner_linkback_url`. Nonempty selected variant IDs
are sent as `upcs`, alongside ingredient names. Among the providers currently
routed to Instacart, only Kroger supplies variant IDs, populated from item UPCs.
Thirteen-digit identifiers gain a leading zero to use the equivalent fourteen-digit
GTIN representation; twelve- and fourteen-digit values retain their format.
Instacart prioritizes UPC matching when supplied.
Source product IDs are not sent as Instacart identifiers. Source-store package
counts are not sent as measurements. Positive numeric recipe amounts with supported units become
`line_item_measurements`. Other amounts remain display text, and every original
amount is retained for review. No ingredient is omitted for an unknown unit.
Unlike catalog-based providers, Instacart requires nonempty item names and allows
items without product IDs.

An API success saves an `applied` handoff with the generated URL as `cart_url`.
This confirms creation of the shopping page, not acceptance of any cart products;
no accepted or rejected cart quantities are invented. A successful POST returns
the saved Instacart shopping page as the destination, including on repeat submissions.
Failed or pending handoffs return to the current request's local shopping-list URL.
The shopper selects a supported retailer, reviews matches and quantities,
and adds products to their cart on Instacart. Careme does not select the source
retailer or place an order.

API errors and invalid URLs save `failed`; repeated posts do not retry. A failed
confirmation save leaves `pending`, blocking another API submission. Pending
records without a generated URL render no cart action. Creation POSTs are never
automatically replayed or redirected, and the instrumented application HTTP client
is injected at construction, as with other ordering clients.

Generated links expire after 7 days. Transfer records remain saved history and
are not refreshed or recreated on page load. A different finalized list has its
own handoff. Legacy `instacart_shopping_links/` records are no longer read; only
shared transfers are persisted under `instacart_order_transfers/`.

## Local Food Marketplace preview

For known LFM storefronts with public priced inventory, “Add to mock cart”
opens a local simulation on preview deployments. It rounds purchase quantities
to whole packages, saves the result for the signed-in shopper and finalized
list, and opens it at `/lfm/mock/order-transfers/<id>`. The simulation makes
zero requests to the market. Production has no LFM ordering route.

Real ordering needs an LFM site key with the Customer Orders role, a verified
link between the shopper and the market customer, and the shopper’s eligible
distribution day and location. Careme must match each catalog variant to an
orderable customer unit and verify its current price and availability. LFM
documents creation of a customer order. Careme needs a partner-supported cart
that the shopper can review before committing, or a separate flow with explicit
order confirmation and verified handling of repeated submissions. See the
[LFM production API reference](https://integration.localfoodmarketplace.com/scalar/).

## Local development and E2E tests

With `ENABLE_MOCKS=1`, the mock order provider handles every location ID instead
of registering real ordering providers. No Kroger credentials, cart-token key,
or OAuth callback registration are needed. Generate and finalize a shopping
list, then submit “Add to mock cart”. The provider accepts items with `buy`
rounded up to whole packages and excludes items with no `buy`. Invalid
quantities are logged and use one package in every order provider. It saves a shared
`Transfer` and opens the cart. “Review cart” reopens the local `/mock/order-transfers/<id>` endpoint, which displays the saved
result as JSON. Repeated submissions reuse the result without adding again.

Mock transfers use `mock_order_transfers/<user ID>/<idempotency key>` and remain
separate from real provider records. The normal web E2E test follows this native
form POST through the redirect and checks the saved cart and the review link on the shopping list.
Kroger's own tests cover OAuth and upstream API contracts separately.

## Adding a destination

Register its POST and authentication callback routes through
`providerregistry.Factory.RegisterOrders`, then supply its location match and
cache-bound `OrderView` builder through `Factory.NewOrderViewBuilder(cache)`.
The adapter translates the shared request to the upstream
API and owns redirects and failure handling. Provider state does not belong in
the recipe handler or shared shopping-list UI.

The [MN Food Club mock walkthrough](mnfoodclub-mock.md) remains available at
`/mnfoodclub-demo/` with mocks enabled. It demonstrates the proposed upstream
partner API, not a production recipe ordering destination.

## Saved cart link on the shopping list

The server asks the configured provider for this signed-in viewer's saved
transfer using the finalized list key. Kroger reads one saved transfer record.
Completed and pending writes replace the form with “Review cart”. Failed transfers
show “Add to cart failed.” without a form. Missing transfers keep Add to cart.
Read or decoding errors fail the page request. There is no browser status fetch.
The saved handoff remains after checkout or cart edits; this is transfer history,
not a live cart read. A different finalized list has its own idempotency key.

### Future multiple-destination UI

The current view builder selects one destination. When adding multiple ordering
links, return an ordered collection of destination views from the registry and
pass it through the shopping-list and finalize-control views. Render one existing
handoff form or saved link per destination, with provider names on review links
and failures so the controls remain distinguishable. Keep eligibility and ordering
in the registry rather than the template.

Each destination must retain its own transfer state, provider cache prefix,
authentication, and idempotency handling. A saved or failed Kroger transfer must
not suppress the Instacart option, or vice versa. Preserve contextual errors for
transfer-read failures rather than silently dropping destinations. Test mixed
states, user isolation, empty purchasable lists, and finalize-control refreshes
before offering multiple links. No transfer-cache migration is needed merely to
render multiple destinations.
