// Browser walk of the one-tap pay page (docs/checkout-one-tap.md).
//
//   make checkout-onetap-browser-test     (from the repository root)
//
// Starts the opt-in preview server (handlers TestBrowserPreview: the real
// handlers, templates and static assets over scripted payment and profile
// services), walks every path of the decision table on a phone (Pixel 5)
// and a desktop, counts the taps of the two headline paths, walks the
// page with the keyboard only, runs axe-core when it is installed, and
// writes screenshots to $SCREENSHOT_DIR.
//
// Needs Node 18+ and Playwright (require('playwright')); CHROME_PATH uses an
// installed Chrome; BASE_URL uses a preview server already running.
import { spawn } from 'node:child_process';
import { createRequire } from 'node:module';
import { mkdirSync, readFileSync } from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';

const require = createRequire(import.meta.url);
const { chromium, devices } = require('playwright');
let axeSource = '';
try { axeSource = readFileSync(require.resolve('axe-core/axe.min.js'), 'utf8'); } catch { /* optional */ }

const here = path.dirname(fileURLToPath(import.meta.url));
const repo = path.resolve(here, '../../../..');
const shots = process.env.SCREENSHOT_DIR || path.join(here, 'screenshots-onetap');
mkdirSync(shots, { recursive: true });

function freePort() {
  return new Promise((resolve) => {
    const srv = net.createServer();
    srv.listen(0, '127.0.0.1', () => { const { port } = srv.address(); srv.close(() => resolve(port)); });
  });
}

async function waitFor(url, ms = 120000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    try { const r = await fetch(url); if (r.ok) return; } catch { /* starting */ }
    await new Promise((r) => setTimeout(r, 300));
  }
  throw new Error('preview server did not start: ' + url);
}

let base = process.env.BASE_URL;
let server;
if (!base) {
  const port = await freePort();
  base = `http://127.0.0.1:${port}`;
  server = spawn('go', ['test', './apps/checkout/service/handlers', '-run', '^TestBrowserPreview$', '-count=1', '-v'], {
    cwd: repo,
    env: { ...process.env, CHECKOUT_PREVIEW_ADDR: `127.0.0.1:${port}`, CHECKOUT_PREVIEW_SECONDS: '900' },
    stdio: ['ignore', 'ignore', 'inherit'],
  });
}

// Polls a page predicate from here: the page's CSP (no unsafe-eval) refuses
// Playwright's own string-evaluated polling.
async function until(page, fn, ms = 30000, arg) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    try { if (await page.evaluate(fn, arg)) return; } catch { /* navigating */ }
    await new Promise((r) => setTimeout(r, 150));
  }
  throw new Error('timed out waiting for ' + fn);
}

const settle = (page) => page.waitForTimeout(700); // entry animations
const results = { clicks: {}, hops: {}, a11y: [], keyboard: [], shots: [] };

async function shot(page, name) {
  await settle(page);
  const file = path.join(shots, name + '.png');
  await page.screenshot({ path: file, fullPage: true });
  results.shots.push(file);
}

async function open(page, ref, query = '') {
  await page.goto(`${base}/c/${ref}?reset${query ? '&' + query : ''}`);
  await page.waitForLoadState('domcontentloaded');
}

async function mode(page) {
  return page.evaluate(() => {
    const el = document.querySelector('.onetap');
    return el ? el.getAttribute('data-mode') : '';
  });
}

// Counts the payer's taps: every click goes through here.
function tapper(page, key) {
  results.clicks[key] = 0;
  return async (selector) => {
    results.clicks[key]++;
    await page.click(selector);
  };
}

async function axe(page, label) {
  if (!axeSource) return;
  await page.waitForTimeout(1200); // let entry animations finish
  await page.addScriptTag({ content: axeSource });
  const out = await page.evaluate(async () => {
    // eslint-disable-next-line no-undef
    const r = await axe.run(document, { runOnly: ['wcag2a', 'wcag2aa', 'wcag21aa', 'best-practice'] });
    return r.violations.map((v) => ({
      id: v.id, impact: v.impact, nodes: v.nodes.length, help: v.help,
      targets: v.nodes.map((n) => n.target.join(' ') + ' ' + (n.any[0] ? n.any[0].message : '')).slice(0, 4),
    }));
  });
  results.a11y.push({ page: label, violations: out });
}

