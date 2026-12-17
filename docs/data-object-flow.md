# Data Object Flow

This document describes the lifecycle of generation data in `internal/recipes`, from the generation form to regeneration.

## 1) `params` is created from a POST form (generation starts here)

Entry point:
- `POST /recipes`
- Handler: `internal/recipes/server.go` `handleGenerate`

Flow:
1. `handleGenerate` calls `ParseGenerationForm(...)`.
2. `ParseGenerationForm` (`internal/recipes/params.go`) builds `generatorParams` from form fields:
   - `location` (required)
   - `date` (optional, defaulted by store timezone/day boundary)
   - `instructions` (optional)
   - `response_id` (optional)
3. `handleGenerate` persists that object with `SaveParams(...)` under `params/<params_hash>`.
4. This saved `params` object is the start signal for generation. `kickgeneration(...)` is launched immediately after.

## 2) `shoppingList` + `recipes` are generated from `params`

Async generation path:
1. `kickgeneration(...)` calls `generator.GenerateRecipes(ctx, params)`.
2. The generator returns an `ai.ShoppingList` containing `Recipes` (and `ResponseID`).
3. `SaveShoppingList(...)` persists:
   - `shoppinglist/<params_hash>` -> full `ai.ShoppingList`
   - `recipe/<recipe_hash>` -> each recipe object (with `OriginHash = params_hash`)

At this point, `/recipes?h=<params_hash>` can render the generated list.

## 3) Hidden meals stay in the browser tab

Once the plan exists, signed-in users can hide and restore meals. The menu defaults to all meals visible.
The browser stores hidden generation IDs in sessionStorage per viewer and list. Build and Try again, chef submit the checked IDs as repeated `hiddenMeal` fields.

- Build saves visible recipes to the profile and creates a finalized snapshot containing only those recipes.
- Build and Try again, chef save visible finished recipes to favorites and move hidden recipes into dismissal history.
- Save and Dismiss on an individual recipe update only the profile.

## 4) Regeneration creates a new `params` from the previous params and hidden meals

Regeneration entry:
- `POST /recipes/{hash}/regenerate`
- Handler: `handleRegenerate`

The handler loads the completed shopping list when available. During generation it combines the published menu with the original generation IDs in `params.Pending` and the finished recipes in `params.Saved`.

- Validate each submitted ID against this menu. Hidden meals go into `Dismissed` using the reviewed recipe or its planned preview.
- Carry visible reviewed recipes in `Saved` and visible unfinished plans in `Pending`. Drafts still awaiting review count as unfinished.
- Save the new parameters and generate one replacement per hidden meal, or one extra meal when none are hidden.
- Wait for the original workers to publish reviewed recipes for the pending IDs before saving the completed list. A failed pending meal fails the list. Hidden meals never block the new list.
- Recipe follow-up questions are chained by the latest `response_id` stored on the recipe thread; each answer updates that thread-level response id for the next turn.
