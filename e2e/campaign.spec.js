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
        await expect(searchForm).toHaveAttribute('action', '/locations');
        await expect(searchForm).toHaveAttribute('method', /get/i);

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
        const { pathname, searchParams } = new URL(page.url());
        expect(pathname).toBe('/locations');
        expect(searchParams.get('campaign')).toBe(slug);
        if (takesGuests) expect(searchParams.get('guests')).toBe('12');
        if (search === 'ZIP code') {
          expect(searchParams.get('zip')).toBe('90005');
        } else {
          expect(searchParams.get('lat')).toBe('34.05');
          expect(searchParams.get('lon')).toBe('-118.3');
          expect(searchParams.has('zip')).toBe(false);
        }
        const forms = await page.locator('form[action="/recipes"]').all();
        expect(forms.length).toBeGreaterThan(0);
        for (const form of forms) {
          await expect(form.locator('[name="campaign"]')).toHaveValue(slug);
          if (takesGuests) await expect(form.locator('[name="guests"]')).toHaveValue('12');
          await expect(form.locator('input[name="instructions"]')).toHaveCount(0);
        }
        for (const notes of await page.getByLabel('Recipe instructions').all()) {
          await expect(notes).toHaveValue('');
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
  await expect(page).toHaveURL(url => url.pathname === '/locations');
  expect(Object.fromEntries(new URL(page.url()).searchParams)).toEqual({
    campaign: 'healthy', diet: 'mediterranean', calories: '550', zip: '90005',
  });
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
  const generation = page.waitForRequest(r => r.method() === 'POST' && new URL(r.url()).pathname === '/recipes');
  await page.getByRole('button', { name: 'Build Recipes' }).click();
  expect((await generation).postDataJSON()).toMatchObject({
    campaign: 'healthy', diet: 'mediterranean', calories: '550', instructions: 'Cook for four',
  });
  await expect(page.getByRole('button', { name: 'Build Shopping List' })).toBeVisible();
  await expect(page.getByTitle('Calories per serving', { exact: true })).toHaveCount(3);
  expect(page.url()).not.toMatch(/mediterranean|calories=|diet=/);
});

test('healthy dinners validate custom details before geolocation and restore them on reload', async ({ page, startURL }) => {
  await page.setExtraHTTPHeaders({ 'X-Mock-Guest': '1' });
  await page.goto(new URL('/c/healthy?utm_source=google', startURL).href);
  await page.getByRole('combobox').selectOption('other');
  const details = page.getByLabel('Describe your eating style');
  await page.getByRole('button', { name: 'Use my location' }).click();
  await expect(details).toBeFocused();
  await details.fill('Fish & beans, no dairy');
  const useLocation = page.getByRole('button', { name: 'Use my location' });
  await useLocation.click();
  await expect(page).toHaveURL(url => url.pathname === '/locations');
  const query = new URL(page.url()).searchParams;
  expect(query.get('lat')).toBe('34.05');
  expect(query.get('lon')).toBe('-118.3');
  expect(query.has('zip')).toBe(false);
  expect(query.get('details')).toBe('Fish & beans, no dairy');
  await page.reload();
  await expect(page.locator('form[action="/recipes"] [name="details"]').first()).toHaveValue('Fish & beans, no dairy');
  await expect(page.locator('[name="calories"]')).toHaveCount(0);
});

test('healthy dinner preferences are optional and validated on the server', async ({ request, startURL }) => {
  const target = new URL('/locations', startURL).href;
  const defaults = { campaign: 'healthy', zip: '90005' };
  await expect(await request.get(target, { params: defaults })).toBeOK();
  expect((await request.post(target, { form: defaults })).status()).toBe(405);
  for (const invalid of [{ diet: 'unknown' }, { diet: 'other', details: '   ' }, { calories: '-10' }]) {
    const response = await request.get(target, { params: { ...defaults, ...invalid } });
    expect(response.status()).toBe(400);
  }
});