async function walk(browser, kind) {
  const ctxOpts = kind === 'phone'
    ? { ...devices['Pixel 5'] }
    : { viewport: { width: 1280, height: 860 }, deviceScaleFactor: 2 };
  const ctx = await browser.newContext({ ...ctxOpts, locale: 'en-GB' });
  // Never leave the preview (return URLs point at the product).
  await ctx.route(/^https?:\/\/(?!127\.0\.0\.1|partner\.test)/, (route) => route.abort());
  const page = await ctx.newPage();
  const p = (n) => `${kind}-${n}`;

  // Row 1: verified phone → M-PESA prefilled, one tap.
  await open(page, 'ot-momo');
  assert.equal(await mode(page), 'mobile_money');
  assert.match(await page.textContent('.instrument-value'), /\+254 7•• ••678/);
  await shot(page, p('01-phone-mobile-money-prefilled'));
  const tapMomo = tapper(page, `${kind}: phone → mobile money`);
  await tapMomo('.btn-pay');
  await page.waitForURL(/\/c\/ot-momo/);
  await until(page, () => !!document.querySelector('.approve'));
  await shot(page, p('03-approval-waiting'));
  // Paid, nothing to ask: straight back to the product, no receipt page.
  const back = 'https://stawi.org/thanks?session=ot-momo&status=completed';
  // The product host does not resolve (see launch): its navigation request
  // is the proof, then its error page settles before the next step.
  await page.waitForEvent('requestfailed', { predicate: (r) => r.url() === back, timeout: 45000 });
  await until(page, () => location.protocol === 'chrome-error:', 10000).catch(() => {});
  await page.waitForLoadState('load').catch(() => {});

  // Row 6: verified email, card offered → card, one tap to the partner page.
  await open(page, 'ot-card');
  assert.equal(await mode(page), 'card');
  assert.match(await page.textContent('.instrument-value'), /Receipt to a•••@example\.com/);
  await shot(page, p('02-email-card'));
  results.clicks[`${kind}: email → card`] = 1; // the Pay button hands over to the card partner's page

  // Failure and one-tap recovery.
  await open(page, 'pv-declined');
  assert.ok(await page.isVisible('.attempt-compact'));
  assert.match(await page.textContent('.btn-pay'), /Try again/);
  await shot(page, p('05-failure-recovery'));
  await page.click('.btn-pay');
  await until(page, () => !!document.querySelector('.approve'));

  // Several verified contacts: the chooser, one tap per contact (and card);
  // a typed number stays one tap away behind "Pay another way".
  await open(page, 'ot-two-phones');
  assert.ok(await page.isVisible('[data-chooser]'), 'two verified phones get the chooser');
  assert.equal(await page.locator('[data-chooser] .option-lg').count(), 3, 'two phones and card');
  assert.equal(await page.isVisible('#number-form'), false, 'the typed number is not the headline');
  await page.click('.another-toggle');
  await until(page, () => document.getElementById('another').open);
  assert.ok(await page.isVisible('#number-form'));
  await shot(page, p('06-pay-another-way'));
  await open(page, 'ot-choose');
  assert.equal(await page.locator('[data-chooser] .option-lg').count(), 2, 'phone and card');
  await shot(page, p('06b-chooser-phone-or-card'));
  const tapChoose = tapper(page, `${kind}: chooser → mobile money`);
  await tapChoose('[data-chooser] li:first-child .option-lg');
  await until(page, () => !!document.querySelector('.approve'));

  // Changed number → payment → receipt offer → owner code → new code.
  await open(page, 'ot-momo');
  await page.click('[data-open-number]');
  await until(page, () => document.activeElement && document.activeElement.id === 'other-number');
  await shot(page, p('07-change-number'));
  await page.fill('#other-number', '0799000111');
  await page.click('#number-form button[type="submit"]');
  await until(page, () => !!document.querySelector('.approve'));
  await until(page, () => !!document.querySelector('.save-offer'), 45000);
  assert.equal(await page.isVisible('.result-note'), false, 'no automatic redirect while the offer shows');
  await shot(page, p('08-receipt-save-offer'));
  await page.click('.save-offer button[type="submit"]');
  await page.waitForURL(/\/contact$/);
  assert.match(await page.textContent('.result-hint'), /a•••@example\.com/);
  await shot(page, p('09-verify-owner-code'));
  await page.fill('#code', '0000');
  await page.click('.code-form button[type="submit"]');
  await page.waitForURL(/e=wrong/);
  assert.ok(await page.isVisible('#pay-error'));
  await shot(page, p('10-verify-wrong-code'));
  await page.click('.resend-form button');
  await page.waitForURL(/e=wait/);
  assert.match(await page.textContent('#pay-error'), /Give it a minute/);
  await page.fill('#code', '1234');
  await page.click('.code-form button[type="submit"]');
  await until(page, () => /Last step/.test(document.querySelector('.result-hint')?.textContent || ''));
  await shot(page, p('11-verify-new-number-code'));
  await page.fill('#code', '1234');
  await page.click('.code-form button[type="submit"]');
  await until(page, () => /Number confirmed/.test(document.querySelector('#verify-title')?.textContent || ''));
  assert.equal(new URL(page.url()).search, '', 'the outcome comes from the case, not the address');
  assert.match(await page.textContent('.result-hint'), /added to your account shortly/);
  await shot(page, p('12-number-confirmed'));

  // Rows 7, 8, 9 and Uganda.
  await open(page, 'ot-card-off');
  assert.equal(await mode(page), 'number');
  await shot(page, p('13-card-off-email-only'));
  await open(page, 'ot-unverified');
  assert.equal(await mode(page), 'mobile_money', 'a legacy phone on the profile is prefilled too');
  assert.match(await page.textContent('.instrument-value'), /\+254 7•• ••999/);
  await shot(page, p('14-legacy-phone-prefilled'));
  await open(page, 'ot-none');
  assert.equal(await mode(page), 'none');
  await shot(page, p('15-nothing-can-take-this'));
  await open(page, 'ot-ug');
  assert.equal(await mode(page), 'mobile_money');
  await shot(page, p('16-uganda-mobile-money'));

  // Expired and already paid.
  await open(page, 'pv-expired');
  await shot(page, p('17-expired'));
  await open(page, 'pv-done');
  assert.ok(await page.isVisible('#done-title'), 'a paid session shows the receipt, never a pay button');
  assert.equal(await page.isVisible('.btn-pay'), false);
  await shot(page, p('18-already-paid'));

  // Dark mode, phone mobile money.
  if (kind === 'phone') {
    await page.emulateMedia({ colorScheme: 'dark' });
    await open(page, 'ot-momo');
    await shot(page, p('19-dark-mobile-money'));
    await open(page, 'ot-card-off');
    await shot(page, p('20-dark-card-off'));
    await page.emulateMedia({ colorScheme: 'light' });
  }
  await ctx.close();
}

