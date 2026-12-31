const { test, expect } = require('./fixtures');

test('readiness probe and home routes', async ({ page, request, startURL }) => {
  expect((await request.get(new URL('/ready', startURL).href)).status()).toBe(200);

  for (const path of ['/', '/index.html', '/index.htm']) {
    const response = await page.goto(new URL(path, startURL).href);
    expect(response.status()).toBe(200);
    expect(response.headers()['content-type']).toContain('text/html');
    await expect(page.getByRole('heading', { level: 1, name: 'Careme' })).toBeVisible();
  }

  expect((await request.get(new URL('/foobar', startURL).href)).status()).toBe(404);
});

test('favorite store keeps its recipe actions when the store name is unavailable', async ({ page, startURL }) => {
  const storeID = '70500874'; // Outside the mock store catalog.
  const saved = await page.request.post(new URL('/user', startURL).href, { form: { favorite_store: storeID } });
  await expect(saved).toBeOK();

  await page.goto(startURL);
  await expect(page.getByRole('heading', { name: 'Favorite store' })).toBeVisible();
  await expect(page.getByText(storeID, { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Recipes!', exact: true })).toBeVisible();
  await page.getByText('Chef notes', { exact: true }).click();
  const instructions = page.getByRole('textbox', { name: 'Recipe instructions' });
  await expect(instructions).toBeEditable();
  await expect(instructions).toHaveAttribute('name', 'instructions');

  for (const name of ['Recipes!', 'Build Recipes']) {
    const form = page.locator('form').filter({ has: page.getByRole('button', { name, exact: true }) });
    await expect(form).toHaveAttribute('method', /post/i);
    await expect(form).toHaveAttribute('action', '/recipes');
    await expect(form.locator('input[name="location"]')).toHaveValue(storeID);
  }
});

test('returning to a store restores the chef notes draft', async ({ page, startURL }) => {
  const store = '70505000'; // Piggly Wiggly in the mock catalog.
  const draft = 'Use beans & rice.';
  const instructions = 'Cook for two.';
  const query = new URLSearchParams({ location: store, zip: '90005', chef_notes: draft, instructions });
  const userURL = new URL('/user', startURL).href;
  await expect(await page.request.post(userURL, { form: { favorite_store: store } })).toBeOK();

  for (const path of ['/', '/locations']) {
    await page.goto(new URL(path + '?' + query, startURL).href);
    const editor = page.locator('#chef-notes-' + store);
    await expect(editor).toBeVisible();
    await expect(editor).toHaveValue(draft);
    await expect(page.locator('form[method="POST"][action="/recipes"]').filter({ has: editor })).toHaveCount(1);
  }

  // Both quick-build forms must use their own store's instructions, too.
  const stores = page.getByRole('listitem').filter({ has: page.locator('textarea[name="instructions"]') });
  await expect(stores).toHaveCount(2);
  for (const card of await stores.all()) {
    const editor = card.locator('textarea[name="instructions"]');
    const selected = (await editor.getAttribute('id')) === 'chef-notes-' + store;
    const expected = selected ? draft : instructions;
    await expect(editor).toHaveValue(expected);
    await expect(card.locator('input[type="checkbox"]')).toBeChecked({ checked: selected });
    const quickBuild = card.locator('form[action="/recipes"] input[type="hidden"][name="instructions"]');
    await expect(quickBuild).toHaveCount(2);
    for (const field of await quickBuild.all()) await expect(field).toHaveValue(expected);
  }

  const missingStore = '70500874';
  await expect(await page.request.post(userURL, { form: { favorite_store: missingStore } })).toBeOK();
  await page.goto(new URL('/?' + query, startURL).href);
  await expect(page).toHaveURL(url => url.pathname === '/');
  const editor = page.locator('#chef-notes-' + missingStore);
  await expect(editor).toBeVisible();
  await expect(editor).toHaveValue(draft);
});
