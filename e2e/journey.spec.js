const { test, expect } = require('./fixtures');

async function submitListAction(page, button, postPath, redirectHeader) {
  const [post, document] = await Promise.all([
    page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname === postPath),
    page.waitForResponse(r => r.request().isNavigationRequest() && r.request().method() === 'GET' &&
      new URL(r.url()).pathname === '/recipes'),
    button.click(),
  ]);
  expect(post.status()).toBe(redirectHeader === 'location' ? 303 : 200);
  const redirect = await post.headerValue(redirectHeader);
  expect(redirect).toMatch(/^\/recipes\?/);
  expect(document.url()).toBe(new URL(redirect, post.url()).href);
  expect(document.status()).toBe(200);
  expect(new URL(document.url()).searchParams.get('h')).toBeTruthy();
  return document;
}

async function startMenu(page, startURL) {
  await page.goto(startURL);
  await page.getByLabel('ZIP code').fill('90005');
  await page.getByRole('button', { name: 'Find stores' }).click();
  return submitListAction(page, page.getByRole('button', { name: 'Recipes!', exact: true }).first(),
    '/recipes', 'location');
}

test.use({ pauseReviews: true });

test('plan meals, shop for one recipe, and cook it', async ({ page, context, startURL, releaseReviews }) => {
  const cards = page.getByRole('article');
  const saved = await test.step('Find a store and choose recipes for the list', async () => {
    const initial = await startMenu(page, startURL);
    const progressSpinner = 'id="shopping-progress-spinner"';
    expect(await initial.text()).toContain(progressSpinner);
    releaseReviews();

    // The same cards appear during generation. The list actions appear when it finishes.
    await expect(page.getByRole('button', { name: 'Build Shopping List' })).toBeVisible();
    await expect(cards).toHaveCount(3);
    const chosen = cards.first();
    const recipeLink = chosen.getByRole('link').first();
    const title = (await recipeLink.innerText()).trim();
    const href = await recipeLink.getAttribute('href');
    const sharedRecipe = await context.request.get(new URL(href, startURL).href);
    expect(sharedRecipe.status()).toBe(200);

    for (let hidden = 1; hidden <= 2; hidden++) {
      await cards.getByRole('button', { name: 'Hide' }).last().click();
      await expect(page.getByRole('button', { name: 'Restore' })).toHaveCount(hidden);
    }
    const hash = new URL(initial.url()).searchParams.get('h');
    const finalized = await submitListAction(page, page.getByRole('button', { name: 'Build Shopping List' }),
      '/recipes/' + hash + '/finalize', 'hx-redirect');
    expect(await finalized.text()).not.toContain(progressSpinner);
    await expect(page.getByRole('button', { name: 'Add to mock cart' })).toBeVisible();
    await expect(cards).toHaveCount(1);
    await expect(cards.getByRole('link', { name: title, exact: true })).toHaveAttribute('href', href);
    return { title, href };
  });

  const listURL = page.url();
  await test.step('Send the list to the store and review the saved cart', async () => {
    const [cart, submission] = await Promise.all([
      context.waitForEvent('page'),
      context.waitForEvent('request', r => r.method() === 'POST' && new URL(r.url()).pathname === '/mock/order-transfers'),
      page.getByRole('button', { name: 'Add to mock cart' }).click(),
    ]);
    const form = Object.fromEntries(new URLSearchParams(submission.postData()));
    expect(form.idempotency_key).toBeTruthy();
    const { items } = JSON.parse(form.transfer_request);
    await expect(cart).toHaveURL(/\/mock\/order-transfers\/.+/);
    expect(items.length).toBeGreaterThan(0);
    for (const item of items) {
      expect(item.id).toBeTruthy();
      await expect(cards.getByText(item.name, { exact: true })).toHaveCount(1);
    }
    const receipt = JSON.parse(await cart.locator('pre').innerText());
    expect(receipt.status).toBe('applied');
    expect(receipt.transfer_id).toBe(form.idempotency_key);
    expect(receipt.items).toEqual(items.map(item => expect.objectContaining({
      product_id: item.id, name: item.name, accepted_quantity: 1, rejected_quantity: 0,
    })));
    const replay = await context.request.post(submission.url(), { form });
    expect(replay.status()).toBe(200);
    expect(replay.url()).toBe(cart.url());
    expect(await replay.json()).toEqual(receipt);
    await cart.close();

    await page.reload();
    await expect(page.getByRole('link', { name: 'Review cart' })).toHaveAttribute('href', receipt.cart_url);
    await expect(page.getByRole('button', { name: 'Add to mock cart' })).toHaveCount(0);
  });

  await test.step('Ask about the recipe and save a rating and cooking note', async () => {
    await cards.getByRole('link', { name: saved.title, exact: true }).click();
    await expect(page.getByRole('button', { name: 'Dismiss', exact: true })).toBeVisible();
    const question = 'Can I use skirt steak instead?';
    await page.getByLabel('Ask Careme').fill(question);
    await page.getByRole('button', { name: 'Ask', exact: true }).click();
    await expect(page.getByText(question, { exact: true })).toBeVisible();
    await expect(page.getByText('Mock answer: Regarding ' + saved.title + ': ' + question, { exact: true })).toBeVisible();

    await page.getByRole('button', { name: 'I cooked it!' }).click();
    await page.getByRole('button', { name: '4 stars' }).click();
    const note = 'Turned out great. Next time add more lime.';
    // The rating also autosaves. Wait for the response carrying this note before reloading.
    const noteSaved = page.waitForResponse(response =>
      new URL(response.url()).pathname.endsWith('/feedback') &&
      new URLSearchParams(response.request().postData()).get('feedback') === note);
    await page.getByLabel('Notes', { exact: true }).fill(note);
    expect((await noteSaved).ok()).toBe(true);
    await expect(page.getByText('Saved', { exact: true })).toBeVisible();
    await page.reload();
    await expect(page.getByLabel('Notes', { exact: true })).toHaveValue(note);
    await expect(page.getByRole('button', { name: '4 stars' })).toHaveText('★');
    await expect(page.getByRole('button', { name: '5 stars' })).toHaveText('☆');
  });

  await test.step('Replan with new preferences and keep the selected recipe', async () => {
    await page.getByLabel('Account menu').click();
    await page.getByRole('link', { name: 'Customize' }).click();
    await page.getByLabel('Cooking preferences').fill('No shellfish');
    await page.getByRole('button', { name: 'Save Preferences' }).click();
    await expect(page.getByText('Settings saved successfully!')).toBeVisible();

    await page.goto(listURL);
    await page.getByLabel('Note to chef').fill('make it vegetarian');
    const originalHash = new URL(listURL).searchParams.get('h');
    const regenerated = await submitListAction(page, page.getByRole('button', { name: 'Try again, chef' }),
      '/recipes/' + originalHash + '/regenerate', 'hx-redirect');
    const newHash = new URL(regenerated.url()).searchParams.get('h');
    expect(newHash).not.toBe(originalHash);
    await expect(page.getByRole('button', { name: 'Try again, chef' })).toBeVisible();
    await expect(page.locator('#shopping-content[hx-trigger]')).toHaveCount(0);
    await expect(cards).toHaveCount(2);
    await expect(page.locator('form').filter({ has: page.getByRole('button', { name: 'Try again, chef' }) })).toHaveAttribute('action', '/recipes/' + newHash + '/regenerate');
    await expect(cards.getByRole('link', { name: saved.title, exact: true })).toHaveAttribute('href', saved.href);
  });
});

