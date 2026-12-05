const { test, expect } = require('./fixtures');

test('plan meals, shop for a saved recipe, and cook it', async ({ page, context, startURL }) => {
  const cards = page.getByRole('article');
  const savedTitle = await test.step('Find a store and choose recipes for the list', async () => {
    await page.goto(startURL);
    await page.getByLabel('ZIP code').fill('90005');
    await page.getByRole('button', { name: 'Find stores' }).click();
    await page.getByRole('button', { name: 'Recipes!', exact: true }).first().click();

    // The same cards appear during generation. The list actions appear when it finishes.
    await expect(page.getByRole('button', { name: 'Build Shopping List' })).toBeVisible();
    await expect(cards).toHaveCount(3);
    const chosen = cards.first();
    const title = (await chosen.getByRole('link').first().innerText()).trim();
    await chosen.getByRole('button', { name: 'Add', exact: true }).click();
    await expect(page.getByLabel('Recipe added')).toBeVisible();

    const unselected = cards.filter({ has: page.getByRole('button', { name: 'Add', exact: true }) });
    for (let hidden = 1; hidden <= 2; hidden++) {
      await unselected.first().getByRole('button', { name: 'Hide' }).click();
      await expect(page.getByRole('button', { name: 'Restore' })).toHaveCount(hidden);
    }
    await page.getByRole('button', { name: 'Build Shopping List' }).click();
    await expect(page.getByRole('button', { name: 'Add to mock cart' })).toBeVisible();
    await expect(cards).toHaveCount(1);
    await expect(cards.getByRole('link', { name: title, exact: true })).toBeVisible();
    return title;
  });

  const listURL = page.url();
  await test.step('Send the list to the store and review the saved cart', async () => {
    const opened = context.waitForEvent('page');
    await page.getByRole('button', { name: 'Add to mock cart' }).click();
    const cart = await opened;
    await expect(cart).toHaveURL(/\/mock\/order-transfers\/.+/);
    await expect(cart.locator('pre')).toContainText('test-groceries');
    const receipt = JSON.parse(await cart.locator('pre').innerText());
    expect(receipt.status).toBe('applied');
    expect(receipt.items).toContainEqual(expect.objectContaining({
      product_id: 'test-groceries', accepted_quantity: 1, rejected_quantity: 0,
    }));
    await cart.close();

    await page.reload();
    await expect(page.getByRole('link', { name: 'Review cart' })).toHaveAttribute('href', receipt.cart_url);
    await expect(page.getByRole('button', { name: 'Add to mock cart' })).toHaveCount(0);
  });

  await test.step('Ask about the recipe and save a rating and cooking note', async () => {
    await cards.getByRole('link', { name: savedTitle, exact: true }).click();
    const question = 'Can I use skirt steak instead?';
    await page.getByLabel('Ask Careme').fill(question);
    await page.getByRole('button', { name: 'Ask', exact: true }).click();
    await expect(page.getByText('Mock answer: Regarding ' + savedTitle + ': ' + question, { exact: true })).toBeVisible();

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

  await test.step('Replan with new preferences and keep the saved recipe', async () => {
    await page.getByLabel('Account menu').click();
    await page.getByRole('link', { name: 'View profile' }).click();
    await page.getByRole('link', { name: 'Customize' }).click();
    await page.getByLabel('Cooking preferences').fill('No shellfish');
    await page.getByRole('button', { name: 'Save Preferences' }).click();
    await expect(page.getByText('Settings saved successfully!')).toBeVisible();

    await page.goto(listURL);
    await page.getByLabel('Note to chef').fill('make it vegetarian');
    await page.getByRole('button', { name: 'Try again, chef' }).click();
    await expect(page).toHaveURL(url => url.pathname === '/recipes' &&
      Boolean(url.searchParams.get('h')) && url.searchParams.get('h') !== new URL(listURL).searchParams.get('h'));
    await expect(page.getByRole('button', { name: 'Try again, chef' })).toBeVisible();
    await expect(cards).toHaveCount(3);
    await expect(cards.getByRole('link', { name: savedTitle, exact: true })).toBeVisible();
  });
});
