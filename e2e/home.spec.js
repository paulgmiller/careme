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
