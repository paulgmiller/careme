# Hide and Restore — handoff for a fresh implementation

Start a fresh branch from updated origin/master (#1178 is merged). Leave #1179, #1180 and #1182 untouched. This plan supersedes the earlier meal-generation plan for this work. Implement one PR at a time. Give review steps and stop for review after each PR.

## User decisions

- Every meal is included by default. The only selection actions on menu cards are Hide and Restore, available once the menu plan exists. A hidden card stays collapsed through polling and completion. Restore makes it visible. Neither action writes profile history. Remove Add and Added from the shopping list. Standalone recipe Save stays independent.
- Build shopping list includes every visible recipe and saves each to the user's profile. Record hidden meals in dismissal history at build and regeneration. Use the planned title for unfinished meals. Preserve the existing cooldown and never remove a previously saved recipe just because it was hidden. Do not call SetRecipeSaved(false) for that purpose, since it removes the saved entry. Avoid duplicate history on repeated submissions.
- Try again, chef replaces each hidden meal, retaining all visible meals. With no hidden meals, add one meal, even with no note. Use one optional chef note. Regeneration alone never saves recipes to the profile.
- With all meals hidden, disable Build and allow Try again, chef. Enable Build when all visible meals are reviewed. Waiting for the whole list initially is acceptable if early build needs separate work.
- A newly built or regenerated list omits the old hidden cards. A built list still allows Hide, Restore and Try again, chef. Editing hides shopping and ordering controls until the user restores the original selection or rebuilds. Preserve the original snapshot. Never reintroduce omitted meals from its original plan.

## Implementation boundaries

Persist only dismissals per user and list. Prefer the same generation ID for Hide and Restore before and after review. Master stores RecipePlan.GenerationID on Recipe.PlanHash. Keep content hashes for profile saves and recipe lookups. Resolve finished recipes before planned previews. Return a contextual error for unresolved dismissals. Never infer that an unresolved selection means replace everything.

Target generator params, once PR 3 lands:

```go
// Saved recipes stay on the shopping list. They may not be saved to the user's profile.
Saved     []ai.Recipe
Dismissed []ai.Recipe
Pending   []ai.RecipePlan
```

Pending means unfinished generation, independent of the user's decision. Only visible unfinished meals go in Pending. A draft awaiting review is unfinished. Carry finished recipes directly through Saved, including while rendering another generation. Wait only for pending IDs. Preserve work through repeated regeneration. Keep plans and params immutable after publication. No parent traversal, synthetic progress for finished meals, separate Kept collection, or changes to mail and campaigns. Leave cancellation and retry redesign separate.

## Review sequence

1. **Selection and build.** Remove Add, decouple standalone Save, persist only hidden selections, and write profile history at build and regeneration. Check Hide → Restore leaves history unchanged, Build saves visible meals and records hidden ones, and hiding a previously saved recipe leaves it saved. Check editing and rebuilding a built list. Keep generation changes for later PRs.
2. **Finished reuse.** Carry visible completed recipes through Saved. Verify one hidden meal gives one replacement, none gives one extra, all hidden replaces all, and regeneration never saves to the profile. Check a completed campaign menu without progress records.
3. **Pending reuse.** Introduce Pending and follow original generation IDs. Regenerate twice while soup is cooking. Verify soup runs once, hidden work is ignored, and a kept failure is reported.
4. **Chef form during generation.** Show it once a plan exists. Verify polling preserves the single note, Hide and Restore work across review, and all-hidden regeneration works.
5. **Early build if necessary.** Verify a hidden unfinished meal cannot delay Build or appear in the new list, and a visible unfinished meal blocks Build.

Follow AGENTS.md for each diff. Include focused regression tests, Go verification with coverage for core changes, and UI verification with screenshots for interface changes.

## Optional experiment after PR 1 — browser-only Hide and Restore

Try this in a separate review before PR 2. Keep PR 1 independently usable. If the browser version simplifies the full flow, remove the menu selection cache and per-click requests. Keep standalone recipe Save.

- Use one checkbox per meal with its generation ID as the value. Hide checks it and Restore unchecks it. A small external script stores checked IDs in sessionStorage scoped to the list and viewer. Reapply on load and after HTMX replaces shopping-content. Uncommitted edits stay in that tab and do not sync across devices.
- Include the checked IDs in both Build and Try again, chef using hx-include. Keep the chef note intact. Validate submitted IDs against the current menu on the server and enforce build eligibility there. A failed action must preserve the selection.
- Check the real UI for pending-to-reviewed swaps, all hidden, restoring the original built list, account changes, and a failed submission. Verify no requests on Hide or Restore beyond normal polling. Check that a new menu starts clean.

A standalone Chrome test using the repository's HTMX 2.0.10 passed reload, a simulated pending-to-ready swap, both submissions, and a second Build with no hidden IDs after Restore. Integration with the application remains untested.
