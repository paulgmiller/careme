# Reusing meal generation across menus

Start from #1173. Keep #1174 and #1175 available for comparison.

1. **Recipe progress.** Give each new planned meal a stable ID before saving the menu. Scope it to the originating list and position so two identical soups can finish independently. Use that ID for pending selections and the recipe's existing plan reference. Keep order, messages and redirects on the list. Store draft, review and failure state separately per ID. Verify that IDs stay out of AI schemas and prompts.
2. **Regeneration.** Snapshot untouched meals when the user submits a note or hides a meal. Include their IDs in the next menu. Start replacements immediately, reuse reviewed recipes and wait for running work by ID. Only an explicit retry can restart a failed meal. Verify repeated regeneration, unrelated failures and completion in plan order without reading previous lists.
3. **Chef form.** Reapply the existing form once a plan exists. Preserve the note during polling and require a note or hidden meal. Verify Hide, Restore, note-only regeneration and finalization.

Cancellation and individual retry controls are separate work.
