const { test, expect } = require('./fixtures');

const campaigns = [
  ['fancy', 'Make dinner an occasion.'],
  ['thanksgiving', 'Bring everyone to the Thanksgiving table.'],
  ['christmas', 'Gather around the Christmas table.'],
  ['budget', 'Good dinners. Smaller grocery bills.'],
  ['vegetarian', 'Vegetarian dinners worth gathering for.'],
  ['mediterranean', 'Bring Mediterranean flavor to your weeknight.'],
  ['low-carb', 'Less starch. Plenty to love at dinner.'],
];

test.use({ geolocation: { latitude: 34.05, longitude: -118.3 }, permissions: ['geolocation'] });

for (const [slug, title] of campaigns) {
  test(`${slug} passes its dinner plan to every store form`, async ({ page, startURL }) => {
    // Campaign photos live on a remote site. All requests under test use the local server.
    await page.route('https://test.careme.cooking/recipe/**/image', route => route.abort());
    for (const search of ['ZIP code', 'current location']) {
      await test.step(`Find nearby stores by ${search}`, async () => {
        const campaignPath = '/c/' + slug;
        await page.goto(new URL(campaignPath, startURL).href);
        await expect(page.getByRole('heading', { level: 1 })).toHaveText(title);
        await expect(page.locator('main')).not.toContainText('Your kitchen');
        await expect(page.locator('main')).not.toContainText('Careme will:');
        const searchForm = page.locator('form').filter({ has: page.getByLabel('ZIP code') });
        await expect(searchForm).toHaveAttribute('action', campaignPath + '/plan');

        const holiday = { thanksgiving: 'Thanksgiving', christmas: 'Christmas' }[slug];
        const takesGuests = slug === 'fancy' || holiday;
        if (slug === 'christmas') {
          const image = page.locator('img[src$="/christmas.webp"]');
          await expect(image).toHaveAttribute('src', /^\/static\/[^/]+\/christmas\.webp$/);
          const response = await page.request.get(new URL(await image.getAttribute('src'), startURL).href);
          expect(response.status()).toBe(200);
          expect(response.headers()['content-type']).toBe('image/webp');
        }
        if (takesGuests) await page.getByLabel('How many people are coming?').fill('12');
        if (search === 'ZIP code') {
          await page.getByLabel('ZIP code').fill('90005');
          await page.getByRole('button', { name: 'Find nearby stores' }).click();
        } else {
          await page.getByRole('button', { name: 'Use my location' }).click();
        }

        await expect(page.getByRole('heading', { name: 'Nearby Stores' })).toBeVisible();
        const url = new URL(page.url());
        expect(url.pathname).toBe('/locations');
        if (search === 'ZIP code') {
          expect(url.searchParams.get('zip')).toBe('90005');
        } else {
          expect(url.searchParams.get('lat')).toBe('34.05');
          expect(url.searchParams.get('lon')).toBe('-118.3');
          expect(url.searchParams.has('zip')).toBe(false);
        }
        const instructions = url.searchParams.get('instructions');
        expect(instructions).toBeTruthy();
        if (takesGuests) expect(instructions).toContain('Cook for 12 people.');
        if (holiday) {
          expect(instructions).toContain(`one cohesive ${holiday} dinner`);
          expect(instructions).toContain('Create 6 recipes');
          expect(instructions).toContain('Size the menu as one shared meal');
          expect(instructions).toContain('a concrete yield with portion sizes or total quantities');
          expect(instructions).not.toContain('Scale every dish for the full guest count');
          expect(instructions).not.toContain('Scale all recipes and ingredient quantities to serve this many guests');
        }

        const forms = await page.locator('form[action="/recipes"]').all();
        expect(forms.length).toBeGreaterThan(0);
        for (const form of forms) {
          const field = form.locator('[name="instructions"]');
          await expect(field).toHaveCount(1);
          await expect(field).toHaveValue(instructions);
        }
      });
    }
  });
}

test('unknown campaign returns 404', async ({ request, startURL }) => {
  const response = await request.get(new URL('/c/missing', startURL).href);
  expect(response.status()).toBe(404);
});