async function startCampaign(page, startURL, slug) {
  await page.route('https://test.careme.cooking/recipe/**/image', route => route.abort());
  await page.goto(new URL('/c/' + slug, startURL).href);
  if (slug === 'healthy') {
    await page.getByRole('combobox').selectOption('other');
    await page.getByLabel('Describe your eating style').fill('Pescatarian, no shellfish');
    await page.getByLabel('Calories per serving').fill('550');
  }
  if (slug === 'christmas') await page.getByLabel('How many people are coming?').fill('8');
  await page.getByLabel('ZIP code').fill('90005');
  await page.getByRole('button', { name: 'Find nearby stores' }).click();
  await page.getByText('Chef notes', { exact: true }).first().click();
  await page.getByLabel('Recipe instructions').first().fill('Use my leftover squash');
  await page.getByRole('button', { name: 'Build Recipes' }).click();
  await expect(page.getByRole('button', { name: 'Build Shopping List' })).toBeVisible();
}

test('cooks review and edit preferences without saving chef notes or changing mail settings', async ({ page, startURL }) => {
  const profile = new URL('/user?tab=customize', startURL).href;
  const settings = { directive: 'Cook for two.', shopping_day: 'Tuesday', mail_opt_in: '1', favorite_store: '70505000' };
  await expect(await page.request.post(profile, { form: settings })).toBeOK();
  await startCampaign(page, startURL, 'healthy');
  await page.getByText('Remember my preferences', { exact: true }).click();
  const preview = page.getByLabel('Cooking preferences for future menus');
  await expect(preview).toHaveValue(/^Cook for two\.[\s\S]+Pescatarian, no shellfish[\s\S]+550 calories/);
  expect(await preview.inputValue()).not.toMatch(/squash|category|recipe_instructions/);
  const viewer = await page.context().browser().newPage();
  try {
    await viewer.goto(page.url());
    await expect(viewer.locator('#dinner-preferences')).toHaveCount(0);
    await expect(viewer.locator('body')).not.toContainText('Pescatarian');
    await viewer.goto(profile);
    await expect(viewer.getByLabel('Cooking preferences')).toHaveValue(settings.directive);
  } finally {
    await viewer.close();
  }
  const edited = 'Cook for two. Pescatarian, no shellfish. About 550 calories per serving.';
  await preview.fill(edited);
  await page.getByRole('button', { name: 'Save preferences' }).click();
  await expect(page.getByText('Preferences saved for future menus.', { exact: false })).toBeVisible();
  await page.reload();
  await expect(page.locator('#dinner-preferences')).toHaveCount(0);
  await page.goto(profile);
  await expect(page.getByLabel('Cooking preferences')).toHaveValue(edited);
  await expect(page.getByLabel('Shopping day of week')).toHaveValue('Tuesday');
  await expect(page.getByLabel('Email me recipes on my shopping day')).toBeChecked();
  await expect(page.locator('[name="favorite_store"]')).toHaveValue('70505000');
});

test('guest signup returns to an editable preview without saving until confirmed', async ({ page, startURL }) => {
  await page.setExtraHTTPHeaders({ 'X-Mock-Guest': '1' });
  await startCampaign(page, startURL, 'vegetarian');
  const offer = page.locator('#dinner-preferences');
  const signup = offer.getByRole('link', { name: /Sign up/ });
  const link = new URL(await signup.getAttribute('href'), startURL);
  expect(link.pathname).toBe('/sign-up');
  const target = Buffer.from(link.searchParams.get('return_to_b64'), 'base64url').toString();
  expect(target).toBe('/recipes?h=' + new URL(page.url()).searchParams.get('h') + '&preferences=review#dinner-preferences');
  // Mock Clerk has no hosted sign-up page. Finish the return as a signed-in user.
  await page.setExtraHTTPHeaders({});
  await page.goto(new URL(target, startURL).href);
  const editor = page.getByLabel('Cooking preferences for future menus');
  await expect(editor).toBeVisible();
  await expect(editor).toHaveValue(/vegetarian dinners/);
  await page.getByRole('button', { name: 'Just this week' }).click();
  await expect(offer).toHaveCount(0);
  await page.reload();
  await expect(offer).toHaveCount(0);
  await page.goto(new URL('/user?tab=customize', startURL).href);
  await expect(page.getByLabel('Cooking preferences')).toHaveValue('');
});

test('holiday dinners stay on this menu', async ({ page, startURL }) => {
  await startCampaign(page, startURL, 'christmas');
  await expect(page.locator('#dinner-preferences')).toHaveCount(0);
  await expect(page.getByLabel('Note to chef')).toHaveAttribute('placeholder', 'Use my leftover squash');
});
