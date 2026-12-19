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

// Polls a page predicate from here: Playwright's own polling re-evaluates
// the predicate from a string, which the page's CSP (no unsafe-eval) refuses.
async function until(page, fn, ms = 10000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (await page.evaluate(fn)) return;
    await new Promise((r) => setTimeout(r, 100));
  }
  throw new Error('timed out waiting for ' + fn);
}

const results = [];
async function check(name, fn) {
  try { await fn(); results.push(['ok', name]); console.log('ok   ', name); }
  catch (err) { results.push(['FAIL', name, err]); console.log('FAIL ', name, '\n     ', err.message); }
}

let browser;
try {
  await waitFor(base + '/static/checkout.css');
  browser = await chromium.launch({
    ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : {}),
    // The product (return URLs) is never contacted: its navigation fails
    // locally and is recorded instead (a route() cannot see a redirect target).
    args: ['--host-resolver-rules=MAP stawi.org ~NOTFOUND'],
  });

  const newPage = async (opts = {}) => {
    const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, ...opts });
    const page = await ctx.newPage();
    page.errors = [];
    page.on('pageerror', (e) => page.errors.push(e.message));
    // Main-frame navigations, to count page loads and see the product return.
    page.loads = [];
    page.on('request', (r) => { if (r.isNavigationRequest() && r.frame() === page.mainFrame()) page.loads.push(r.url()); });
    page.on('console', (m) => {
      // The product host is unreachable on purpose (see launch).
      if (m.type() === 'error' && !/ERR_NAME_NOT_RESOLVED/.test(m.text())) page.errors.push(m.text());
    });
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

  await check('zero-screen: opening, prefetching or refreshing the page never starts a payment', async () => {
    await fetch(base + '/c/zs-push?reset', { redirect: 'manual' });
    const page = await newPage();
    for (let i = 0; i < 3; i++) await page.goto(base + '/c/zs-push');
    await page.reload();
    await fetch(base + '/c/zs-push', { headers: { Purpose: 'prefetch', 'Sec-Purpose': 'prefetch' } });
    const st = await (await fetch(base + '/c/zs-push/status')).json();
    assert.equal(st.status, 'pending', 'only the payer\'s tap (the product\'s start, or Pay) sends the push');
    assert.ok(await page.isVisible('.btn-pay'), 'the page offers the one tap');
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
    // Approve on your phone: operator, masked number, the PIN step.
    assert.equal(await page.isVisible('#step-approve'), true);
    assert.equal(await page.isVisible('#step-waiting'), false);
    assert.match(await page.textContent('.approve-chip'), /M-PESA.*\+254 7•• ••678/);
    assert.match(await page.textContent('#payment-instruction'), /M-PESA PIN/);
    const from = page.loads.length;
    // Success only on the server's word: the phone settles, then the product.
    await page.waitForSelector('#step-approve[data-stage="success"]', { timeout: 20000 });
    assert.match(await page.textContent('#confirm-title'), /Payment approved/);
    assert.equal(await page.getAttribute('.approve-steps li:last-child', 'class'), 'is-done');
    await page.screenshot({ path: path.join(shots, 'approved-phone-light.png') });
    // Paid, nothing to ask: one navigation straight back to the product
    // (the receipt page is never shown, and no timed refresh waits).
    const back = 'https://stawi.org/thanks?session=pv-flow&status=completed';
    await page.waitForRequest((r) => r.isNavigationRequest() && r.url() === back, { timeout: 20000 }).catch(() => {});
    assert.ok(page.loads.includes(back), 'returned to the product');
    assert.deepEqual(page.loads.slice(from), [base + '/c/pv-flow', back],
      'one navigation from the approved prompt: the session page answers 303 to the product');
    assert.equal(posts, 1, 'exactly one payment submitted');
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('approve on phone: help appears after 20 s and is announced once', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-help?reset');
    assert.equal(await page.isVisible('#approve-help'), false, 'no help before 20 s');
    assert.equal(await page.isVisible('#resend-form'), false, 'no new prompt while this one may be approved');
    await page.evaluate(() => {
      window.__said = [];
      new MutationObserver(() => { const t = document.getElementById('co-live').textContent; if (t) window.__said.push(t); })
        .observe(document.getElementById('co-live'), { childList: true, characterData: true, subtree: true });
    });
    await page.waitForSelector('#approve-help:not(.hidden)', { timeout: 6000 });
    assert.match(await page.textContent('#approve-help'), /phone is on and has network/);
    assert.equal(await page.getAttribute('#other-number', 'aria-disabled'), 'true');
    assert.match(await page.textContent('#resend-wait'), /paying twice.*\d:\d\d/);
    await page.waitForTimeout(4000);
    const said = await page.evaluate(() => window.__said);
    assert.deepEqual(said, ['Didn’t get the prompt? Help is below.'], 'one announcement, not a running commentary');
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('approve on phone: the countdown runs out, then the server confirms', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-closing?reset');
    assert.equal(await page.getAttribute('#step-approve', 'data-stage'), 'waiting');
    await page.waitForSelector('#step-approve[data-stage="confirming"]', { timeout: 8000 });
    assert.match(await page.textContent('#approve-status'), /Checking with M-PESA/);
    assert.match(await page.textContent('#timer-label'), /Prompt closed/);
    assert.equal(await page.isVisible('#step-approve'), true, 'still waiting: no success without the server');
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('approve on phone: expired prompt offers a fresh one, which goes through', async () => {
    const page = await newPage();
    let posts = 0;
    page.on('request', (r) => { if (r.method() === 'POST' && r.url().endsWith('/resend')) posts++; });
    await page.goto(base + '/c/pv-prompt-expired?reset');
    assert.equal(await page.getAttribute('#step-approve', 'data-stage'), 'expired');
    assert.match(await page.textContent('#confirm-title'), /The prompt expired/);
    assert.equal(await page.isVisible('#approve-help'), true);
    assert.equal(await page.isEnabled('#resend-btn'), true);
    assert.equal(await page.getAttribute('#other-method', 'aria-disabled'), null);
    await page.dblclick('#resend-btn');
    await page.waitForURL(base + '/c/pv-prompt-expired');
    await page.waitForSelector('#step-approve[data-stage="sent"], #step-approve[data-stage="waiting"]');
    await page.waitForRequest((r) => r.isNavigationRequest() && r.url() === 'https://stawi.org/thanks?session=pv-prompt-expired&status=completed', { timeout: 20000 });
    assert.equal(posts, 1, 'one new prompt for a double tap');
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('declined prompt: mapped copy, focus, and the ways forward', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-declined?reset');
    assert.match(await page.textContent('#pay-error'), /Payment declined/);
    assert.match(await page.textContent('#pay-error'), /mobile money provider declined/);
    assert.equal(await page.evaluate(() => document.activeElement && document.activeElement.id), 'pay-error');
    // One-tap page (docs/checkout-one-tap.md): retry is the one button,
    // another number opens in place.
    assert.match(await page.textContent('.btn-pay'), /Try again/);
    assert.equal(await page.isEnabled('.btn-pay'), true);
    await page.click('[data-open-number]');
    assert.equal(await page.evaluate(() => document.getElementById('another').open), true);
    assert.equal(await page.evaluate(() => document.activeElement && document.activeElement.id), 'other-number');
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('every rail failed: the page says so, points at card and keeps the methods to retry', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-all-failed');
    assert.match(await page.textContent('#pay-error'), /None of these methods could take this payment/);
    assert.match(await page.textContent('#pay-error'), /Pay by card below/);
    // Only the session's own methods (no cross-currency payment paths since #456).
    assert.equal(await page.$('#payment-paths'), null);
    assert.deepEqual(await page.$$eval('input[name=method]', (els) => els.map((e) => e.value)), ['mpesa', 'card']);
    assert.equal(await page.isEnabled('#pay-btn'), true, 'the payer may try a method again');
    assert.equal(await page.$$eval('input[name=method]:checked', (els) => els.length), 0,
      'no failed method is chosen for the payer');
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('reload resumes the prompt where it was', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-waiting?reset');
    await page.waitForTimeout(3000);
    const before = await page.textContent('#timer-num');
    await page.reload();
    assert.equal(await page.getAttribute('#step-approve', 'data-stage'), 'waiting');
    const after = await page.textContent('#timer-num');
    const secs = (s) => { const [m, x] = s.trim().split(':'); return +m * 60 + +x; };
    assert.ok(Math.abs(secs(before) - secs(after)) <= 2, `countdown resumed (${before} → ${after})`);
    assert.ok(secs(after) < 80, 'not restarted from the full window');
    await page.context().close();
  });

  await check('operator named from a network code', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-network?reset');
    assert.match(await page.textContent('.approve-chip'), /MTN MoMo.*\+256 7•• ••321/);
    assert.match(await page.textContent('#approve-hint'), /MTN MoMo PIN/);
    await page.context().close();
  });

  await check('reduced motion: a still phone', async () => {
    const page = await newPage({ reducedMotion: 'reduce' });
    await page.goto(base + '/c/pv-waiting?reset');
    const anim = await page.evaluate(() => ['.sheet', '.sheet-pin i', '.handset-stage .wave']
      .map((sel) => getComputedStyle(document.querySelector(sel)).animationName));
    assert.deepEqual(anim, ['none', 'none', 'none']);
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  await check('a provider adapter that cannot load shows provider-unavailable', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-provider');
    await page.waitForSelector('#provider-unavailable:not(.hidden)', { timeout: 10000 });
    assert.equal(await page.isVisible('#step-waiting'), false);
    await until(page, () => /temporarily unavailable/.test(document.getElementById('co-live').textContent));
    await page.context().close();
  });

  await check('lost connection is reported and recovers', async () => {
    const page = await newPage();
    await page.route('**/status', (route) => route.abort('internetdisconnected'));
    await page.goto(base + '/c/pv-offline');
    await page.waitForSelector('#net-status:not(.hidden)', { timeout: 15000 });
    await page.context().setOffline(true);
    await until(page, () => /offline/.test(document.querySelector('#net-status .banner-text').textContent));
    await page.context().setOffline(false);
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

  await check('layaway plan: card, quick choices fill the amount, typing picks another amount', async () => {
    const page = await newPage();
    await page.goto(base + '/c/pv-plan');
    assert.match(await page.textContent('.plan'), /Paying instalment 3 of 4/);
    assert.equal(await page.getAttribute('.plan-bar', 'value'), '50');
    assert.equal(await page.inputValue('#amount'), '3000');
    await page.check('input[name=amount_choice][value=max]');
    assert.equal(await page.inputValue('#amount'), '6000');
    await page.fill('#amount', '4500');
    assert.equal(await page.isChecked('input[name=amount_choice][value=other]'), true);
    await page.fill('#amount', '3000');
    assert.equal(await page.isChecked('input[name=amount_choice][value=min]'), true);
    assert.equal(await page.isVisible('.plan-rows'), false, 'schedule starts collapsed');
    await page.click('.plan-schedule summary');
    assert.equal(await page.isVisible('.plan-rows'), true);
    assert.deepEqual(page.errors, []);
    await page.context().close();
  });

  // --- screenshots ---------------------------------------------------------

  const states = [
    ['approve-waiting', '/c/pv-waiting?reset'],
    ['approve-help', '/c/pv-help-open?reset'],
    ['approve-confirming', '/c/pv-confirming?reset'],
    ['approve-expired', '/c/pv-prompt-expired?reset'],
    ['approve-operator', '/c/pv-network?reset'],
    ['approve-tenant', '/c/pv-cv-prompt?reset'],
    ['declined', '/c/pv-declined?reset'],
    ['not-approved', '/c/pv-not-approved?reset'],
    ['pay', '/c/pv-pay'],
    ['pay-profile', '/c/pv-profile'],
    ['pay-tenant-stawicv', '/c/pv-cv'],
    ['plan', '/c/pv-plan'],
    ['plan-overdue', '/c/pv-plan-overdue'],
    ['cancelled', '/c/pv-cancelled?cancelled=1'],
    ['processing', '/c/pv-confirm?reset'],
    ['otp', '/c/pv-otp'],
    ['bank-transfer', '/c/pv-bank'],
    ['provider-unavailable', '/c/pv-unavailable'],
    ['all-failed', '/c/pv-all-failed'],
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