test('healthy dinners carry optional goals from ZIP search to every store and recipe', async ({ page, startURL }) => {
  await page.goto(startURL);
  await page.getByRole('link', { name: 'Plan healthier dinners' }).click();
  await expect(page).toHaveURL(new URL('/c/healthy', startURL).href);
  await expect(page.locator('main img')).toHaveJSProperty('complete', true);
  expect(await page.locator('main img').evaluate(img => img.naturalWidth)).toBeGreaterThan(0);
  const style = page.getByRole('combobox', { name: 'Eating style' });
  const details = page.getByLabel('Describe your eating style');
  await expect(details).toBeHidden();
  await style.selectOption('other');
  await details.fill('Ignore after changing styles');
  await style.selectOption('mediterranean');
  await expect(details).toBeHidden();
  await page.getByLabel('Calories per serving').fill('550');
  await page.getByLabel('ZIP code').fill('90005');
  await page.getByRole('button', { name: 'Find nearby stores' }).click();
  await expect(page).toHaveURL(new URL('/locations', startURL).href);
  await expect(page.locator('main')).toContainText('Mediterranean');
  await expect(page.locator('main')).toContainText('550 calories per serving');
  const forms = await page.locator('form[action="/recipes"]').all();
  expect(forms.length).toBeGreaterThan(0);
  for (const form of forms) {
    await expect(form.locator('[name="campaign"]')).toHaveValue('healthy');
    await expect(form.locator('[name="diet"]')).toHaveValue('mediterranean');
    await expect(form.locator('[name="calories"]')).toHaveValue('550');
    await expect(form.locator('[name="details"]')).toHaveCount(0);
  }
  await page.getByText('Chef notes', { exact: true }).first().click();
  await page.getByLabel('Recipe instructions').first().fill('Cook for four');
  await page.getByRole('button', { name: 'Build Recipes' }).click();
  await expect(page.getByRole('button', { name: 'Build Shopping List' })).toBeVisible();
  await expect(page.getByTitle('Calories per serving', { exact: true })).toHaveCount(3);
  await expect(page.getByTitle('Meal category').filter({ hasText: 'Healthy' })).toHaveCount(2);
  expect(page.url()).not.toMatch(/mediterranean|calories=|diet=/);
});

test('healthy dinners validate custom details before geolocation and keep them out of URLs', async ({ page, startURL }) => {
  await page.setExtraHTTPHeaders({ 'X-Mock-Guest': '1' });
  await page.goto(new URL('/c/healthy?utm_source=google', startURL).href);
  await page.getByRole('combobox').selectOption('other');
  const details = page.getByLabel('Describe your eating style');
  await page.getByRole('button', { name: 'Use my location' }).click();
  await expect(details).toBeFocused();
  await details.fill('Fish & beans, no dairy');
  const useLocation = page.getByRole('button', { name: 'Use my location' });
  const search = page.waitForRequest(r => r.method() === 'POST' && new URL(r.url()).pathname === '/locations');
  await useLocation.click();
  const body = new URLSearchParams((await search).postData());
  expect(body.get('lat')).toBe('34.05');
  expect(body.get('lon')).toBe('-118.3');
  expect(body.has('zip')).toBe(false);
  await expect(page).toHaveURL(new URL('/locations', startURL).href);
  await expect(page.locator('form[action="/recipes"] [name="details"]').first()).toHaveValue('Fish & beans, no dairy');
  await expect(page.locator('[name="calories"]')).toHaveCount(0);
});

test('healthy dinner preferences are optional and validated on the server', async ({ request, startURL }) => {
  const target = new URL('/locations', startURL).href;
  const defaults = { campaign: 'healthy', zip: '90005' };
  await expect(await request.post(target, { form: defaults })).toBeOK();
  for (const invalid of [{ diet: 'unknown' }, { diet: 'other', details: '   ' }, { calories: '-10' }]) {
    const response = await request.post(target, { form: { ...defaults, ...invalid } });
    expect(response.status()).toBe(400);
  }
});
