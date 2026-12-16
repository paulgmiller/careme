# Reusing meal generation across menus

Start from #1173. Keep #1174 and #1175 available for comparison.

1. **Recipe progress.** Give each new planned meal a UUID before saving the menu so two identical soups can finish independently. Use that ID for pending selections and the recipe's existing plan reference. Keep meal order in the saved menu and messages and redirects on the list. Store draft, review and failure state separately per ID. Verify that IDs stay out of AI schemas and prompts.
2. **Regeneration.** Keep untouched meals when the user tries again. With no hidden meals, request one more meal even if the note is blank. Include their IDs in the next menu. Start replacements immediately, reuse reviewed recipes and wait for running work by ID. Surface a failed meal without restarting it. Verify repeated regeneration, unrelated failures and completion in plan order without reading previous lists.
3. **Chef form.** Reapply the existing form once a plan exists. Preserve the optional note during polling. Verify Hide, Restore, note-only regeneration and finalization.
4. **Retry a failed menu.** Load the published plan by shopping list hash. Keep its meal IDs and reuse reviewed recipes. Only an explicit retry can restart failed or timed-out meals.

Cancellation and individual retry controls are separate work.
