const { test, expect } = require('./fixtures');

test('a cook saves their favorite store and recipe preferences', async ({ page, startURL }) => {
  await page.goto(startURL);
  await page.getByLabel('ZIP code').fill('90005');
  await page.getByRole('button', { name: 'Find stores' }).click();
  const store = page.getByRole('listitem').filter({ hasText: 'Piggly Wiggly' });
  const favorite = store.getByRole('button', { name: 'Set as favorite' });
  await favorite.click();
  await expect(favorite).toHaveAttribute('aria-pressed', 'true');

  const profileURL = new URL('/user?tab=customize', startURL).href;
  await page.goto(profileURL);
  const day = page.getByLabel('Shopping day of week');
  const mail = page.getByLabel('Email me recipes on my shopping day');
  const preferences = page.getByLabel('Cooking preferences');
  const save = page.getByRole('button', { name: 'Save Preferences' });
  const saved = page.getByText('Settings saved successfully!', { exact: true });
  const directive = 'Generate 4 recipes. No shellfish.';
  await day.selectOption('Monday');
  await preferences.fill(directive);
  // Starring the first store opts a cook into mail. Exercise both choices explicitly.
  await mail.uncheck();
  await save.click();
  await expect(saved).toBeVisible();
  await page.goto(profileURL);
  await expect(mail).not.toBeChecked();
  await mail.check();
  await save.click();
  await expect(saved).toBeVisible();

  // The save responds to a POST. Read preferences through a fresh GET.
  await page.goto(profileURL);
  await expect(page.getByText('Piggly Wiggly', { exact: true })).toBeVisible();
  await expect(page.locator('input[name="favorite_store"]')).toHaveValue('70505000');
  await expect(day).toHaveValue('Monday');
  await expect(mail).toBeChecked();
  await expect(preferences).toHaveValue(directive);
});
