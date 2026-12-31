# Healthy dinners · January 1, 2027

Use [the campaign page](https://careme.cooking/c/healthy) after production verification. The page works as soon as it ships. Schedule the ads for January 1 in the ad account’s time zone.

[Mobile preview](screenshots/healthy-dinners-mobile.jpg) · [Desktop preview](screenshots/healthy-dinners-desktop.jpg)

## Google Search

[Final URL](https://careme.cooking/c/healthy?utm_source=google&utm_medium=cpc&utm_campaign=jan_2027_dinners&utm_content=weekly_plan)

Start with searches that ask for a plan or grocery list. Use phrase match for “healthy dinner meal planner”, “weekly dinner plan with grocery list”, “Mediterranean dinner planner” and “low carb dinner meal plan”. Exclude searches for calorie calculators, meal delivery and diet pills. Start in US areas with good Careme store coverage.

Mix these headlines and descriptions.

- Plan Healthier Dinners
- Three Dinners, One List
- Set a Dinner Calorie Target
- Mediterranean Dinner Ideas
- Low Carb Dinner Planner
- Plan With Your Local Store

1. Pick a store and get three dinner ideas with a shopping list for the week.
2. Set a calorie target per serving. Try Mediterranean, low carb or your own eating style.
3. Start the new year with a dinner plan built around vegetables, protein and your local store.

## Other channels

Test one additional channel at a time. Use the [salmon photo](../internal/static/healthy.webp) for visual ads.

| Channel | Suggested copy |
| --- | --- |
| [Reddit](https://careme.cooking/c/healthy?utm_source=reddit&utm_medium=paid_social&utm_campaign=jan_2027_dinners&utm_content=three_dinners) | What’s for dinner after the holiday leftovers run out? Pick your grocery store and let Careme plan three dinners and a shopping list. |
| [Facebook](https://careme.cooking/c/healthy?utm_source=facebook&utm_medium=paid_social&utm_campaign=jan_2027_dinners&utm_content=salmon) | Lemon and dill salmon tonight. What’s cooking tomorrow? Plan three dinners with ingredients from your local store. |
| [ChatGPT](https://careme.cooking/c/healthy?utm_source=chatgpt&utm_medium=cpc&utm_campaign=jan_2027_dinners&utm_content=local_plan) | Turn a dinner idea into a grocery list. Choose an eating style, set an optional calorie target and pick a nearby store. |

## Before turning on spend

1. Open a tagged link as a guest on a phone. Check the image, enter a supported ZIP, select a store, generate recipes and check the per-serving estimates. Try the current-location button as well.
2. Use [GTM preview](gtm-ads.md) to confirm attribution and one `recipe_generation` event per new completed list. Check that refreshing the result does not repeat the event. Treat `signup_completed` and `recipe_save` as secondary outcomes.
3. Store search currently includes diet, calorie, free-text and location inputs in the URL. Check that ad tags exclude the search query string. Keep targeting contextual and compare spend per completed new list across channels.
4. Confirm the destination is live, the daily spend cap is approved and the ads are cleared to run before enabling them.

## What carries over

The calorie target applies to one serving of each dinner. Estimates can vary. Campaign instructions stay with the menu and its replacements, separate from notes to the chef and the cook’s saved preferences.

Healthy, Mediterranean, low-carb, vegetarian and budget menus offer to remember preferences after generation. Dinner parties, Thanksgiving and Christmas apply only to that menu.

Check the [guest prompt](screenshots/dinner-preferences-guest.jpg) and [editable preview](screenshots/dinner-preferences-review.jpg) before launch. The browser can review the latest eligible suggestion for one hour. Guests can sign up or sign in to return to the preview. Confirm that the preview preserves existing preferences, leaves out chef notes and changes the profile only after **Save preferences**. **Just this week** dismisses the suggestion.

## Photo production

The built-in image generator created `internal/static/healthy.webp` with this prompt. The generated PNG was converted to WebP for the site.

> Editorial food photograph for a healthy dinner campaign. Square crop, a generous roasted salmon fillet with crisp golden edges, fresh dill and lemon on a bed of herby white beans, blistered cherry tomatoes and charred green beans. One ivory ceramic plate fills the frame on a light oak kitchen table, soft blue linen at the edge. Overhead, natural side light, inviting, vivid, realistic home cooking. Center the salmon for mobile crops. No text or people.
