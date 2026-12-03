// Browser tests and screenshots for the hosted checkout.
//
//   make checkout-browser-test            (from the repository root)
//
// Starts the opt-in preview server (handlers TestBrowserPreview: the real
// handlers, templates and static assets over a scripted payment service),
// drives the pages in Chromium and writes screenshots of every state at
// phone and desktop widths, light and dark, to $SCREENSHOT_DIR.
//
// Needs Node 18+ and Playwright (require('playwright')); set CHROME_PATH to
// use an installed Chrome instead of Playwright's bundled browser.
import { spawn } from 'node:child_process';
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright');

const here = path.dirname(fileURLToPath(import.meta.url));
const repo = path.resolve(here, '../../../..');
const shots = process.env.SCREENSHOT_DIR || path.join(here, 'screenshots');
mkdirSync(shots, { recursive: true });

function freePort() {
  return new Promise((resolve) => {
    const srv = net.createServer();
    srv.listen(0, '127.0.0.1', () => { const { port } = srv.address(); srv.close(() => resolve(port)); });
  });
}

async function waitFor(url, ms = 120000) {
  const until = Date.now() + ms;
  while (Date.now() < until) {
    try { const r = await fetch(url); if (r.ok) return; } catch { /* starting */ }
    await new Promise((r) => setTimeout(r, 300));
  }
  throw new Error('preview server did not start: ' + url);
}

const port = await freePort();
const base = `http://127.0.0.1:${port}`;
const server = spawn('go', ['test', './apps/checkout/service/handlers', '-run', '^TestBrowserPreview$', '-count=1', '-v'], {
  cwd: repo,
  env: { ...process.env, CHECKOUT_PREVIEW_ADDR: `127.0.0.1:${port}`, CHECKOUT_PREVIEW_SECONDS: '900' },
  stdio: ['ignore', 'inherit', 'inherit'],
});

const results = [];
async function check(name, fn) {
  try { await fn(); results.push(['ok', name]); console.log('ok   ', name); }
  catch (err) { results.push(['FAIL', name, err]); console.log('FAIL ', name, '\n     ', err.message); }
}

