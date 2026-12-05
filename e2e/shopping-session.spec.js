const { test, expect } = require('./fixtures');

const scenarios = [
  { scenario: 'session-valid', title: 'session is valid on the final poll', polls: 1, canHide: true },
  { scenario: 'session-after-final', title: 'session recovers on the retry', polls: 2, canHide: true },
  { scenario: 'session-during-progress', title: 'session recovers while recipes are being prepared', polls: 2, canHide: true },
  { scenario: 'guest', title: 'guest completes the list without a session retry', polls: 1, canHide: false },
  { scenario: 'session-after-retry', title: 'session is still stale on the last retry', polls: 3, canHide: false },
];

for (const { scenario, title, polls, canHide } of scenarios) {
  test.describe('shopping session – ' + title, () => {
    test.use({ scenario });

    test('finishes polling in the open document with the expected recipe actions', async ({ context, page, startURL }) => {
      await context.route('https://cdn.jsdelivr.net/npm/@clerk/**', route => route.fulfill({
        contentType: 'application/javascript',
        headers: { 'access-control-allow-origin': '*' },
        body: `window.Clerk = { isSignedIn: ${scenario !== 'guest'}, load: async () => {} };`,
      }));

      const documents = [];
      let pollCount = 0;
      page.on('request', request => {
        if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
          documents.push(request.url());
        }
        if (new URL(request.url()).pathname === '/recipes' && request.headers()['hx-request'] === 'true') {
          pollCount++;
        }
      });
      await page.goto(startURL);

      // Both the progress fragment and the one-time session retry have an hx-trigger.
      const finished = page.locator('#shopping-content:not([hx-trigger]):not(.htmx-settling)');
      const card = finished.getByRole('article').filter({ hasText: 'Braised beans' });
      await expect(card).toBeVisible();
      expect(documents).toEqual([startURL]);
      expect(pollCount).toBe(polls);

      const recipeLink = card.getByRole('link', { name: 'Braised beans', exact: true });
      await expect(recipeLink).toHaveAttribute('href', /^\/recipe\/[^/]+$/);
      const recipePath = await recipeLink.getAttribute('href');
      const add = card.getByRole('button', { name: 'Add', exact: true });
      await expect(add).toBeVisible();
      await expect(add).toHaveAttribute('hx-post', recipePath + '/save');
      await expect(card.getByRole('button', { name: 'Details', exact: true })).toBeVisible();

      const hide = card.getByRole('button', { name: 'Hide', exact: true, includeHidden: true });
      if (canHide) {
        await expect(hide).toBeVisible();
        await expect(hide).toHaveAttribute('hx-post', recipePath + '/dismiss');
      } else {
        await expect(hide).toHaveCount(0);
        await expect(card.locator('[hx-post$="/dismiss"]')).toHaveCount(0);
      }
    });
  });
}
