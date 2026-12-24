const { test, expect } = require('./fixtures');

test.use({ pauseReviews: true, mockClerk: true, serviceWorkers: 'block' });

const scenarios = [
  { title: 'session is valid on the final poll', polls: 1, freshOn: 1 },
  { title: 'list is ready before the session recovers', polls: 1, freshOn: 2 },
  { title: 'session recovers while recipes are being prepared', polls: 2, freshOn: 2 },
  { title: 'guest completes the list without a session retry', polls: 1, guest: true },
  { title: 'session stays stale through the final progress poll', polls: 2, freshOn: 3 },
];

for (const { title, polls, freshOn, guest = false } of scenarios) {
  test(title, async ({ context, page, startURL, releaseReviews }) => {
    await context.route('https://cdn.jsdelivr.net/npm/@clerk/**', route => route.fulfill({
      contentType: 'application/javascript',
      headers: { 'access-control-allow-origin': '*' },
      body: `window.Clerk = { isSignedIn: ${!guest}, load: async () => {} };`,
    }));

    const guestHeaders = { 'X-Mock-Guest': '1' };
    const start = await page.request.post(new URL('/recipes', startURL).href, {
      form: { location: '70505000' }, maxRedirects: 0, headers: guest ? guestHeaders : {},
    });
    expect(start.status()).toBe(303);
    const menu = new URL(start.headers().location, startURL).href;
    const documents = [];
    let pollCount = 0;
    page.on('request', request => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) documents.push(request.url());
    });
    // The page drops the conversion query parameter before HTMX polls.
    await page.route(url => url.pathname === '/recipes', async route => {
      const headers = route.request().headers();
      if (headers['hx-request'] === 'true') {
        pollCount++;
        if (pollCount === polls) {
          // Hold this browser poll until the real generator has published its list.
          releaseReviews();
          await expect.poll(async () => (await page.request.get(menu)).text()).toContain('Build Shopping List');
        }
      }
      const stale = pollCount > 0 && pollCount < freshOn;
      await route.continue({ headers: guest || stale ? { ...headers, ...guestHeaders } : headers });
    });
    await page.goto(menu);

    const finished = page.locator('#shopping-content:not([hx-trigger]):not(.htmx-settling)');
    const cards = finished.getByRole('article');
    await expect(cards).toHaveCount(3, { timeout: 10000 });
    expect(documents).toEqual([menu]);
    expect(pollCount).toBe(polls);
    for (const card of await cards.all()) {
      await expect(card.getByRole('link').first()).toHaveAttribute('href', /^\/recipe\/[^/]+$/);
      await expect(card.getByRole('button', { name: 'Details', exact: true })).toBeVisible();
      const hide = card.getByRole('button', { name: 'Hide', exact: true, includeHidden: true });
      if (!guest && polls >= freshOn) {
        await expect(hide).toBeVisible();
        await expect(hide).toHaveAttribute('hx-post', /^\/recipes\/[^/]+\/hide\?h=.+$/);
      } else {
        await expect(hide).toHaveCount(0);
        await expect(card.locator('[hx-post*="/hide?"]')).toHaveCount(0);
      }
    }
  });
}
