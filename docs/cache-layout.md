# Cache Layout

## GitHub Actions Go caches

Both workflows use `.github/actions/setup-go` with `setup-go`'s built-in cache
disabled. Each job has two independent caches, using the prefix
`go-v2-<OS>-<runner image OS>-<architecture>-<resolved Go version>-<job ID>-<dependency hash>`.
The dependency hash covers `go.mod`, `go.sum`, `tools/tool.mod`, and `tools/tool.sum`.

- `<prefix>-modules` stores `go env GOMODCACHE`. Each job downloads and saves
  only its own required modules, so unrelated jobs cannot win a shared cache key
  with an incomplete dependency set. Manifest changes create a new entry.
- `<prefix>-build-<commit SHA>` stores `go env GOCACHE`, including compiled tools,
  packages, and successful test results. New commits restore the latest entry
  matching `<prefix>-build-`, then save updated results after the job succeeds.
  Exact hits reuse the existing entry; failed or cancelled jobs do not save.

GitHub's branch scoping applies: default-branch entries can seed PR jobs, while
PR entries are scoped to that PR's merge ref. All checks still run on cache hits;
Go decides whether compiled packages and test results can be reused. The `go-v2`
namespace bypasses the older shared `setup-go-*` snapshots; those expire normally.
No warm-up job or dependency-based check filtering is required.

To verify reuse, first let a PR run finish successfully and populate both caches.
Rerun the same workflow: both cache steps should report exact hits, with no new
Go module downloads. Then push a documentation-only commit to the same PR:
modules should still hit exactly, while builds restore the previous commit's
snapshot through the prefix and save a new snapshot after success. Compare the
check step and total job times, including cache restore/save overhead. Go may
still rerun tests whose tracked file or environment inputs differ.

## Application caches

Imperfect Foods uses the explicit demo location `imperfectfoods_demo` and the
daily 9 AM store-day boundary. Its signature is
`imperfectfoods-snapshot-v1/<SHA-256 of embedded snapshot.json>`, so replacing the
static product catalog invalidates ingredient and recipe hashes. Catalogs use
the existing `ingredients/` prefix; no credentials, raw API responses, or new
cache containers are needed. Wine candidates retain the existing
location/date/style wine cache policy.

MNFoodClub, HEB, and Whole Foods keep their existing signature schemes for size
mapping changes. Size fields may be empty in older cached catalogs or when the
source does not provide a size; cached catalogs gain size data when fetched again.
Existing finalized shopping lists retain their original snapshots. Farmers market
sizes are extracted on new photo uploads; existing photo inventories are not
reanalyzed automatically.

