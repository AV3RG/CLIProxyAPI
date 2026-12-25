import { strict as assert } from 'node:assert';
import { readFileSync } from 'node:fs';
import { chromium } from 'playwright';

const html = readFileSync('dist/index.html', 'utf8');
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const files = ['same.json', 'large.json', 'offline.json'].map((name) => ({
    id: name, name, provider: 'kiro', type: 'kiro', status: 'active', source: 'file',
  }));
  let model = 'first-model';
  await page.route('**/*', (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname;
    if (path === '/panel') return route.fulfill({ body: html, contentType: 'text/html' });
    if (path.endsWith('/credentials')) return route.fulfill({ json: { files } });
    if (path.endsWith('/credentials/models')) {
      return route.fulfill({ json: { models: [{ id: 'shared' }, { id: model }] } });
    }
    if (path.endsWith('/credentials/kiro-limits')) {
      const name = url.searchParams.get('name');
      if (name === 'offline.json') return route.fulfill({ status: 503, json: {} });
      const large = name === 'large.json';
      return route.fulfill({ json: { plan_limit: large ? 1000 : 100, remaining_percent: large ? 80 : 20 } });
    }
    if (path.endsWith('/usage/models/groups')) return route.fulfill({ json: { groups: [{ name: 'shared' }] } });
    return route.fulfill({ json: {} });
  });
  await page.goto('http://demo.local/panel');
  for (const session of ['first', 'second']) {
    if (session === 'second') await page.getByRole('button', { name: 'Log out' }).click();
    model = `${session}-model`;
    await page.locator('input[type=password]').fill(session);
    await page.getByRole('button', { name: 'Connect', exact: true }).click();
    await page.getByRole('navigation', { name: 'Main' }).waitFor();
    await page.getByRole('link', { name: 'Model Limits' }).first().click();
    await page.getByText(model, { exact: true }).waitFor();
  }
  assert.equal(await page.getByText('first-model', { exact: true }).count(), 0);
  await page.getByText('50.0%', { exact: true }).waitFor();
  await page.getByText('2 of 3 reported', { exact: true }).waitFor();
  model = 'refreshed-model';
  await page.getByRole('button', { name: 'Refresh limits' }).click();
  await page.getByText(model, { exact: true }).waitFor();
  files.push({ ...files[0], id: 'new.json', name: 'new.json' });
  await page.getByRole('button', { name: 'Refresh limits' }).click();
  await page.getByText('40.0%', { exact: true }).waitFor();
  await page.getByText('3 of 4 reported', { exact: true }).waitFor();
  files.pop();
  await page.getByRole('button', { name: 'Refresh limits' }).click();
  await page.getByText('2 of 3 reported', { exact: true }).waitFor();
  await page.getByText('50.0%', { exact: true }).waitFor();
  await page.setViewportSize({ width: 390, height: 844 });
  assert.ok(await page.evaluate(() => document.body.scrollWidth <= window.innerWidth));
  for (const row of await page.locator('tbody tr').all()) {
    const account = await row.locator('td').nth(1).boundingBox();
    const action = await row.getByRole('button').boundingBox();
    assert.ok(account && account.width > 0 && action && action.x + action.width <= 390);
  }
} finally {
  await browser.close();
}