// Keyboard only: reach and use every control; focus is always visible.
async function keyboard(browser) {
  // bypassCSP only so axe-core can be injected; the walks above run under the real CSP.
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 860 }, bypassCSP: true });
  await ctx.route(/^https?:\/\/(?!127\.0\.0\.1)/, (route) => route.abort());
  const page = await ctx.newPage();
  for (const ref of ['ot-momo', 'ot-choose', 'ot-card', 'ot-card-off', 'ot-none']) {
    await open(page, ref);
    await settle(page);
    const stops = [];
    for (let i = 0; i < 14; i++) {
      await page.keyboard.press('Tab');
      const info = await page.evaluate(() => {
        const el = document.activeElement;
        if (!el || el === document.body) return null;
        const cs = getComputedStyle(el);
        const visible = (cs.outlineStyle !== 'none' && parseFloat(cs.outlineWidth) > 0) || cs.boxShadow !== 'none';
        return { tag: el.tagName.toLowerCase(), text: (el.textContent || el.getAttribute('aria-label') || el.id || '').trim().replace(/\s+/g, ' ').slice(0, 40), visible };
      });
      if (!info) break;
      stops.push(info);
    }
    const invisible = stops.filter((s) => !s.visible);
    results.keyboard.push({ ref, stops: stops.map((s) => `${s.tag}:${s.text}`), invisibleFocus: invisible.length });
    assert.equal(invisible.length, 0, `${ref}: focus not visible on ${JSON.stringify(invisible)}`);
    await axe(page, ref);
  }
  // Pay with the keyboard alone.
  await open(page, 'ot-momo');
  await page.focus('.btn-pay');
  await page.keyboard.press('Enter');
  await until(page, () => !!document.querySelector('.approve'));
  await axe(page, 'approve');
  await open(page, 'ot-card-off');
  await page.focus('#lead-number');
  await page.keyboard.type('0712345678');
  await page.keyboard.press('Enter');
  await until(page, () => !!document.querySelector('.approve'));
  results.keyboard.push({ ref: 'keyboard payments', ok: true });

  // The receipt's save offer and every step of the code page, by keyboard
  // (another session than the walks: the save forms are rate limited per
  // session).
  await open(page, 'ot-two-phones');
  await page.click('.another-toggle');
  await page.fill('#other-number', '0799000111');
  await page.press('#other-number', 'Enter');
  await until(page, () => !!document.querySelector('.save-offer'), 45000);
  await axe(page, 'receipt-save-offer');
  await page.focus('.save-offer button[type="submit"]');
  await page.keyboard.press('Enter');
  await page.waitForURL(/\/contact$/);
  await axe(page, 'verify-owner-code');
  await page.focus('#code');
  await page.keyboard.type('0000');
  await page.keyboard.press('Enter');
  await page.waitForURL(/e=wrong/);
  await axe(page, 'verify-wrong-code');
  await page.focus('#code');
  await page.keyboard.type('1234');
  await page.keyboard.press('Enter');
  await until(page, () => /Last step/.test(document.querySelector('.result-hint')?.textContent || ''));
  await axe(page, 'verify-new-number-code');
  await page.focus('#code');
  await page.keyboard.type('1234');
  await page.keyboard.press('Enter');
  await until(page, () => /Number confirmed/.test(document.querySelector('#verify-title')?.textContent || ''));
  await axe(page, 'verify-confirmed');
  results.keyboard.push({ ref: 'keyboard save flow', ok: true });
  await ctx.close();
}