This project stores cache entries in:
- Local filesystem under `cache/` (default app cache)
- Local filesystem under `aldi/` (ALDI cache)
- Local filesystem under `albertsons/` (Albertsons-family cache)
- Local filesystem under `publix/` (Publix cache)
- Local filesystem under `wegmans/` (Wegmans cache)
- Local filesystem under `heb/` (HEB cache)
- Local filesystem under `publix/` (Publix cache)
- Local filesystem under `wholefoods/` (Whole Foods cache)
- Local filesystem under `farmersmarket/` (Farmers Market cache)
- Local filesystem under `recipe-images/` (recipe image cache)
- Azure Blob container `recipes` (default app cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `recipe-images` (recipe image cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `aldi` (ALDI cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `albertsons` (Albertsons-family cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `publix` (Publix cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `wegmans` (Wegmans cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `heb` (HEB cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `publix` (Publix cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `wholefoods` (Whole Foods cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)
- Azure Blob container `farmersmarket` (Farmers Market cache when `AZURE_STORAGE_ACCOUNT_NAME` is set)

Within a given cache backend, keys with `/` become subdirectories (filesystem) or blob prefixes (Azure).

## Key Prefixes

Meal steering uses immutable
`generation_slot_decision/<generation hash>/<started_at Unix nanoseconds>/<slot index>/<revision>`
records in the default app cache. A create-only write chooses either replacement
or reviewed completion for each slot revision. Only the generation owner updates
`generation_status/<generation hash>`; requests on other replicas write decisions.
Progress reads overlay accepted replacements to hide superseded drafts immediately.
New plans increment the slot revision. The start timestamp separates decisions
when a background job explicitly starts the same hash again. Older status entries
without revisions load as revision zero.

Whole-generation web retries persist `retry_of` in the existing `params/` payload.
Its parent generation hash contributes to the new hash only when present, so
existing hashes stay unchanged. Concurrent retries of the same parent share one
successor, selected by the existing create-only parameter write. The successor
keeps its own status, decisions, and shopping list; late work from the parent
cannot overwrite it. Steering remains shared by URL and does not affect
ingredient cache keys or persist a dietary preference.

Web, mail, and advertised-recipe jobs all require a successful create-only
parameter write before starting generation. A background job that encounters
existing parameters reuses the completed list if available; otherwise it returns
a contextual not-ready error without resetting the owner's status. Failed or
abandoned runs require the explicit web retry above. New background generations
complete required recipe images before persisting their list; cached lists are
reused without starting image work again.

New recipe parameters retain the actual store-local timestamp, including its time
of day. Timezone resolution preserves the instant; it does not select a shopping
day. Each provider registers its cache hashing implementation with `cachekey`.
Hashing applies the 9 AM local shopping-day boundary to timestamps with a nonzero
time component (hours, minutes, seconds, or nanoseconds). Exact midnight is treated
as an already resolved store day: legacy params stored dates this way, so daily
provider hashes remain stable without version metadata or a separate legacy path.
An actual timestamp at exactly midnight follows the same date-only rule.

Daily providers hash the resolved day; all MN Food Club, TC Farm, and Nelson Grass
Farm storefronts hash the Monday of that shopping week. Monday before 9 AM uses the previous week's key,
except for exact midnight, which represents a date-only Monday. The three delivery
storefronts (`mnfoodclub_delivery`, `tcfarm_delivery`, and
`nelsongrassfarm_delivery`) each hash their own location ID, keeping recipe plans,
parameters, and store context separate while sharing the same weekly cadence.
Explicit date-only input remains midnight in the store timezone and belongs to the
selected shopping day. Older daily MNFoodClub params now use weekly hashing too;
their recomputed hashes can change. TC Farm and Nelson Grass Farm no longer read
MN Food Club's shared weekly entries; each storefront generates its own recipes.

FNV byte order and Base64 encoding are unchanged. Kroger catalog signatures
are versioned below to retain selected item IDs; existing wine cache prefixes are unchanged.
Params retain their supplied timestamps and have no date-hash version marker.
Wine cache keys keep their existing calendar-date and style hashing formula.

| Prefix | Stored value | Written by | Read by |
| --- | --- | --- | --- |
| `location/` | JSON `locations.Location` keyed by store ID for providers without a location-cache version | `internal/locations/storage.go` location lookups and searches | `internal/locations/storage.go` lookup by ID |
| `location/kroger-v2/` | JSON `locations.Location` keyed by Kroger store ID, preserving the API chain name | Kroger location lookups and searches via `internal/locations/storage.go` | Kroger lookup by ID via `internal/locations/storage.go` |
| `shoppinglist/` | JSON `ai.ShoppingList` keyed by shopping hash; created atomically with `IfNoneMatch`, retaining the first completed result. Regeneration and finalization use hashes derived from their new parameters. | `internal/recipes/io.go` (`SaveShoppingList`) | `internal/recipes/io.go` (`FromCache`) |
| `kroger_cart_tokens/` | AES-GCM encrypted Kroger OAuth tokens keyed by Careme user ID | Kroger order handler OAuth callback and refresh | Kroger order handler |
| `mock_order_transfers/` | Shared cart-transfer results for all location IDs when mocks are enabled, keyed by authenticated user and idempotency key | Mock order POST | Mock order view builder and local cart-review route |
| `mnfoodclub_order_transfers/` | Shared transfer results keyed by Careme user and form idempotency key; transfer_id is the partner ID | MN Food Club order POST and server-side status refresh | Provider form route and order view builder |
| `instacart_order_transfers/` | Shared JSON `Transfer` keyed by Careme user ID and finalized-list idempotency key | Instacart order handler | Instacart order handler and cache-bound order view |
| `kroger_order_transfers/` | Shared `orders/types.Transfer` results keyed by authenticated user and transfer ID | Kroger transfer POST and OAuth callback | Provider browser POST and OAuth callback |
| `kroger_oauth_continuations/` | Posted request, user ID, idempotency key, and issued timestamp keyed by user and random OAuth state | Kroger authorization start | OAuth callback; accepted for ten minutes |
| `shopping_quantities/v7/` | JSON `[]shoppingPurchaseGroup` containing merged amounts, nullable buy quantities, ingredient names, selected variant IDs, sizes, and aisle details for food and selected wine, keyed directly by finalized shopping-list hash (`shopping_quantities/v7/<hash>`) | Finalize (Build Shopping List) handler | Shopping-list page handler (which posts displayed food and wine to Kroger) |
| `ingredients/` | JSON `[]ai.InputIngredient` keyed by location hash for staple caches, or by location/date/normalized wine style set for wine candidate caches | `internal/recipes/io.go` (`SaveInputIngredients`, `SaveIngredients`) via `internal/recipes/staples.go` (`FetchStaples`, `FetchWines`) | `internal/recipes/io.go` (`InputIngredientsFromCache`, `IngredientsFromCache`) via `internal/recipes/staples.go` (`FetchStaples`, `FetchWines`) and `internal/ingredients/server.go` |
| `pantry/query-categories-v1/` | JSON `[]ai.InputIngredient` keyed by the store-day location hash; categories include each originating Kroger pantry search term. This version bypasses older pantry snapshots without query categories. | `internal/recipes/staples.go` (`FetchPantry`) | `internal/recipes/staples.go` (`FetchPantry`) |
| `params/` | JSON `generatorParams` keyed by shopping hash; params no longer embed the resolved staple filter list | `internal/recipes/io.go` (`SaveParams`) | `internal/recipes/io.go` (`ParamsFromCache`) |
| `generation_status/` | JSON generation attempt (`started_at`, optional rolling `message`, optional reported `error`, optional result `redirect`, ordered `slots` containing meal-plan metadata and a final `recipe_hash` once each recipe finishes generation and revision) keyed by shopping hash for a full plan or by the URL-safe regeneration ID for a single-recipe update; older JSON records without slots show the planning stage | `internal/recipes/status/generation_status.go` via full-plan and single-recipe generation handlers, with progress updates from `internal/recipes/generator.go` | `internal/recipes/status/generation_status.go` via progressive shopping-list polling, single-recipe spinner, result redirect, and retry handling |
| `recipe_prompts/` | JSON `ai.PromptRecord` (`created_at`, `response_id`, `model`, optional `instructions`, optional `previous_response_id`, OpenAI `input`) keyed by `<response_id>.json` for recipe generation evals | `internal/recipes/prompts/recorder.go` via `internal/ai/client.go` for successful initial generation and regeneration responses | Admin prompt endpoints in `internal/recipes/prompts/admin.go` and eval-building workflows that find the response ID on `shoppinglist/` records, then join prompt fields with `recipe_critiques/` |
| `recipe/` | JSON `ai.Recipe` (one recipe per hash) | `internal/recipes/io.go` (`SaveShoppingList`) | `internal/recipes/io.go` (`SingleFromCache`) |
| `recipe_images/` | WebP bytes for single-recipe dish images keyed by recipe hash in the dedicated `recipe-images` cache backend | `internal/recipes/image.go` (`SaveRecipeImage`) via `internal/recipes/server.go` (`POST /recipe/{hash}/image`) | `internal/recipes/image.go` (`RecipeImageFromCache`, `RecipeImageExists`) via `internal/recipes/server.go` (`GET /recipe/{hash}/image`, `handleSingle`) |
| `recipes/steps/` in the `recipe-images` backend | Generated instruction sketch bytes keyed by `<recipe_hash>/<one-based_step_number>` | `internal/recipes/step_image_controller.go` after a signed-in step image request | Recipe page and public step image endpoint |
| `wine_recommendations/` | JSON ingredient-shaped wine picks and commentary keyed by recipe hash | `internal/recipes/wine.go` (`SaveWine`) via `internal/recipes/server.go` (`handleWine`) | `internal/recipes/wine.go` (`WineFromCache`) via `internal/recipes/server.go` (`handleWine`) |
| `recipe_selection/` | JSON `recipeSelection` (`saved_hashes`, `dismissed_hashes`, `updated_at`) keyed by `<user_id>/<origin_hash>` | `internal/recipes/selection.go` (`saveRecipeSelection`) via `internal/recipes/server.go` (`handleSaveRecipe`, `handleDismissRecipe`) | `internal/recipes/selection.go` (`loadRecipeSelection`) via `internal/recipes/server.go` (`handleRegenerate`, `handleFinalize`, `handleRecipes`) |
| `recipe_thread/` | JSON `[]RecipeThreadEntry` (Q/A thread for a recipe hash) | `internal/recipes/thread.go` (`SaveThread`) | `internal/recipes/thread.go` (`ThreadFromCache`) |
| `recipe_feedback/` | JSON `feedback.Feedback` (`cooked`, `stars`, `comment`, `updated_at`) per recipe hash | `internal/recipes/feedback.go` (`SaveFeedback`) using `internal/recipes/feedback/model.go` (`Marshal`) via `internal/recipes/server.go` (`handleFeedback`) | `internal/recipes/feedback.go` (`FeedbackFromCache`) using `internal/recipes/feedback/model.go` (`Decode`) and `internal/recipes/server.go` (`handleSingle`, `handleFeedback`) |
| `recipe_critiques/` | JSON `ai.RecipeCritique` (`schema_version`, `overall_score`, `summary`, `strengths`, `issues`, `suggested_fixes`, `model`, `critiqued_at`) per recipe hash | `internal/recipes/critique.go` (`SaveCritique`) via `internal/recipes/generator.go` (`GenerateRecipes`) after OpenAI recipe generation/regeneration | `internal/recipes/critique.go` (`CritiqueFromCache`) for internal analysis and future tuning workflows |
| `ingredient_grades/` | JSON `ai.InputIngredient` with embedded `grade` (`score`, `reason`); embeddings are excluded keyed by `<cache_version>/<ingredient_hash>` | `internal/ingredients/grading/store.go` (`Save`) via `internal/ingredients/grading/cache.go` (`GradeIngredients`) during recipe ingredient prioritization and admin inspection | `internal/ingredients/grading/store.go` (`Load`) via `internal/ingredients/grading/cache.go` (`GradeIngredients`) and `internal/ingredients/server.go` (`GET /ingredients/{hash}/graded`) |
| `ingredient_embeddings/` | JSON embedding vector keyed by `<embedding_model>/<dimensions>/description-v1/<SHA256(trimmed_description)>` | `internal/ingredients/embeddings` after grading | `internal/ingredients/embeddings`, independently of grade cache hits |
| `ingredient_grade_reviews/` | JSON `gradereview.Review` with the graded ingredient snapshot (without embeddings), human verdict (`too_high`, `correct`, or `too_low`), and review time, keyed by `catalog-v1/<ingredient_hash>/<score>`; reviews are shared across stores for the same ingredient and score. Legacy `<cache_version>/<ingredient_hash>` reviews remain stored separately | Standalone `cmd/ingredientreview` web app | Offline ingredient-grade evaluation and calibration workflows |
| `locations/` in the `farmersmarket` backend | JSON shared farmers market metadata (`id`, submitted names, average lat/lon, nearest ZIP, photo count, timestamps) keyed by farmers market location ID | `internal/farmersmarket` upload handler/store | `internal/farmersmarket` location backend and upload merge logic |
| `inventory/` in the `farmersmarket` backend | JSON `{cached_at, ingredients}` keyed by `<farmersmarket_location_id>/<YYYY-MM-DD>.json`; item brand is the visible farm/stall/store name when available, otherwise `Farmers market` | `internal/farmersmarket` upload handler/store after GPT image extraction | `internal/farmersmarket` staples provider reads the freshest cached list from the last 24 hours via recipe generation |
| `analysis_jobs/` in the `farmersmarket` backend | JSON farmers market photo analysis progress (`user_id`, `state`, photo/ingredient counts, message, redirect URL, error, timestamps) keyed by random upload job ID | `internal/farmersmarket` htmx upload handler while photo analysis runs | `internal/farmersmarket` status polling endpoint so any web replica can render progress |
| `users/` | JSON `users/types.User` by user ID, including saved recipe summaries in `last_recipes`, 14-day dismissal summaries in `dismissed_recipes`, up to two seven-day shopping-list pointers labeled with store names, an optional `partner_id`, and an optional incoming `pending_partner_id`; the reserved partner-sharing-disabled ID occupies the partner slot without identifying another user | `internal/users/storage.go` (`Update` and partner relationship operations) | `internal/users/storage.go` (`GetByID`, `List`, and partner lookup) |
| `email2user/` | Plain text user ID keyed by normalized email | `internal/users/storage.go` (`FindOrCreateFromClerk`) | `internal/users/storage.go` (`GetByEmail`) |
| `location-store-requests/` | JSON `{store_id, zip, requested_at}` for stores present in location search but not yet supported for staples | `internal/locations/locations.go` (`POST /locations/request-store`) | Operational triage from shared cache/blob storage |
| `aldi/stores/` | JSON `aldi.StoreSummary` keyed by prefixed ALDI location ID | `cmd/aldi` and `internal/providers/aldi` cache helpers | `internal/providers/aldi` location backend |
| `albertsons/stores/` | JSON `albertsons.StoreSummary` keyed by prefixed Albertsons-family location ID | `cmd/albertsons` and `internal/providers/albertsons` cache helpers | `internal/providers/albertsons` location backend |
| `albertsons/store_locations.json` | JSON `[]storeindex.Entry` spatial index for Albertsons-family stores (`id`, `lat`, `lon`) | `cmd/albertsons` rebuilds after sync | `internal/providers/albertsons` location backend |
| `albertsons/store_url_map.json` | JSON object mapping store URL to prefixed Albertsons-family location ID | `cmd/albertsons` and `internal/providers/albertsons` cache helpers | `cmd/albertsons` incremental sync |
| `albertsons/reese84/latest.json` | JSON `albertsons.CookieRecord` containing the freshest ACME/Albertsons-family `reese84` cookie plus metadata | `cmd/reese84 -site albertsons -container albertsons` | `internal/providers/albertsons` staples/search cookie resolver |
| `albertsons/reese84/history/` | JSON `albertsons.CookieRecord` append-only history keyed by fetch timestamp | `cmd/reese84 -site albertsons -container albertsons` | Operational debugging and manual rollback/reference |
| `aldi/store_locations.json` | JSON `[]storeindex.Entry` spatial index for ALDI stores (`id`, `lat`, `lon`) | `cmd/aldi` rebuilds after sync | `internal/providers/aldi` location backend |
| `heb/stores/` | JSON `heb.StoreSummary` keyed by prefixed HEB location ID | `cmd/heb` and `internal/heb` cache helpers | `internal/heb` location backend |
| `heb/store_locations.json` | JSON `[]storeindex.Entry` spatial index for HEB stores (`id`, `lat`, `lon`) | `cmd/heb` rebuilds after sync | `internal/heb` location backend |
| `heb/store_url_map.json` | JSON object mapping store URL to prefixed HEB location ID | `cmd/heb` and `internal/heb` cache helpers | `cmd/heb` incremental sync |
| `heb/reese84/latest.json` | JSON `heb.Reese84Record` containing the freshest HEB `reese84` cookie plus metadata | `cmd/reese84 -site heb -container heb` | `internal/heb` staples provider |
| `heb/reese84/history/` | JSON `heb.Reese84Record` append-only history keyed by fetch timestamp | `cmd/reese84 -site heb -container heb` | Operational debugging and manual rollback/reference |
| `heb/build_id/latest.json` | JSON `heb.BuildIDRecord` containing the latest HEB Next.js data build ID | `internal/heb` staples provider after discovery | `internal/heb` staples provider before category fetches |
| `publix/stores/` | JSON `publix.StoreSummary` keyed by numeric Publix store ID | `cmd/publix` and `internal/providers/publix` cache helpers | `internal/providers/publix` location backend |
| `publix/store_locations.json` | JSON `[]storeindex.Entry` spatial index for Publix stores (`id`, `lat`, `lon`) | `cmd/publix` rebuilds after sync | `internal/providers/publix` location backend |
| `publix/store_url_map.json` | JSON object mapping numeric Publix store ID to canonical location URL | `cmd/publix` and `internal/providers/publix` cache helpers | `cmd/publix` incremental sync |
| `publix/missing_store_ids.json` | JSON array of numeric Publix store IDs known to redirect back to `/locations` | `cmd/publix` and `internal/providers/publix` cache helpers | `cmd/publix` incremental sync |
| `publix/abck/latest.json` | JSON `publix.AbckRecord` containing the freshest Publix `_abck` cookie plus metadata | `cmd/publixabck` | `internal/providers/publix` staples cookie resolver |
| `publix/abck/history/` | JSON `publix.AbckRecord` append-only history keyed by fetch timestamp | `cmd/publixabck` | Operational debugging and manual rollback/reference |
| `wegmans/stores/` | JSON `wegmans.StoreSummary` keyed by numeric Wegmans store ID | `cmd/wegmans` and `internal/providers/wegmans` cache helpers | `internal/providers/wegmans` location backend |
| `wegmans/store_locations.json` | JSON `[]storeindex.Entry` spatial index for Wegmans stores (`id`, `lat`, `lon`) | `cmd/wegmans` rebuilds after sync | `internal/providers/wegmans` location backend |
| `wholefoods/stores/` | JSON `wholefoods.StoreSummaryResponse` keyed by Whole Foods store ID | `cmd/wholefoods` and `internal/providers/wholefoods` cache helpers | `internal/providers/wholefoods` location backend |
| `wholefoods/store_locations.json` | JSON `[]storeindex.Entry` spatial index for Whole Foods stores (`id`, `lat`, `lon`) | `cmd/wholefoods` rebuilds after sync | `internal/providers/wholefoods` location backend |
| `wholefoods/store_url_map.json` | JSON object mapping store URL to Whole Foods store ID | `cmd/wholefoods` and `internal/providers/wholefoods` cache helpers | `cmd/wholefoods` when `-stores` is not provided |

## Recipe identity and structured properties

`ai.Recipe.ComputeHash` produces the URL-safe, padded Base64 encoding of an FNV-128a content hash. Recipe hashes are identities, not merely cache optimizations: they appear in recipe routes and connect a recipe to its dependent records and user state.

The legacy portion of the hash writes these values in order:

1. Title and description.
2. Legacy cook-time and cost strings.
3. Each ingredient's name, quantity, and price, preserving ingredient order.
4. Each instruction string, preserving instruction order.
5. Health text and drink pairing.

When any structured recipe property is present, the hash appends this pipe-delimited payload:

```text
|35|4|21|540|2|stovetop|oven|
```

Fields are total minutes, servings, estimated total cost in dollars, calories per serving, cooking-method count, and each cooking method in order. The decimal integers and cooking-method enum values cannot contain `|`, so the separators give every value an unambiguous boundary. The method count makes the variable-length tail explicit. Field and cooking-method order are significant.

The suffix is enabled by comparing the complete `RecipeProperties` value with its Go zero value, so adding a property cannot be missed by a hand-maintained presence predicate. That detection does not make a new field part of the payload automatically: adding a hash input requires an explicit format change.

Recipe hashes are used by or stored in:

- `recipe/<hash>` recipe records and `/recipe/{hash}` routes.
- `recipes/<hash>` in the dedicated `recipe-images` backend.
- `wine_recommendations/<hash>`, `recipe_thread/<hash>`, `recipe_feedback/<hash>`, and `recipe_critiques/<hash>`.
- recipe-regeneration job identity.
- `recipe_selection/<user_id>/<origin_hash>` values in `saved_hashes` and `dismissed_hashes`.
- `users/<user_id>` entries in `last_recipes[].hash` and `dismissed_recipes[].hash`.

Compatibility implications:

- Shopping purchase recommendations use `shopping_quantities/v7/`. Existing v7 records remain readable. New snapshots preserve ingredient names in `Name` for display and order matching, without overwriting them with catalog titles. Build combines food and the first selected wine from each recipe, merges quantities, and caches the prepared rows before redirecting. Selected variant IDs, sizes, and aisle details are saved so page loads never reload catalogs or call the quantity model. The first successful merge is stored directly under the finalized shopping-list hash, which includes recipes, store, and date. Later wine picks or catalog changes do not regenerate that snapshot. The catalog is filtered to referenced product IDs before merging. Missing food catalog snapshots leave needs unresolved; other cache errors stop the request. Wine is optional only after its polling deadline expires.
- Recipes with no structured properties omit the structured-properties payload, preserving their legacy hash exactly.
- Adding any structured property to an otherwise identical legacy recipe produces a new hash and therefore a new recipe identity.
- Changing a structured-property value or cooking-method order also produces a new identity.
- There is no automatic alias or migration from an old hash to a new hash. Dependent images, wine recommendations, threads, feedback, critiques, saved/dismissed selections, and saved-recipe references remain under the old identity unless an explicit migration rewrites every dependent record. During diagnostics, compare the cached recipe's properties and recomputed hash before treating a missing dependent record as data loss.
- If the structured-property layout changes in the future, introduce an explicit marker such as `recipe-properties-v2` and document its migration behavior here.

## Notes

Recipe cooldown history lives in `users/<user_id>`: `last_recipes` contains saved
recipes and `dismissed_recipes` contains recent dismissals, using the same recipe
summary shape. Saving or dismissing moves the recipe between these lists and
refreshes its timestamp. Dismissals at least 14 days old (twice the seven-day cooldown window) are
pruned on user reads and writes; saved recipes are retained. The former `recipe_decisions/`
records are no longer read or written and can be removed. Menu-specific
`recipe_selection/` records are retained independently for historical analysis;
they capture the latest saved/dismissed state per menu, not an action log.

- Cache backend selection is in `internal/cache/azure.go` (`MakeCache`).
- Most app caches use the default cache created via `cache.MakeCache()` / `cache.EnsureCache("recipes")`.
- ALDI locations use a separate cache created via `cache.EnsureCache("aldi")`.
- Albertsons-family locations use a separate cache created via `cache.EnsureCache("albertsons")`.
- Albertsons-family `reese84` cookie refresh also uses `cache.EnsureCache("albertsons")`; the latest record is overwritten while timestamped history remains append-only.
- Wegmans locations use a separate cache created via `cache.EnsureCache("wegmans")`.
- HEB locations use a separate cache created via `cache.EnsureCache("heb")`.
- HEB `reese84` cookie refresh also uses `cache.EnsureCache("heb")`; the latest record is overwritten while timestamped history remains append-only.
- Publix uses a separate cache created via `cache.EnsureCache("publix")`; it does not share the `recipes` container/directory.
- Publix `_abck` cookie refresh also uses `cache.EnsureCache("publix")`; the latest record is overwritten while timestamped history remains append-only.
- Recipe images use a separate cache created via `cache.EnsureCache("recipe-images")`; they do not share the main `recipes` container/directory.
- Whole Foods uses a separate cache created via `cache.EnsureCache("wholefoods")`; it does not share the `recipes` container/directory.
- Farmers Market uses a separate cache created via `cache.EnsureCache("farmersmarket")`; it does not share the `recipes` container/directory.
- Local cache paths when filesystem backend is used. are
  - `recipes/` for most app data,
  - `recipe-images/` for recipe images,
  - `aldi/` for ALDI data,
  - `albertsons/` for Albertsons-family data,
  - `heb/` for HEB data,
  - `publix/` for Publix data,
  - `wegmans/` for Wegmans data
  - `wholefoods/` for Whole Foods data
  - `farmersmarket/` for Farmers Market data
- Blob names in Azure match the same key strings listed above inside their respective containers.
- `internal/ingredients/cachekey.ForStore` owns the staple ingredient hash suffix, shared by recipe params and cached produce scoring. It uses raw URL-safe Base64 of FNV-64a over location ID, the supplied store date (`YYYY-MM-DD`), and backend staple signature, in that order. The `ingredients/` prefix and existing hashes are unchanged.
- Live MN Food Club, TC Farm, and Nelson Grass Farm store IDs use a backend signature computed as the lowercase hexadecimal SHA-256 hash of `mnfoodclub-bigcommerce-v1` followed by the static produce share descriptions, joined with newlines (no trailing newline). This invalidates the former scraped staple snapshots; share inventory changes also change the signature automatically. The API import includes every page of visible, available products across all categories, excludes tracked out-of-stock products and disabled variants, and appends the static produce share ingredients. Each static entry includes its share name and carries a preassigned 10/10 grade; the November 2–7 inventory has 36 entries across six shares and no listed substitutions. Wine candidates include every page of BigCommerce category 178 (Wine & Wine Alternatives). They use style/location/date wine cache keys under `wines/`. Staples retain the store-day `ingredients/` layout, with each delivery storefront using its own Monday hash; there is no new container or prefix.
- Kroger location entries use `location/kroger-v2/<store ID>`. This version invalidates legacy `location/<Kroger store ID>` entries so Kroger locations reload their API chain names. Legacy entries remain stored but are not read by Kroger lookups. Other providers retain their existing keys; Walmart relies on those entries because its backend does not support lookup by ID. Location snapshots inside saved recipe parameters are separate and retain their original values.
- MNFoodClub delivery searches return three storefronts with stable IDs: `mnfoodclub_delivery` (MN Food Club), `tcfarm_delivery` (TC Farm), and `nelsongrassfarm_delivery` (Nelson Grass Farm), each with coordinates from the current search and the same delivery coverage. All three delivery IDs and other `mnfoodclub_*` IDs bypass reads and writes in the `location/` cache, including any previously cached search points. Lookup by ID resolves directly through the backend to its Blaine coordinates. Ingredient and recipe caches use each storefront’s own ID, Monday shopping-week date, and backend staple signature. The storefronts retain separate ingredient, recipe, and parameter cache entries. Renaming TC Farm and Nelson Grass Farm leaves these canonical hashes unchanged; wine candidate keys include the storefront ID and are fetched again under the new IDs.
- Live `smithbrothersfarms_*` store IDs use the lowercase hexadecimal SHA-256 hash of the ordered produce, meat/poultry, dairy/eggs, yogurt, organic harvest-box, and standard harvest-box URLs followed by the parser version (`v1`), joined with newlines with no trailing newline. They use the existing `ingredients/` layout with the store-local shopping date anchored to Monday after applying the 9 AM boundary, matching MN Food Club’s weekly policy. Ingredient and recipe hashes are shared throughout that shopping week; non-Monday daily hashes are no longer used for new requests, while existing shared hash links retain their saved lists. No new cache container or key prefix is added. Box contents are fetched live on a cache miss and replace whole-box products. Synthetic ingredient IDs use `smithbrothersfarms_<box-slug>_<SHA-256 of bullet text>`, keeping the two boxes distinct and IDs stable across list reordering. Each box ingredient includes its box name and a preassigned 10/10 produce-share grade, with no individual price or quantity.
- Smith Brothers Farms searches use the stable `smithbrothersfarms_delivery` ID with the current search coordinates in either approximate delivery box. All `smithbrothersfarms_*` IDs bypass reads and writes in `location/`. Lookup by the stable ID resolves to the Kent headquarters coordinates. Ingredient and recipe caches use the stable ID and backend signature; seasonal contents refresh on the next uncached weekly fetch.
- Full Circle's `fullcircle_delivery` catalog uses the existing `ingredients/` layout, with the store-local shopping date anchored to Monday after the 9 AM boundary. The signature is lowercase hexadecimal SHA-256 of `fullcircle-public-catalog-v2` followed by each ordered category URL and name (Dairy, Meat, Grains & Rice), then each temporary produce-box ingredient's product ID, description, and size, joined with newlines and no trailing newline. This invalidates catalog-only snapshots and automatically invalidates ingredient and recipe hashes when box contents or quantities change. No new cache prefix or container is added. Live product IDs use `fullcircle_<ProductListingId>`; the ten user-supplied box items use `fullcircle_produce_box_<lowercase_name_with_underscores>`, retain quantities in `Size`, have no individual prices, and carry preassigned 10/10 produce-share grades. Public sample CSA contents remain excluded; the temporary box is supplied by the user rather than fetched from an account.
- Staple `ingredients/` cache keys derive from location ID, date, and a versioned backend staple signature (for example `kroger-staples-v1` or `wholefoods-staples-v1`), so Kroger and Whole Foods locations do not share staple caches and staple-definition changes can invalidate caches intentionally.
- Recipe image cache keys are stable per recipe hash, so prompt or model changes do not orphan previously generated images.
- Recipe records store `instructions` as a string array. Each string may contain the constrained Markdown supported by the instruction renderer: plain paragraphs and `- ` bullet lists.
- Do not create nested keys under `recipe/<hash>` (for example `recipe/<hash>/wine`) because `FileCache` stores `recipe/<hash>` as a file path.

### Ingredient embeddings

The opt-in enriching grader used by the ingredients command resolves description embeddings through OpenAI's
`text-embedding-3-small` model with 256 dimensions. Vectors are independent fields
on `ai.InputIngredient` (JSON `embeddings`), and their authoritative cache is
`ingredient_embeddings/`. Grade records exclude vectors; staple snapshots can
include them. Prices, product IDs, brands, and grades are excluded from embedding
input. Identical trimmed descriptions share an embedding across products/stores.

Responses grade cache versions depend on the grading model and prompt; Decisions
versions also include the rubric and score conversion. Embedding keys
include the embedding model, dimensions, input format version, and SHA-256 of the
trimmed description. Changing the grader reuses embeddings, while changing the
embedding configuration leaves grades intact. Existing grades without vectors
receive embeddings without regrading. The embedding service always resolves the
configured cache rather than trusting unversioned vectors in staple snapshots.
Old combined grade/embedding cache entries remain on disk and are not migrated.
Grading-disabled mode does not request or store embeddings.

The default ingredient grader changed from `gpt-5.6-luna` to `gpt-6-luna` on
2026-09-29. This produces a different model-derived grade cache version in the
existing `ingredient_grades/<cache_version>/` namespace; old grades and reviews
remain under their original versions. `INGREDIENT_GRADING_MODEL` still selects an
explicit model. Decisions grades use a separate cache version derived from the API
version, `gpt-6-luna`, instruction, ten-level rubric, and score conversion. The
review command uses the same version when `INGREDIENT_GRADING_MODEL=decisions`.
Decisions sends independent per-ingredient requests with a shared limit of 64
concurrent requests per grader instance.
Decisions grades also store the API's per-level probabilities, preserving each
zero-based value, label, and probability. The `probabilities-v1` cache version
suffix ensures older grades without distributions are refreshed. The rubric,
score conversion, and Responses grade versions are unchanged.
Wine pairing now uses `gpt-6-luna`, while existing
`wine_recommendations/<recipe_hash>` records from the current version are reused.

The ingredients CLI fetches the selected store's current staple catalog, reuses
cached grades and embeddings, embeds the query description, and ranks that
catalog by cosine similarity. It does not search other stores or filter by grade.

## Ordering handoffs

- `mnfoodclub_order_transfers/<Careme user ID>/<form idempotency key>` stores `orders/types.Transfer` directly. It reserves the attempt as pending before calling the partner and then saves pending, applied, or failed. The Food Club adapter converts the upstream pending_login status to the shared pending status. Each result includes item-level accepted/rejected quantities and rejection reasons. Requests with empty product IDs fail with HTTP 400 before saving a transfer or calling the partner; status refreshes replace the result directly. `transfer_id` contains the partner transfer ID once returned. Pending records are refreshed with a server-side GET when rendering the shopping list. Results remain scoped to the Careme user even though the partner receives a user-scoped hash as its integration-wide idempotency header. No customer-ID mapping or request wrapper is stored. Records have no automatic expiry. A failed final save leaves the reservation pending without a partner ID; reads fail rather than submitting again. TODO: use ETags/IfMatch for result and status updates; concurrent updates currently overwrite on a race.

- In mock mode, `mock_order_transfers/<user ID>/<idempotency key>` stores a shared `orders/types.Transfer` directly. The mock provider handles every location ID, accepts all displayed items, and exposes a local cart-review route. Creation is conditional and repeated posts reuse the saved result. Records have no automatic expiry. Mock mode registers this provider instead of real ordering routes and requires no external credentials.

- Kroger keeps AES-GCM encrypted shopper tokens at `kroger_cart_tokens/<user ID>`.
- `kroger_order_transfers/<user ID>/<transfer ID>` stores the shared `orders/types.Transfer` result directly, with per-item accepted/rejected package quantities and reasons, without a request wrapper or duplicated user ID. It is created only after a valid shopper token is available. The transfer ID is the original idempotency key; ownership is enforced by the authenticated user prefix. Creation is conditional. The finalized list key identifies the items and location; repeated posts reuse the saved result without comparing payloads. Redirects use the current validated request’s return URL or the OAuth continuation’s return URL. Its states are pending, failed, or applied; preparation and cart write errors are saved as failed. Failed transfers show a failure label on the shopping list and cannot be retried. Records have no automatic expiry.
- `kroger_oauth_continuations/<user ID>/<random state>` preserves the posted request through OAuth without creating an order transfer. A secure, HTTP-only, same-site cookie carries the random state. The callback validates the cookie, ownership, and ten-minute age before exchanging the code and saving the per-user token. OAuth errors return HTTP errors and create no transfer. Expired continuation records remain stored but cannot resume.
- The same record is saved as `pending` before a cart write and overwritten with the result afterward. Repeated submissions reuse that result without retrying failed transfers. TODO: implement cache ETag reads and `IfMatch` updates to protect state transitions. Updates are currently unconditional, so racing submissions or OAuth callbacks may overwrite newer results or submit products twice. No separate submission or lifecycle subrecords are written.
- Recipes asks a provider-owned view builder for the authenticated viewer’s saved handoff; it never reads provider cache keys or OAuth records directly. Its shopping-list form uses a native POST to the destination's [cart-transfer route](ordering.md). The provider handler redirects directly into OAuth when needed, redirects completed additions back to the shopping list, and returns HTTP errors when no outcome can be saved. The shopping list renders a cart link for completed or possibly applied writes, shows a failure label for failed transfers, retains its form for missing records, and fails on transfer-read errors. It has no browser transfer-status URL, polling, or connect-account control. The handler reads the single saved transfer. A failed final save leaves it pending; concurrent overwrites are not protected until ETag support is implemented.
- The former generic `ordering_transfers/` prefix is no longer read or written. Kroger uses the provider-specific transfer layout above.

Kroger query changes (#927): the original search terms now accept all brands,
with additional turkey, sausage, and dairy/eggs searches. Targeted turkey and
sausage replace the former meat/seafood search. The existing JSON
staple-definition signature changes automatically, refreshing store catalogs
and dependent recipe hashes with the updated query selection. The
`ingredients/` prefix and `item-upc-v1/` marker stay unchanged, as do finalized
shopping snapshots.

Kroger selected item identity (#1045): store catalog signatures include
`item-upc-v1/` before the staple definitions, refreshing staples and pantry
snapshots. Wine candidate keys use `wines/`; wine recommendations retain
`wine_recommendations/`; ordering VariantIDs come from the existing store/date/style
candidate catalog under `ingredients/wines/`. The former
`wine_selection_ingredients/v1/` recipe snapshots are no longer read or written. Existing `shopping_quantities/v7/` food snapshots
are preserved; Kroger transfers missing any selected item UPC fail before cart
submission and require recreating the list from refreshed catalogs. The former
`kroger_product_upcs/v1/` cache is no longer read or written; cart submission uses
only persisted VariantIDs, without guessing a mapping for old product IDs.

Wine recommendations retain their existing ingredient-shaped JSON and
`wine_recommendations/` keys. The full wine candidate catalog uses the existing
`ingredients/wines/` cache keyed by normalized recipe styles, store, and date.
Shopping finalization reads that catalog using the saved list’s store and date
and each recipe’s styles; no additional per-recipe catalog is stored. Candidate
cache-write failures return errors before generation returns a successful selection. Finalization polls
the shared wine recommendation cache every 500 ms for saved wine picks
(including completed empty results), combines food and wine needs and catalog
snapshots by product ID, and merges quantities once.
Failed wine generation (including response parsing errors) is logged and saved as
a completed empty selection, so finalization on any server proceeds without wine
immediately. Saving the recipe again reuses that completed result. If the empty
selection cannot be cached, the write error is logged and the missing-pick
deadline still applies. Recipes without wine styles also skip waiting when no
selection is cached.
Wine polling has a 30-second deadline; missing picks are logged as errors and
treated as no wine for that recipe without starting generation. Food and completed
wine picks still finalize. Request cancellation and cache errors leave no
finalized shopping snapshot. Rendering reads saved shopping items and never
appends late wine picks. Recipe Ingredient
no longer carries VariantID. Older recommendations remain readable without
catalog snapshots; wine picks without a matching catalog product display but
have no ordering variant ID. Unreadable snapshots fail shopping-list preparation
rather than silently dropping metadata. Food and per-recipe wine preparation
run concurrently. Each wine pick and its catalog are loaded during finalization,
not during page rendering. Existing finalized snapshots remain immutable; latepicks do not change them.


### Instacart transfers

- `instacart_order_transfers/<user ID>/<idempotency key>` stores only the shared
  `Transfer`: finalized-list `transfer_id`, typed status, and generated shopping
  page URL as `cart_url`. Product acceptance is not confirmed by link creation,
  so no per-item acceptance quantities are stored.
- Creation conditionally reserves a `pending` transfer before the API call, then
  saves `applied` or `failed`. Repeated posts reuse the record; they do not compare
  request fingerprints or generate another shopping page. Confirmation-save
  failures leave the reservation intact.
- The view reads the authenticated user's transfer and renders the existing form,
  cart link, or failure state. It never calls Instacart. Records have no automatic
  expiry; generated Instacart links expire after 7 days and are retained as history.
- The earlier `instacart_shopping_links/` payload-hash cache is no longer used.
  Existing entries may remain on disk; there is no migration to fabricate shared
  transfer outcomes from those prototype records.

not during page rendering. Existing finalized snapshots remain immutable; late
picks do not change them.

### Food Club test stub persistence

The standalone Food Club test stub stores its own records in CockroachDB, using
`DATABASE_URL` from `roachkey` in namespace `mnfoodclub-stub`. Its
`mnfoodclub_stub_transfers` table contains the transfer ID, unique idempotency
key, creation time, normalized request JSON, current response JSON, and the
original POST response in `post_response`. Browser login atomically resolves
pending transfers without changing the idempotent POST result. Older applied
rows with no `post_response` use their original `response`. These records
survive restarts independently of Careme's `mnfoodclub_order_transfers/` cache.

- Local Yokels uses the exact store ID `localfoodmarektplace_localyokels` and the daily 9 AM
  store-day boundary. Renaming the location from `localyokels_market` changes
  location, ingredient, and recipe cache identities; previous snapshots are not
  reused for the new ID. Its signature is
  `https://localyokels.localfoodmarketplace.com/all-products/v3`, covering the host,
  full-catalog policy, and parser version. This bypasses earlier category-filtered
  snapshots. The complete available catalog is graded and cached using the
  existing `ingredients/` prefix; no cache container is added. Product IDs retain
  the storefront's `uniqueId` (product ID plus producer GUID), and selected
  variant IDs retain the purchase unit's numeric `puId`.
  Wine lookups select Beer, Wine, and Cider category 1220 from the full catalog and use the existing
  location/date/style wine cache keys under `ingredients/`; staples remain
  unfiltered.

Shopping rows retain ingredient names and selected variant IDs under the existing `shopping_quantities/v7/` prefix. Older snapshots retain their saved names; any former `CatalogName` fields are ignored when decoding. Instacart uses selected Kroger variant IDs as UPCs when creating new links. Existing links remain reusable under `instacart_order_transfers/`; no cache invalidation occurs.