test.describe('while recipes are being generated', () => {
  test('hide a meal and replace it before review finishes', async ({ page, startURL, releaseReviews }) => {
    const hide = page.getByRole('button', { name: 'Hide', exact: true });
    const mealIDs = async hash => {
      await expect(hide).toHaveCount(3);
      const actions = await hide.evaluateAll(buttons => buttons.map(button => button.getAttribute('hx-post')));
      return actions.map(action => {
        const url = new URL(action, startURL);
        expect(url.searchParams.get('h')).toBe(hash);
        return url.pathname.match(/^\/recipes\/([^/]+)\/hide$/)[1];
      });
    };

    const initial = await startMenu(page, startURL);
    const hash = new URL(initial.url()).searchParams.get('h');
    const [hidden, ...kept] = await mealIDs(hash);
    await hide.first().click();
    await expect(page.getByRole('button', { name: 'Restore' })).toHaveAttribute('hx-post',
      `/recipes/${hidden}/restore?h=${hash}`);
    await expect(page.locator('#shopping-progress-spinner')).toBeVisible();

    await page.getByLabel('Note to chef').fill('make it vegetarian');
    const next = await submitListAction(page, page.getByRole('button', { name: 'Try again, chef' }),
      `/recipes/${hash}/regenerate`, 'hx-redirect');
    const nextHash = new URL(next.url()).searchParams.get('h');
    expect(nextHash).not.toBe(hash);
    const pending = await mealIDs(nextHash);
    await expect(page.locator('#shopping-progress-spinner')).toBeVisible();
    expect(pending).not.toContain(hidden);
    expect(pending).toEqual(expect.arrayContaining(kept));
    expect(new Set(pending).size).toBe(3);

    releaseReviews();
    await expect(page.getByRole('button', { name: 'Build Shopping List' })).toBeVisible();
    expect((await mealIDs(nextHash)).sort()).toEqual(pending.sort());
    await expect(page.locator('article a[href^="/recipe/"]').filter({ hasText: /\S/ })).toHaveCount(3);
  });
});