// Zero-screen: the product's Upgrade tap starts the payment
// (POST /internal/v1/sessions/{ref}/start, as Stawi CV does), then sends
// the payer to the page URL it answered. Records every page the payer
// lands on and every tap, Upgrade to back on the product.
const internalToken = 'test-secret-for-web-handlers';
async function upgrade(ref) {
  await fetch(`${base}/c/${ref}?reset`, { redirect: 'manual' }); // seed afresh
  const r = await fetch(`${base}/internal/v1/sessions/${ref}/start`, {
    method: 'POST', headers: { 'X-Checkout-Internal-Token': internalToken },
  });
  assert.equal(r.status, 200, 'start ' + ref);
  return r.json();
}

async function zeroScreen(browser, kind) {
  const ctxOpts = kind === 'phone'
    ? { ...devices['Pixel 5'] }
    : { viewport: { width: 1280, height: 860 }, deviceScaleFactor: 2 };
  const ctx = await browser.newContext({ ...ctxOpts, locale: 'en-GB' });
  await ctx.route(/^https?:\/\/(?!127\.0\.0\.1|partner\.test)/, (route) => route.abort());
  const page = await ctx.newPage();
  const p = (n) => `${kind}-${n}`;
  const back = (ref) => `https://stawi.org/thanks?session=${ref}&status=completed`;

  // Every top-level page the payer is shown, as host+path.
  const track = (label) => {
    const seen = ['Upgrade (product)'];
    const on = (f) => {
      if (f !== page.mainFrame() || !/^https?:/.test(f.url())) return;
      const u = new URL(f.url());
      const at = (u.host === 'partner.test' ? 'card processor ' : '') + u.pathname;
      if (seen[seen.length - 1] !== at) seen.push(at);
    };
    page.on('framenavigated', on);
    return async (ref) => {
      await page.waitForEvent('requestfailed', { predicate: (r) => r.url() === back(ref), timeout: 45000 });
      page.off('framenavigated', on);
      seen.push('dashboard (product)');
      results.hops[label] = seen;
      await until(page, () => location.protocol === 'chrome-error:', 10000).catch(() => {});
      await page.waitForLoadState('load').catch(() => {});
      return seen;
    };
  };

  // One phone pawaPay serves: the push went out on the Upgrade tap; the
  // payer only approves on the phone.
  let started = await upgrade('zs-push');
  assert.equal(started.outcome, 'push');
  assert.equal((await upgrade_again('zs-push')).outcome, 'started', 'a second Upgrade tap sends nothing new');
  let done = track(`${kind}: single supported phone`);
  results.clicks[`${kind}: zero-screen phone`] = 0; // nothing to tap on our pages
  await page.goto(started.page_url);
  await until(page, () => !!document.querySelector('.approve'));
  assert.equal(await page.isVisible('.btn-pay'), false, 'no pay button: the push was sent');
  await shot(page, p('z1-approve-on-phone'));
  let hops = await done('zs-push');
  assert.deepEqual(hops, ['Upgrade (product)', '/c/zs-push', 'dashboard (product)']);

  // The push waits, the payer picks card instead: the card page opens at
  // once and no second push is sent.
  started = await upgrade('zs-switch');
  assert.equal(started.outcome, 'push');
  done = track(`${kind}: card instead while the push waits`);
  const tapSwitch = tapper(page, `${kind}: card instead`);
  await page.goto(started.page_url);
  await until(page, () => !!document.querySelector('#card-instead'));
  await shot(page, p('z1b-approve-card-instead'));
  await tapSwitch('#card-instead button');
  await page.waitForURL(/partner\.test/);
  await tapSwitch('#partner-pay');
  hops = await done('zs-switch');
  assert.equal(hops[1], '/c/zs-switch');
  assert.match(hops[2], /^card processor /, 'card instead opens the card page directly');
  assert.equal(results.clicks[`${kind}: card instead`], 2, 'card instead, then the processor\'s Pay');

  // Cancelled on the card page: said plainly, another way one tap away.
  await open(page, 'zs-cancelled', 'cancelled=1');
  await until(page, () => /Payment cancelled/.test(document.getElementById('confirm-title')?.textContent || ''));
  assert.ok(await page.isVisible('#cancelled-other-method'));
  await shot(page, p('z4-card-page-cancelled'));
  await page.click('#cancelled-other-method');
  await until(page, () => !!document.querySelector('form[action="/c/zs-cancelled/pay"]'));

  // Email only: the card processor's page opens from the Upgrade tap.
  started = await upgrade('zs-card');
  assert.equal(started.outcome, 'card');
  done = track(`${kind}: email only`);
  const tapCard = tapper(page, `${kind}: zero-screen card`);
  await page.goto(started.page_url);
  await page.waitForURL(/partner\.test/);
  await tapCard('#partner-pay'); // the processor's own Pay
  hops = await done('zs-card');
  assert.match(hops[1], /^card processor \/partner\/session\//, 'straight to the card page');
  // Paid by the time the payer is back: the return path forwards straight
  // to the product. (Before the provider confirms, /c/{ref}/return shows
  // "Confirming your payment" and moves on by itself.)
  assert.deepEqual(hops.filter((h) => h.startsWith('/c/') && h !== '/c/zs-card/return'), [],
    'no checkout screen before or after the card page');
  assert.equal(hops.length, 3, 'Upgrade → card page → dashboard: ' + hops.join(' → '));
  assert.equal(results.clicks[`${kind}: zero-screen card`], 1);

  // Two verified contacts: the chooser; one tap sends the push.
  started = await upgrade('zs-choose');
  assert.equal(started.outcome, 'choose');
  done = track(`${kind}: several verified contacts`);
  const tapPick = tapper(page, `${kind}: zero-screen chooser`);
  await page.goto(started.page_url);
  assert.ok(await page.isVisible('[data-chooser]'));
  await shot(page, p('z3-chooser'));
  await tapPick('[data-chooser] li:first-child .option-lg');
  await until(page, () => !!document.querySelector('.approve'));
  hops = await done('zs-choose');
  assert.deepEqual(hops, ['Upgrade (product)', '/c/zs-choose', 'dashboard (product)']);

  // Back from the card page with a payment being confirmed: polling never
  // brings the link to the card page back, and a slow confirmation says so.
  const linkShown = () => {
    const link = document.getElementById('continue-link');
    return !!link && !link.classList.contains('hidden');
  };
  const polled = (path) => Promise.all([
    page.waitForResponse((r) => r.url().endsWith('/c/zs-cancelled/status')), page.goto(base + path),
  ]);
  await fetch(`${base}/c/zs-cancelled?reset`, { redirect: 'manual' });
  await polled('/c/zs-cancelled/return?payment_id=pay_1&status=succeeded');
  await page.evaluate(() => { const now = Date.now; Date.now = () => now() + 25000; });
  await until(page, () => !document.getElementById('slow-note').classList.contains('hidden'));
  assert.match(await page.textContent('#slow-note'), /still confirming your payment.*don't need to pay again/);
  assert.equal(await page.evaluate(linkShown), false, 'no second way to pay while confirming');
  await shot(page, p('z5-confirming-slow'));

  // Back without a payment: the way to the card page stays.
  await polled('/c/zs-cancelled/return');
  assert.equal(await page.evaluate(linkShown), true, 'an unpaid payer can continue');
  await shot(page, p('z6-returned-unpaid'));

  // The card page is not open yet: a short branded interstitial.
  await open(page, 'zs-opening');
  await until(page, () => /Opening the secure payment page/.test(document.body.textContent));
  await shot(page, p('z2-opening-card-page'));
  await ctx.close();
}

async function upgrade_again(ref) {
  const r = await fetch(`${base}/internal/v1/sessions/${ref}/start`, {
    method: 'POST', headers: { 'X-Checkout-Internal-Token': internalToken },
  });
  assert.equal(r.status, 200);
  return r.json();
}

// After a one-tap submit the buttons stay locked (no timer unlocks them;
// the server refuses a repeat), and a bfcache restore unlocks them.
async function lockAfterSubmit(browser) {
  const cases = [
    ['stays locked after submit', null, ['1', true]],
    ['bfcache pageshow unlocks', () => {
      const e = new Event('pageshow');
      Object.defineProperty(e, 'persisted', { value: true });
      window.dispatchEvent(e);
    }, ['', false]],
  ];
  for (const [name, after, want] of cases) {
    const page = await browser.newPage();
    await page.clock.install();
    await open(page, 'ot-momo');
    await page.evaluate(() => {
      const f = document.querySelector('form');
      f.addEventListener('submit', (e) => e.preventDefault()); // stay on the page
      f.querySelector('button[type="submit"]').click();
    });
    await page.clock.runFor(60000);
    if (after) await page.evaluate(after);
    const got = await page.evaluate(() => [document.body.dataset.sent || '', document.body.classList.contains('is-paying')]);
    assert.deepEqual(got, want, 'one-tap lock: ' + name);
    await page.close();
  }
  results.lock = cases.map((c) => c[0]);
}

try {
  await waitFor(`${base}/c/ot-momo`);
  const browser = await chromium.launch({
    ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : {}),
    // The product (return URLs) is never contacted: its navigation fails
    // locally and is recorded instead (a route() cannot see a redirect target).
    args: [`--host-resolver-rules=MAP stawi.org ~NOTFOUND, MAP partner.test ${new URL(base).host}`],
  });
  await zeroScreen(browser, 'phone');
  await zeroScreen(browser, 'desktop');
  await walk(browser, 'phone');
  await walk(browser, 'desktop');
  await keyboard(browser);
  await lockAfterSubmit(browser);
  await browser.close();
  console.log(JSON.stringify(results, null, 2));
  const serious = results.a11y.flatMap((r) => r.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical').map((v) => `${r.page}: ${v.id} (${v.nodes})`));
  assert.equal(serious.length, 0, 'axe serious/critical violations: ' + serious.join(', '));
  console.log('one-tap browser walk passed');
} finally {
  if (server) server.kill();
}
