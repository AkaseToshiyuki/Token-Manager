// Optional release check for a built UI. All API responses are synthetic.
// Pass a local Playwright (or playwright-core) ESM entry if it is not on the module path.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { preview } from 'vite';

const { chromium } = await import(process.env.TOKENMANAGER_PLAYWRIGHT_MODULE || 'playwright');
const server = await preview({
  root: dirname(fileURLToPath(import.meta.url)),
  configFile: false,
  preview: { host: '127.0.0.1', port: 0, strictPort: true },
});
let browser;
try {
  browser = await chromium.launch({
    headless: true,
    executablePath: process.env.TOKENMANAGER_CHROMIUM,
  });
  const origin = 'http://127.0.0.1:' + server.httpServer.address().port;
  const page = await browser.newPage({
    viewport: { width: 390, height: 844 },
    acceptDownloads: true,
  });
  // Keep the periodic refresh outside the download assertion window.
  await page.addInitScript(() => localStorage.setItem('tokenmanager.refreshSeconds', '60'));
  const seen = [];
  let mode = 'data';
  await page.route('**/*', async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const path = url.pathname;
    if (['/healthz', '/readyz'].includes(path)) return route.fulfill({ json: { status: 'ok' } });
    if (!path.startsWith('/api/')) return route.continue();
    seen.push(path + url.search);
    const reply = (json, status = 200) => route.fulfill({ status, json });
    if (path.endsWith('/setup/status')) return reply({ required: false, state: 'active' });
    if (path.endsWith('/auth/session'))
      return reply({
        authenticated: true,
        user: { id: 'fixture', username: 'fixture', display_name: 'UI fixture', role: 'owner' },
      });
    if (!path.endsWith('/usage')) return reply({ items: [] });
    if (mode === 'error') return reply({}, 503);
    const query = url.searchParams;
    const key = query.get('api_key_id');
    const total = mode === 'empty' ? 0 : key ? 6042 : 12501;
    const metrics = {
      requests: total ? 4 : 0,
      succeeded: total ? 3 : 0,
      failed: 0,
      canceled: 0,
      metered_requests: total ? 2 : 0,
      input_tokens: total,
      output_tokens: 0,
      total_tokens: total,
      exact_tokens: total,
      estimated_tokens: 0,
      average_queue_us: null,
      average_ttft_us: 0,
      average_output_tps_milli: null,
    };
    return reply({
      from: Number(query.get('from')),
      to: Number(query.get('to')),
      generated_at: 12345,
      bucket: query.get('bucket'),
      bucket_ms: 3600000,
      filters: key ? { api_key_id: key } : {},
      summary: metrics,
      series: Array.from({ length: mode === 'dense' ? 168 : 1 }, (_, i) => ({
        ...metrics,
        start_at: i * 3600000,
      })),
      by_api_key: total
        ? [{ ...metrics, id: 'key-1', name: ' \t＝2+2', arbitrary: 'never-export-this-field' }]
        : [],
      by_backend: total ? [{ ...metrics, id: 'backend-1', name: 'fixture', requests: 7 }] : [],
      by_logical_model: [],
    });
  });
  await page.goto(origin + '/#/usage');
  const button = page.getByRole('button', { name: '导出用量 CSV' });
  await page.getByLabel('API Key 筛选').selectOption('key-1');
  const summary = page.getByLabel('用量关键指标');
  await summary.getByText('6K', { exact: true }).waitFor();
  assert.ok(!seen.some((url) => url.includes('/runtime/pressure')));
  const details = page.getByText('查看时间桶数据');
  await details.focus();
  await page.keyboard.press('Enter');
  const table = page.getByRole('table', { name: '各时间桶精确用量' });
  await table.getByRole('cell', { name: '6042' }).waitFor();
  const before = seen.length;
  const [download] = await Promise.all([page.waitForEvent('download'), button.click()]);
  assert.equal(download.suggestedFilename(), 'tokenmanager-usage-12345.csv');
  const bytes = await readFile(await download.path());
  assert.equal(bytes.subarray(0, 3).toString('hex'), 'efbbbf');
  const csv = bytes.toString('utf8');
  assert.equal(csv.trimEnd().split('\r\n').length, 5); // header, summary, time bucket, key, backend
  assert.ok(
    csv.includes(',"key-1","","",summary,logical_request,,"","",4,3,0,0,2,6042,0,6042,6042,0,,0,'),
  );
  assert.ok(csv.includes(',"key-1","\' \t＝2+2",4,3'));
  assert.ok(csv.includes(',backend,attempt,,"backend-1","fixture",7,'));
  assert.ok(!csv.includes('12501') && !csv.includes('never-export-this-field'));
  assert.deepEqual(seen.slice(before), [], 'export must not request new data');
  assert.ok(
    await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
    'mobile page must not overflow',
  );
  const plot = page.getByRole('region', { name: '用量趋势' });
  assert.ok(await plot.evaluate((e) => e.scrollWidth <= e.clientWidth), 'one bucket fits');
  mode = 'dense';
  await page.getByRole('button', { name: '刷新' }).click();
  await page.waitForFunction(
    () => document.querySelectorAll('.usage-chart__column').length === 168,
  );
  assert.ok(await plot.evaluate((e) => e.scrollWidth > e.clientWidth), 'dense plot scrolls');
  const widths = await plot
    .locator('.usage-chart__bar')
    .evaluateAll((bars) => bars.map((bar) => bar.getBoundingClientRect().width));
  assert.ok(
    Math.max(...widths) - Math.min(...widths) <= 1,
    'axis labels preserve equal time bucket widths',
  );
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  mode = 'error';
  await page.getByRole('button', { name: '刷新' }).click();
  await page.getByText(/用量查询失败/).waitFor();
  assert.equal(await button.isDisabled(), true);
  mode = 'empty';
  await page.getByRole('button', { name: '刷新' }).click();
  await page.getByText(/没有匹配的用量记录/).waitFor();
  assert.equal(await button.isDisabled(), true);
  console.log(
    'PASS Chromium ' +
      browser.version() +
      ': mobile 390px, keyboard table, filtered CSV native download, exact counts, formula guard, no extra API, failure, retry and empty state.',
  );
} finally {
  await browser?.close();
  await new Promise((resolve) => server.httpServer.close(resolve));
}