let browser;
try {
  await waitFor(base + '/static/checkout.css');
  browser = await chromium.launch(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : {});

  const newPage = async (opts = {}) => {
    const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, ...opts });
    const page = await ctx.newPage();
    page.errors = [];
    page.on('pageerror', (e) => page.errors.push(e.message));
    page.on('console', (m) => { if (m.type() === 'error') page.errors.push(m.text()); });
    return page;
  };

  // --- behaviour -----------------------------------------------------------

  await check('pay page: labelled controls, keyboard method choice, no console/CSP errors', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-pay');
    const unlabelled = await page.evaluate(() => Array.from(document.querySelectorAll('input:not([type=hidden]), button'))
      .filter((el) => el.offsetParent !== null)
      .filter((el) => !(el.labels && el.labels.length) && !el.getAttribute('aria-label') && !el.textContent.trim())
      .map((el) => el.id || el.name));
    assert.deepEqual(unlabelled, []);
    await page.focus('input[name=method][value=mpesa]');
    await page.keyboard.press('ArrowDown');
    assert.equal(await page.inputValue('input[name=method]:checked'), 'card');
    assert.equal(await page.isVisible('#phone-field'), false, 'card hides the mobile money number');
    await page.keyboard.press('ArrowUp');
    assert.equal(await page.isVisible('#phone-field'), true);
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('double tap sends one payment and the page follows it to success', async () => {
    const page = await newPage();
    let posts = 0;
    page.on('request', (r) => { if (r.method() === 'POST' && r.url().endsWith('/pay')) posts++; });
    await page.goto(base + '/c/pv-flow');
    await page.fill('#email', 'amina@example.com');
    await page.fill('#phone', '254712345678');
    await page.dblclick('#pay-btn');
    await page.click('#pay-btn', { force: true, timeout: 500 }).catch(() => {});
    await page.waitForURL(base + '/c/pv-flow');
    await page.waitForSelector('body.page-confirm');
    assert.match(await page.textContent('#payment-instruction'), /M-PESA PIN/);
    await page.waitForSelector('body.page-done', { timeout: 20000 });
    assert.equal(posts, 1, 'exactly one payment submitted');
    assert.match(await page.textContent('h1'), /Payment successful/);
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('a provider adapter that cannot load shows provider-unavailable', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-provider');
    await page.waitForSelector('#provider-unavailable:not(.hidden)', { timeout: 10000 });
    assert.equal(await page.isVisible('#step-waiting'), false);
    await page.waitForFunction(() => /temporarily unavailable/.test(document.getElementById('co-live').textContent));
    await page.context().close();
  });

  await check('lost connection is reported and recovers', async () => {
    const page = await newPage();
    await page.route('**/status', (route) => route.abort('internetdisconnected'));
    await page.goto(base + '/c/pv-offline');
    await page.waitForSelector('#net-status:not(.hidden)', { timeout: 15000 });
    await page.unroute('**/status');
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await page.waitForSelector('#net-status.hidden', { state: 'attached', timeout: 10000 });
    await page.context().close();
  });

  await check('reload resumes the OTP step from server state', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-otp');
    assert.equal(await page.isVisible('#auth-otp'), true);
    await page.reload();
    assert.equal(await page.isVisible('#auth-otp'), true);
    assert.equal(await page.isVisible('#step-waiting'), false);
    await page.context().close();
  });

  await check('failure explains itself and keeps the form for a retry', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-failed');
    assert.match(await page.textContent('#pay-error'), /not enough balance/);
    assert.equal(await page.evaluate(() => document.activeElement && document.activeElement.id), 'pay-error');
    assert.equal(await page.isEnabled('#pay-btn'), true);
    await page.context().close();
  });

  await check('reduced motion stops animations', async () => {
    const page = await newPage({ reducedMotion: 'reduce' });
    await page.goto(base + '/c/pv-confirm');
    const dur = await page.evaluate(() => getComputedStyle(document.querySelector('.pulse span'), '::after').animationDuration);
    assert.ok(parseFloat(dur) < 0.01, 'animation duration ' + dur);
    await page.context().close();
  });

  // --- screenshots ---------------------------------------------------------

  const states = [
    ['pay', '/c/pv-pay'],
    ['pay-profile', '/c/pv-profile'],
    ['pay-tenant-stawicv', '/c/pv-cv'],
    ['cancelled', '/c/pv-cancelled?cancelled=1'],
    ['processing', '/c/pv-confirm'],
    ['otp', '/c/pv-otp'],
    ['bank-transfer', '/c/pv-bank'],
    ['provider-unavailable', '/c/pv-unavailable'],
    ['failed', '/c/pv-failed'],
    ['success', '/c/pv-done'],
    ['expired', '/c/pv-expired'],
    ['not-found', '/c/does-not-exist'],
  ];
  const sizes = [['phone', { width: 390, height: 844 }], ['desktop', { width: 1280, height: 860 }]];
  for (const scheme of ['light', 'dark']) {
    for (const [size, viewport] of sizes) {
      const ctx = await browser.newContext({ viewport, deviceScaleFactor: size === 'phone' ? 2 : 1, colorScheme: scheme, reducedMotion: 'reduce' });
      const page = await ctx.newPage();
      for (const [name, url] of states) {
        await page.goto(base + url);
        await page.evaluate(() => document.fonts.ready);
        await page.screenshot({ path: path.join(shots, `${name}-${size}-${scheme}.png`), fullPage: true });
      }
      await ctx.close();
    }
  }
  console.log('screenshots in', shots);
} finally {
  if (browser) await browser.close();
  server.kill('SIGTERM');
}

const failed = results.filter((r) => r[0] === 'FAIL');
console.log(`${results.length - failed.length}/${results.length} browser checks passed`);
process.exit(failed.length ? 1 : 0);
