const { test, expect } = require('./fixtures');

// A one-pixel PNG exercises file selection and multipart upload.
const photo = {
  name: 'market.png',
  mimeType: 'image/png',
  buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4//8/AAX+Av4N70a4AAAAAElFTkSuQmCC', 'base64'),
};

async function prepareUpload(page, startURL) {
  // The upload module imports Compressor from a CDN. Small photos pass through untouched.
  await page.route('https://esm.sh/compressorjs@*', route => route.fulfill({
    contentType: 'application/javascript',
    headers: { 'access-control-allow-origin': '*' },
    body: 'export default null;',
  }));
  await page.goto(new URL('/farmersmarket', startURL).href);
  await expect(page.getByRole('heading', { name: 'Farmers market finds' })).toBeVisible();
  const form = page.locator('#farmers-market-form');
  await expect(form).toHaveAttribute('hx-post', '/farmersmarket');
  await expect(form.locator('input[name="lat"]')).toHaveValue('');
  await expect(form.locator('input[name="lon"]')).toHaveValue('');
  await page.getByLabel('Market name').fill('Test Market');
  await page.getByLabel('Market photos').setInputFiles(photo);
}

test('rejects an upload without coordinates and targets its form error', async ({ request, startURL }) => {
  const response = await request.post(new URL('/farmersmarket', startURL).href, {
    headers: { 'HX-Request': 'true' },
    multipart: { name: 'Test Market', photos: photo },
  });
  expect(response.status()).toBe(200);
  expect(response.headers()['hx-retarget']).toBe('#farmers-market-error');
  expect(response.headers()['hx-reswap']).toBe('outerHTML');
  const error = await response.text();
  expect(error).toContain('id="farmers-market-error"');
  expect(error).toContain('invalid latitude');
});

test('uploads a photo at the current location and shows nearby stores', async ({ page, context, startURL }) => {
  await context.setGeolocation({ latitude: 47.61, longitude: -122.33 });
  await context.grantPermissions(['geolocation'], { origin: new URL(startURL).origin });
  await prepareUpload(page, startURL);

  // Capture the HTMX redirect even when analysis finishes on the first status poll.
  const [status] = await Promise.all([
    page.waitForResponse(response => new URL(response.url()).pathname.startsWith('/farmersmarket/status/') && response.headers()['hx-redirect']),
    expect(page.locator('#farmers-market-work[hx-get^="/farmersmarket/status/"]').getByRole('heading', {
      name: 'Looking through your market photos',
    })).toBeVisible(),
    page.getByRole('button', { name: "Cook from today's finds" }).click(),
  ]);
  expect(status.status()).toBe(200);
  const locations = new URL(status.headers()['hx-redirect'], startURL);
  expect(locations.pathname).toBe('/locations');
  expect(locations.searchParams.get('lat')).toBe('47.61');
  expect(locations.searchParams.get('lon')).toBe('-122.33');
  expect(locations.searchParams.has('zip')).toBe(false);
  await expect(page).toHaveURL(locations.href);
  await expect(page.getByText('Big Willys', { exact: true })).toBeVisible();
});
