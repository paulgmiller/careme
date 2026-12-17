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

`handleRegenerate` calls `paramsForAction(...)`, which:
1. Loads old `params` from `params/<hash>`.
2. Loads current `shoppingList` from `shoppinglist/<hash>`.
3. Validates the submitted generation IDs against the current menu.
4. Partitions the current recipes into visible and hidden meals, applies new instructions, and carries the latest response id when needed.
5. Computes a new hash from the updated params.

Then:
1. New params is saved at `params/<new_hash>`.
2. `kickgeneration(...)` runs again with that new params.

Result:
- `hiddenMeals` holds the hidden meal IDs for that user and list.
- A new generation cycle begins when a new `params` object is created and saved.
- Recipe follow-up questions are chained by the latest `response_id` stored on the recipe thread; each answer updates that thread-level response id for the next turn.
