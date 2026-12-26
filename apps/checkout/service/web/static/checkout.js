/*
 * Hosted checkout — progressive enhancement for the server-rendered pages.
 *
 * The pages work without this script (forms post, the confirm page
 * refreshes itself). With it:
 *   - pay page: method/contact switching, double-submit guard, card
 *     encryption for providers that take encrypted card fields;
 *   - confirm page: one status poller (backoff, pause when hidden, resume
 *     on reconnect) drives the generic session contract —
 *       status, next_action (requires_pin | requires_otp),
 *       redirect_url + redirect_kind (page | auth),
 *       provider + client_secret + client_options,
 *       payment_instruction, bank_transfer, failure_*, expires_in —
 *     and hands provider-specific work to an adapter in
 *     /static/providers/<provider>.js (StawiCheckout.register).
 */
(function () {
  'use strict';

  var doc = document;
  var body = doc.body;
  var config = readConfig();
  var strings = config.i18n || {};

  function readConfig() {
    var el = doc.getElementById('co-config');
    if (!el) return {};
    try { return JSON.parse(el.textContent || '{}') || {}; } catch (e) { return {}; }
  }

  function t(key) { return strings[key] || ''; }
  function $(id) { return doc.getElementById(id); }
  function show(el, on) { if (el) el.classList.toggle('hidden', !on); }

  var live = $('co-live');
  function announce(text) {
    if (!live || !text) return;
    live.textContent = '';
    // A fresh text node after a tick so screen readers announce repeats.
    setTimeout(function () { live.textContent = text; }, 60);
  }

  // Buttons show a busy state and refuse a second activation.
  function setBusy(btn, busy) {
    if (!btn) return;
    var label = btn.querySelector('.btn-label');
    if (busy) {
      if (label && !btn.dataset.label) btn.dataset.label = label.textContent;
      if (label) label.textContent = t('busy') || label.textContent;
      btn.disabled = true;
      btn.setAttribute('aria-busy', 'true');
      btn.classList.add('is-busy');
    } else {
      if (label && btn.dataset.label) label.textContent = btn.dataset.label;
      btn.disabled = false;
      btn.removeAttribute('aria-busy');
      btn.classList.remove('is-busy');
    }
  }

  // Plain forms (PIN / OTP): one submission per page view.
  var stepForms = doc.querySelectorAll('form[data-step-form]');
  Array.prototype.forEach.call(stepForms, function (form) {
    form.addEventListener('submit', function (ev) {
      if (form.dataset.sent === '1') { ev.preventDefault(); return; }
      form.dataset.sent = '1';
      setBusy(form.querySelector('button[type="submit"]'), true);
    });
  });
  // Back/forward cache: a restored page must be usable again.
  window.addEventListener('pageshow', function (e) {
    if (!e.persisted) return;
    Array.prototype.forEach.call(stepForms, function (form) {
      form.dataset.sent = '';
      setBusy(form.querySelector('button[type="submit"]'), false);
    });
  });

  // One-tap page: every form (lead, alternatives, another number, code)
  // is a plain POST. One submission per page view across all of them, so
  // a double tap or a tap on a second option never starts two payments
  // (the server also claims the attempt).
  var oneTapForms = doc.querySelectorAll('form[data-onetap]');
  function oneTapLock(locked, sentForm) {
    Array.prototype.forEach.call(oneTapForms, function (f) {
      var btn = f.querySelector('button[type="submit"]');
      if (!btn) return;
      if (locked && f === sentForm) { setBusy(btn, true); return; }
      if (!locked) { setBusy(btn, false); return; }
      btn.disabled = true;
    });
    body.classList.toggle('is-paying', locked);
  }
  Array.prototype.forEach.call(oneTapForms, function (f) {
    f.addEventListener('submit', function (ev) {
      if (body.dataset.sent === '1') { ev.preventDefault(); return; }
      if (typeof f.checkValidity === 'function' && !f.checkValidity()) return;
      body.dataset.sent = '1';
      oneTapLock(true, f);
      // No timer unlocks the buttons: once the form is sent the browser
      // is navigating, and a repeat would be refused by the server anyway
      // (the attempt is claimed). A bfcache restore unlocks them (pageshow).
    });
  });
  window.addEventListener('pageshow', function (e) {
    if (!e.persisted || !oneTapForms.length) return;
    body.dataset.sent = '';
    oneTapLock(false);
  });

  // "Change" on the lead number opens the other-number form in place
  // (without JS it is a link that renders the page with it open).
  Array.prototype.forEach.call(doc.querySelectorAll('[data-open-number]'), function (a) {
    var another = $('another');
    var input = $('other-number');
    if (!another || !input) return;
    a.addEventListener('click', function (ev) {
      ev.preventDefault();
      another.open = true;
      input.focus();
      input.scrollIntoView({ block: 'center', behavior: reducedMotion() ? 'auto' : 'smooth' });
    });
  });

  // Copy buttons (bank transfer details).
  Array.prototype.forEach.call(doc.querySelectorAll('[data-copy]'), function (btn) {
    if (!navigator.clipboard) { btn.classList.add('hidden'); return; }
    btn.addEventListener('click', function () {
      var src = $(btn.getAttribute('data-copy'));
      if (!src) return;
      navigator.clipboard.writeText(src.textContent.trim()).then(function () {
        var was = btn.textContent;
        btn.textContent = t('copied') || was;
        announce(t('copied'));
        setTimeout(function () { btn.textContent = was; }, 1600);
      }).catch(function () {});
    });
  });

  // ---------------------------------------------------------------------
  // Provider adapters
  // ---------------------------------------------------------------------

  var adapters = {};
  var mounted = '';
  var mounting = '';

  function loadScript(src) {
    return new Promise(function (resolve, reject) {
      var existing = doc.querySelector('script[data-src="' + src + '"]');
      if (existing) {
        if (existing.dataset.loaded === '1') { resolve(); return; }
        existing.addEventListener('load', function () { resolve(); });
        existing.addEventListener('error', function () { reject(new Error('load failed')); });
        return;
      }
      var s = doc.createElement('script');
      s.src = src;
      s.async = true;
      s.dataset.src = src;
      s.onload = function () { s.dataset.loaded = '1'; resolve(); };
      s.onerror = function () { reject(new Error('load failed')); };
      doc.head.appendChild(s);
    });
  }

  // The context an adapter works with: generic page parts only.
  function adapterContext(secret, options) {
    var form = $('provider-card-form');
    var errorEl = $('pc-error');
    var submit = $('pc-submit');
    var styles = getComputedStyle(doc.documentElement);
    return {
      secret: secret,
      options: options || {},
      form: form,
      submit: submit,
      holder: $('pc-holder'),
      consent: form ? form.elements.recurring : null,
      saveRow: $('pc-save'),
      strings: strings,
      theme: {
        font: styles.getPropertyValue('--font-body').trim(),
        ink: styles.getPropertyValue('--ink').trim(),
        muted: styles.getPropertyValue('--ink-3').trim(),
        danger: styles.getPropertyValue('--danger').trim(),
        surface: styles.getPropertyValue('--surface').trim()
      },
      loadScript: loadScript,
      // Shows the card step once the provider's fields are ready.
      ready: function () {
        showStep('provider');
        if (submit) submit.disabled = false;
        var first = $('pc-holder');
        if (first && !first.value) first.focus({ preventScroll: true });
        announce(t('announce_step'));
      },
      showError: function (message) {
        if (!errorEl) return;
        errorEl.textContent = message || t('card_declined');
        show(errorEl, !!message || message === undefined);
      },
      clearError: function () { if (errorEl) { errorEl.textContent = ''; show(errorEl, false); } },
      setBusy: function (busy) { setBusy(submit, busy); },
      // Posts the provider's single-use token to the authorize step; the
      // payment completes server side and the poller picks it up.
      submitToken: function (token) {
        form.elements.payment_method_id.value = token;
        return fetch(form.action, {
          method: 'POST',
          headers: { 'Accept': 'application/json', 'Content-Type': 'application/x-www-form-urlencoded' },
          body: new URLSearchParams(new FormData(form)).toString(),
          credentials: 'same-origin'
        }).then(function (res) {
          if (!res.ok) throw new Error('authorize ' + res.status);
          showStep('waiting');
          poller.now();
        });
      },
      unavailable: providerUnavailable
    };
  }

  function openProvider(provider, secret, options) {
    if (mounted === secret || mounting === secret) return;
    if (!/^[a-z0-9_-]{1,32}$/.test(provider || '')) { providerUnavailable(); return; }
    mounting = secret;
    var run = function () {
      var adapter = adapters[provider];
      if (!adapter) throw new Error('no adapter');
      return Promise.resolve(adapter(adapterContext(secret, options))).then(function (ok) {
        if (ok === false) throw new Error('adapter refused');
        mounted = secret;
      });
    };
    var ready = adapters[provider] ? Promise.resolve() :
      loadScript((config.static || '/static/') + 'providers/' + provider + '.js?v=' + encodeURIComponent(config.version || ''));
    ready.then(run).catch(function () {
      mounting = '';
      providerUnavailable();
    });
  }

  function providerUnavailable() {
    showStep('none');
    show($('provider-unavailable'), true);
    announce(t('provider_unavailable'));
    poller.stop();
  }

  window.StawiCheckout = {
    register: function (name, adapter) { adapters[name] = adapter; }
  };

  // ---------------------------------------------------------------------
  // Confirm page: steps and status polling
  // ---------------------------------------------------------------------

  var steps = {
    approve: 'step-approve',
    waiting: 'step-waiting',
    bank: 'bank-transfer',
    provider: 'provider-card',
    auth: 'auth-frame-wrap',
    pin: 'auth-pin',
    otp: 'auth-otp'
  };
  var currentStep = '';

  function showStep(name) {
    Object.keys(steps).forEach(function (key) {
      show($(steps[key]), key === name);
    });
    if (name !== currentStep) {
      currentStep = name;
      if (name === 'pin' || name === 'otp') {
        var input = doc.querySelector('#' + steps[name] + ' input:not([type="hidden"])');
        if (input) input.focus({ preventScroll: false });
        announce(t('announce_step'));
      }
    }
  }

  function initialStep() {
    var found = 'waiting';
    Object.keys(steps).forEach(function (key) {
      var el = $(steps[key]);
      if (el && !el.classList.contains('hidden')) found = key;
    });
    return found;
  }

  function isExternal(url) {
    try {
      var u = new URL(url, location.href);
      return (u.protocol === 'https:' || u.protocol === 'http:') && u.origin !== location.origin;
    } catch (e) { return false; }
  }

  var leaving = false;
  function reloadPage() {
    if (leaving) return;
    leaving = true;
    poller.stop();
    // Keep what the provider said on its return link: the page reads it.
    location.replace(location.pathname + (/\/return$/.test(location.pathname) ? location.search : ''));
  }

  function setInstruction(text) {
    var el = $('payment-instruction');
    if (!el || !text) return;
    if (el.textContent !== text) el.textContent = text;
    show(el, true);
  }

  function setBankTransfer(bt) {
    if (!bt || !bt.account_number) return false;
    var fields = {
      'bt-bank': bt.bank_name, 'bt-account': bt.account_number, 'bt-name': bt.account_name,
      'bt-ref': bt.reference, 'bt-expires': bt.expires_at
    };
    Object.keys(fields).forEach(function (id) {
      var el = $(id);
      if (!el) return;
      var value = fields[id] || '';
      if (el.textContent !== value) el.textContent = value;
      var row = el.closest('div');
      if (row) show(row, value !== '');
    });
    return true;
  }

  var authOpened = '';
  function openAuth(url, kind) {
    if (authOpened === url) return;
    authOpened = url;
    if (kind === 'page') {
      // A provider's hosted page: the payer finishes there and returns here.
      var link = $('continue-link');
      if (config.left) {
        // Back from the provider (or cancelled there): never bounced to it
        // again. The link back is only for a payer who left without paying,
        // never while a payment is being confirmed.
        if (link && config.resume) { link.href = url; show(link, true); }
        return;
      }
      if (config.opening) {
        // The payer's tap on the product opened it: go straight on, and
        // replace this page so Back leaves for the product, not here.
        leaving = true;
        poller.stop();
        location.replace(url);
        return;
      }
      // Once per tab: a payer who comes Back gets a link instead of being
      // bounced to the provider again (and can still cancel).
      var key = 'co-left:' + url;
      var left = false;
      try { left = sessionStorage.getItem(key) === '1'; sessionStorage.setItem(key, '1'); } catch (e) { /* private mode */ }
      if (left && link) {
        link.href = url;
        show(link, true);
        return;
      }
      leaving = true;
      poller.stop();
      location.assign(url);
      return;
    }
    var frame = $('auth-frame');
    if (!frame) { location.assign(url); return; }
    frame.src = url;
    showStep('auth');
    announce(t('auth_title'));
  }

  // An outcome: the phone view plays it before the page moves on to the
  // receipt or the failure (only ever on the server's word).
  function settle(kind, text) {
    if (approve && currentStep === 'approve') {
      poller.stop();
      approve.finish(kind);
      setTimeout(reloadPage, reducedMotion() ? 0 : (kind === 'success' ? 1400 : 900));
      return;
    }
    announce(text);
    reloadPage();
  }

  function apply(data) {
    if (!data || !data.status) return;
    if (data.status === 'completed') {
      settle('success', t('announce_completed'));
      return;
    }
    if (data.status !== 'processing') {
      if (data.status === 'failed') settle('failed', t('announce_failed'));
      else reloadPage();
      return;
    }
    if (typeof data.expires_in === 'number') poller.expiresIn(data.expires_in);
    setInstruction(data.payment_instruction);
    var bank = setBankTransfer(data.bank_transfer);
    if (data.client_secret && data.provider) {
      openProvider(data.provider, data.client_secret, data.client_options || {});
      return;
    }
    if (data.next_action === 'requires_pin') { showStep('pin'); return; }
    if (data.next_action === 'requires_otp') { showStep('otp'); return; }
    if (data.redirect_url && isExternal(data.redirect_url)) {
      openAuth(data.redirect_url, data.redirect_kind);
      return;
    }
    if (currentStep === 'provider' || currentStep === 'auth') return;
    if (data.prompt && approve && !bank) {
      approve.sync(data.prompt);
      showStep('approve');
      return;
    }
    showStep(bank ? 'bank' : 'waiting');
  }

  function reducedMotion() {
    return !!(window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches);
  }

  function clock(sec) {
    sec = Math.max(0, Math.ceil(sec));
    return Math.floor(sec / 60) + ':' + ('0' + sec % 60).slice(-2);
  }

  // ---------------------------------------------------------------------
  // Approve on your phone: the countdown, the steps, help and the ways
  // forward, from the status contract's prompt object. The server decides
  // every transition that matters (outcome, resend); the clock here only
  // keeps the picture moving between polls.
  // ---------------------------------------------------------------------

  var approve = (function () {
    var root = $('step-approve') || doc.querySelector('.attempt');
    if (!root) return null;
    var view = root.id === 'step-approve';
    var p = config.prompt || {};
    var deadline = 0, resendAt = 0, helpAt = 0, timer = 0, stage = root.dataset.stage || '';
    var helpShown = !!($('approve-help') && !$('approve-help').classList.contains('hidden'));
    var asked = false;
    var links = [$('other-number'), $('other-method')];

    links.forEach(function (a) {
      if (a) a.addEventListener('click', function (ev) { if (a.getAttribute('aria-disabled') === 'true') ev.preventDefault(); });
    });

    function opText(key) {
      return p.operator ? t(key).replace('{op}', p.operator) : t(key + '_any');
    }
    function text(id, value) {
      var el = $(id);
      if (el && value && el.textContent !== value) el.textContent = value;
    }
    function steps(n, all) {
      Array.prototype.forEach.call(root.querySelectorAll('.approve-steps li'), function (li, i) {
        var done = all || i + 1 < n;
        li.classList.toggle('is-done', done);
        li.classList.toggle('is-current', !all && i + 1 === n);
        if (!all && i + 1 === n) li.setAttribute('aria-current', 'step'); else li.removeAttribute('aria-current');
      });
    }

    var copy = {
      sent: ['approve_title', 'prompt_status_sent', 'prompt_hint_waiting', 1],
      waiting: ['approve_title', 'prompt_status_waiting', 'prompt_hint_waiting', 2],
      confirming: ['prompt_title_confirming', 'prompt_status_confirming', 'prompt_hint_confirming', 3],
      expired: ['prompt_title_expired', 'prompt_status_expired', 'prompt_hint_expired', 2],
      success: ['prompt_title_success', 'prompt_status_success', '', 3],
      failed: ['', '', '', 2]
    };

    function setStage(next, quiet) {
      if (!view || next === stage || !copy[next]) return;
      stage = next;
      root.dataset.stage = next;
      var c = copy[next];
      var status = /_confirming$/.test(c[1]) ? opText(c[1]) : t(c[1]);
      text('confirm-title', t(c[0]));
      text('approve-status', status);
      text('approve-hint', /_waiting$/.test(c[2]) ? opText(c[2]) : t(c[2]));
      show($('approve-hint'), !!c[2]);
      show($('timer-label'), next !== 'expired' && next !== 'success');
      steps(c[3], next === 'success');
      if (quiet) return;
      // Announce what changed, not every second of it.
      if (next !== 'sent') announce(status);
      if (next === 'expired') {
        showHelp(true);
        var h = $('confirm-title');
        if (h) h.focus({ preventScroll: true });
      }
    }

    function showHelp(quiet) {
      if (helpShown) return;
      helpShown = true;
      show($('approve-help'), true);
      if (!quiet) announce(t('announce_help'));
    }

    function tick() {
      clearTimeout(timer);
      var now = Date.now();
      if (view && stage !== 'success' && stage !== 'failed') {
        var left = Math.max(0, (deadline - now) / 1000);
        var win = p.window || 1;
        // Between polls the clock moves the stage on; the next poll confirms.
        if (stage === 'sent' && win - left >= 5) setStage('waiting');
        if (left <= 0 && (stage === 'sent' || stage === 'waiting')) { setStage('confirming'); poller.now(); }
        text('timer-num', left > 0 ? clock(left) : '\u00a0');
        text('timer-label', left > 0 ? clock(left) + ' ' + t('timer_left') : t('timer_closed'));
        var ring = $('ring-fill');
        if (ring) ring.setAttribute('stroke-dashoffset', String(Math.round(100 - left * 100 / win)));
        if (now >= helpAt) showHelp(false);
      }
      var wait = Math.max(0, (resendAt - now) / 1000);
      var waitEl = $('resend-wait');
      if (waitEl && p.attempts_left !== false) {
        show(waitEl, wait > 0);
        if (wait > 0) text('resend-wait', t(stage === 'failed' ? 'resend_soon' : 'resend_wait').replace('{time}', clock(wait)));
      }
      var btn = $('resend-btn');
      if (btn) btn.disabled = wait > 0 || (view && !p.can_resend);
      // While the prompt may still be approved, the page explains the wait
      // instead of showing a button that cannot be used.
      if (view) show($('resend-form'), !btn || !btn.disabled);
      links.forEach(function (a) {
        if (!a) return;
        // Another kind of rail may be chosen at once (data-switch-now).
        if (view && wait > 0 && !a.hasAttribute('data-switch-now')) a.setAttribute('aria-disabled', 'true'); else a.removeAttribute('aria-disabled');
      });
      // The prompt is over by the clock: ask the server whether it agrees.
      if (view && wait <= 0 && !p.can_resend && !asked && p.resend_available) { asked = true; poller.now(); }
      if (!doc.hidden && stage !== 'success') timer = setTimeout(tick, 1000);
    }

    function sync(next, initial) {
      var now = Date.now();
      p = next || {};
      if (p.can_resend) asked = false;
      var d = now + (p.expires_in || 0) * 1000;
      // Keep the ring steady: only jump for a real correction.
      if (!deadline || Math.abs(d - deadline) > 1500) deadline = d;
      resendAt = now + (p.resend_in || 0) * 1000;
      helpAt = now + (p.help_in || 0) * 1000;
      if (p.operator) text('approve-op', p.operator);
      // A poll rounded a second behind the clock must not reopen a closed window.
      var back = stage === 'confirming' && (p.stage === 'sent' || p.stage === 'waiting') && now >= deadline;
      if (!back) setStage(p.stage, initial);
      tick();
    }

    doc.addEventListener('visibilitychange', function () { if (!doc.hidden) tick(); });

    return {
      start: function () { sync(p, true); },
      sync: function (next) { sync(next, false); },
      finish: function (kind) {
        setStage(kind);
        clearTimeout(timer);
        if (kind === 'success') {
          var ring = $('ring-fill');
          if (ring) ring.setAttribute('stroke-dashoffset', '0');
          text('timer-num', '\u2713');
        }
      }
    };
  }());

  // Connection banner: offline (the device says so) or reconnecting.
  function netBanner(on, offline) {
    var el = $('net-status');
    if (!el) return;
    if (on) {
      var txt = el.querySelector('.banner-text');
      if (txt) txt.textContent = t(offline ? 'offline' : 'reconnecting');
    }
    show(el, on);
  }

  // One poller per page: exponential backoff while nothing changes, faster
  // retries after a change, paused while the tab is hidden.
  var poller = (function () {
    var url = body && body.dataset.poll;
    var MIN = 1500, MAX = 10000, PROMPT_MAX = 4000, ERR_MAX = 20000, SLOW_AFTER = 120000;
    // Back from paying, "a few seconds" was promised: reassure them sooner.
    if (config.left && !config.resume) SLOW_AFTER = 20000;
    // Opening a provider page the payer is about to use: ask often (it is
    // usually ready within a second or two), then back off as usual.
    var OPEN_EVERY = 600, OPEN_FOR = 20000;
    var delay = MIN, failures = 0, timer = 0, inflight = false, stopped = !url;
    var last = '', started = Date.now(), expiryTimer = 0;

    function schedule(ms) {
      clearTimeout(timer);
      if (stopped || doc.hidden) return;
      timer = setTimeout(tick, ms);
    }

    function tick() {
      if (stopped || inflight) return;
      inflight = true;
      var ctrl = window.AbortController ? new AbortController() : null;
      var abort = setTimeout(function () { if (ctrl) ctrl.abort(); }, 15000);
      fetch(url, { headers: { 'Accept': 'application/json' }, cache: 'no-store', credentials: 'same-origin', signal: ctrl ? ctrl.signal : undefined })
        .then(function (res) {
          if (res.status === 404) { reloadPage(); return null; }
          if (!res.ok) throw new Error('status ' + res.status);
          return res.json();
        })
        .then(function (data) {
          clearTimeout(abort);
          inflight = false;
          if (!data) return;
          failures = 0;
          netBanner(false);
          // Countdowns tick down on every poll: they are not a change.
          var pr = data.prompt;
          var sig = JSON.stringify(Object.assign({}, data, {
            expires_in: 0,
            prompt: pr ? [pr.stage, pr.can_resend, pr.operator] : 0
          }));
          // A phone prompt is answered in seconds: poll it more closely.
          var cap = pr && pr.stage !== 'expired' ? PROMPT_MAX : MAX;
          delay = sig === last ? Math.min(cap, Math.round(delay * 1.4)) : MIN;
          if (config.opening && Date.now() - started < OPEN_FOR) delay = OPEN_EVERY;
          last = sig;
          apply(data);
          show($('slow-note'), currentStep === 'waiting' && Date.now() - started > SLOW_AFTER);
          schedule(delay);
        })
        .catch(function () {
          clearTimeout(abort);
          inflight = false;
          failures++;
          if (failures >= 2) netBanner(true, navigator.onLine === false);
          schedule(Math.min(ERR_MAX, MIN * Math.pow(2, failures)));
        });
    }

    doc.addEventListener('visibilitychange', function () {
      if (doc.hidden) { clearTimeout(timer); } else { delay = MIN; schedule(0); }
    });
    window.addEventListener('online', function () { netBanner(false); failures = 0; delay = MIN; schedule(0); });
    window.addEventListener('offline', function () { netBanner(true, true); });
    if (url && navigator.onLine === false) netBanner(true, true);

    return {
      start: function () { if (!stopped) schedule(0); },
      now: function () { delay = MIN; schedule(0); },
      stop: function () { stopped = true; clearTimeout(timer); clearTimeout(expiryTimer); },
      // Reload when the session expires so the payer sees the expired page.
      expiresIn: function (seconds) {
        clearTimeout(expiryTimer);
        expiryTimer = setTimeout(reloadPage, (seconds + 2) * 1000);
      }
    };
  }());

  if (body && body.dataset.poll) {
    currentStep = initialStep();
    poller.start();
  }
  if (approve) approve.start();

  // ---------------------------------------------------------------------
  // Pay page: contacts, methods, submit
  // ---------------------------------------------------------------------

  var contactRadios = doc.querySelectorAll('input[name="contact_id"]');
  var chips = doc.querySelectorAll('.method');
  var cardFields = $('card-fields');
  var phoneField = $('phone-field');
  var useSaved = $('use-saved');
  var savedRow = doc.querySelector('.saved-card');

  function selectedContactKind() {
    for (var i = 0; i < contactRadios.length; i++) {
      if (contactRadios[i].checked) return (contactRadios[i].getAttribute('data-kind') || '').toLowerCase();
    }
    return '';
  }

  function selectedChip() {
    for (var i = 0; i < chips.length; i++) {
      var radio = chips[i].querySelector('input[type="radio"]');
      if (radio && radio.checked && !chips[i].classList.contains('hidden')) return chips[i];
    }
    return null;
  }

  function isCardChip(chip) {
    return chip.getAttribute('data-card') === '1' || chip.getAttribute('data-embed') === '1';
  }

  // Email contacts pay by card only; phone contacts can use every method.
  function filterMethodsForContact() {
    var kind = selectedContactKind();
    var firstVisible = null, anyChecked = false;
    Array.prototype.forEach.call(chips, function (chip) {
      var allow = kind !== 'email' || isCardChip(chip);
      show(chip, allow);
      var radio = chip.querySelector('input[type="radio"]');
      if (!radio) return;
      radio.disabled = !allow;
      if (!allow) radio.checked = false;
      if (allow) {
        if (!firstVisible) firstVisible = radio;
        if (radio.checked) anyChecked = true;
      }
    });
    // Once every method failed to take the payment, the payer picks the
    // one to try again: none is chosen for them.
    var chipSet = $('method-chips');
    var noPreselect = chipSet && chipSet.getAttribute('data-no-preselect') === '1';
    if (!anyChecked && firstVisible && !noPreselect) firstVisible.checked = true;
    syncMethodUI();
  }

  function syncMethodUI() {
    var chip = selectedChip();
    var embed = chip && chip.getAttribute('data-embed') === '1';
    Array.prototype.forEach.call(chips, function (c) { c.classList.toggle('chip-selected', c === chip); });
    if (cardFields) show(cardFields, !!embed && !(useSaved && useSaved.checked) && !!(form && form.getAttribute('data-crypto')));
    if (savedRow && chip) {
      show(savedRow, isCardChip(chip));
      // Never submit a stored-card token with a mobile money prompt.
      if (useSaved && !isCardChip(chip)) useSaved.checked = false;
    }
    if (phoneField && chip) show(phoneField, !isCardChip(chip));
    var phone = $('phone');
    if (phone) phone.required = !!chip && !isCardChip(chip);
    // A signed-in payer's one-off number: only when chosen, and only for
    // mobile money (a card pays without it).
    var oneOffField = $('one-off-field');
    var oneOffPhone = $('one-off-phone');
    var oneOff = selectedOneOff();
    var needOneOff = oneOff && !!chip && !isCardChip(chip);
    if (oneOffField) show(oneOffField, oneOff);
    if (oneOffPhone) oneOffPhone.required = needOneOff;
  }

  function selectedOneOff() {
    for (var i = 0; i < contactRadios.length; i++) {
      if (contactRadios[i].checked) return contactRadios[i].getAttribute('data-one-off') === '1';
    }
    return false;
  }

  Array.prototype.forEach.call(contactRadios, function (r) { r.addEventListener('change', filterMethodsForContact); });
  Array.prototype.forEach.call(chips, function (chip) {
    var radio = chip.querySelector('input[type="radio"]');
    if (radio) radio.addEventListener('change', syncMethodUI);
  });
  if (useSaved) useSaved.addEventListener('change', syncMethodUI);

  // Bounded amount: a quick choice ("Next instalment", "Pay it all") puts
  // its amount in the field; typing a different amount picks "Another
  // amount". Without JS the server reads the chosen radio.
  var amountInput = $('amount');
  var amountChoices = doc.querySelectorAll('input[name="amount_choice"]');
  function syncAmountChoice() {
    Array.prototype.forEach.call(amountChoices, function (r) {
      var label = r.closest('.choice');
      if (label) label.classList.toggle('is-selected', r.checked);
    });
  }
  if (amountInput && amountChoices.length) {
    Array.prototype.forEach.call(amountChoices, function (r) {
      r.addEventListener('change', function () {
        var value = r.getAttribute('data-amount');
        if (value) amountInput.value = value;
        else if (r.checked) amountInput.focus();
        syncAmountChoice();
      });
    });
    amountInput.addEventListener('input', function () {
      var match = null;
      Array.prototype.forEach.call(amountChoices, function (r) {
        var value = r.getAttribute('data-amount');
        if (value && value === amountInput.value.trim()) match = r;
      });
      Array.prototype.forEach.call(amountChoices, function (r) {
        r.checked = match ? r === match : r.value === 'other';
      });
      syncAmountChoice();
    });
    syncAmountChoice();
  }

  var form = $('pay-form');
  if (chips.length) filterMethodsForContact();

  // Focus the failure banner so keyboard and screen-reader users hear it.
  var payError = $('pay-error');
  if (payError) payError.focus({ preventScroll: true });

  if (form) {
    form.addEventListener('submit', function (ev) {
      var btn = $('pay-btn');
      if (form.dataset.sent === '1') { ev.preventDefault(); return; }
      var chip = selectedChip();
      var embed = chip && chip.getAttribute('data-embed') === '1';
      if (!embed || (useSaved && useSaved.checked) || !form.getAttribute('data-crypto')) {
        form.dataset.sent = '1';
        setBusy(btn, true);
        return;
      }
      ev.preventDefault();
      encryptAndSubmit(btn);
    });
    // Back/forward cache: a restored page must be usable again.
    window.addEventListener('pageshow', function (e) {
      if (e.persisted) { form.dataset.sent = ''; setBusy($('pay-btn'), false); }
    });
  }

  function cardError(message) {
    var el = $('card-error');
    if (!el) return;
    el.textContent = message || '';
    show(el, !!message);
  }

  function encryptAndSubmit(btn) {
    var pan = (($('card-number') || {}).value || '').replace(/\s+/g, '');
    var exp = ($('card-exp') || {}).value || '';
    var cvv = ($('card-cvv') || {}).value || '';
    var parts = exp.split('/');
    var mm = (parts[0] || '').trim();
    var yy = (parts[1] || '').trim();
    if (yy.length === 4) yy = yy.slice(2);
    if (pan.length < 12 || mm.length !== 2 || yy.length !== 2 || cvv.length < 3) {
      cardError(t('card_check'));
      return;
    }
    cardError('');
    form.dataset.sent = '1';
    setBusy(btn, true);
    fetch(form.getAttribute('data-crypto'), { headers: { 'Accept': 'application/json' }, credentials: 'same-origin' })
      .then(function (r) { if (!r.ok) throw new Error('crypto'); return r.json(); })
      .then(function (cfg) {
        if (!cfg.encryption_key) throw new Error('no key');
        return encryptCard(cfg.encryption_key, pan, mm, yy, cvv);
      })
      .then(function (enc) {
        $('enc-pan').value = enc.encrypted_card_number;
        $('enc-mm').value = enc.encrypted_expiry_month;
        $('enc-yy').value = enc.encrypted_expiry_year;
        $('enc-cvv').value = enc.encrypted_cvv;
        $('enc-nonce').value = enc.nonce;
        // Clear cleartext before submit (defence in depth).
        Array.prototype.forEach.call(doc.querySelectorAll('[data-clear-card]'), function (el) {
          el.value = '';
          el.removeAttribute('name');
        });
        form.submit();
      })
      .catch(function () {
        form.dataset.sent = '';
        setBusy(btn, false);
        cardError(t('card_encrypt_failed'));
      });
  }

  function generateNonce(len) {
    var chars = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
    var arr = new Uint8Array(len);
    crypto.getRandomValues(arr);
    var out = '';
    for (var i = 0; i < len; i++) out += chars[arr[i] % chars.length];
    return out;
  }

  function b64ToBytes(b64) {
    var bin = atob(b64);
    var bytes = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    return bytes;
  }

  function bytesToB64(buf) {
    var bytes = new Uint8Array(buf);
    var s = '';
    for (var i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
    return btoa(s);
  }

  function encryptAESGCM(plain, keyB64, nonce) {
    return crypto.subtle.importKey('raw', b64ToBytes(keyB64), { name: 'AES-GCM' }, false, ['encrypt'])
      .then(function (key) {
        return crypto.subtle.encrypt({ name: 'AES-GCM', iv: new TextEncoder().encode(nonce) }, key, new TextEncoder().encode(plain));
      })
      .then(bytesToB64);
  }

  // AES-GCM must never reuse an IV under one key: each field gets its own
  // IV, the shared nonce with its last character replaced by the field
  // index (0 = PAN, 1 = month, 2 = year, 3 = CVV). Decrypting adapters apply
  // the same rule (pkg/collection ExtraCardNonce).
  function fieldIV(nonce, index) {
    return nonce.slice(0, nonce.length - 1) + String(index);
  }

  function encryptCard(keyB64, pan, mm, yy, cvv) {
    var nonce = generateNonce(12);
    return Promise.all([
      encryptAESGCM(pan, keyB64, fieldIV(nonce, 0)),
      encryptAESGCM(mm, keyB64, fieldIV(nonce, 1)),
      encryptAESGCM(yy, keyB64, fieldIV(nonce, 2)),
      encryptAESGCM(cvv, keyB64, fieldIV(nonce, 3))
    ]).then(function (p) {
      return {
        encrypted_card_number: p[0], encrypted_expiry_month: p[1], encrypted_expiry_year: p[2],
        encrypted_cvv: p[3], nonce: nonce
      };
    });
  }

  // A card-only checkout has nothing to choose: when the server marks the
  // form (only Dodo configured or mobile money does not serve the payer's
  // region, with profile contacts already on the session), start the card
  // provider page as soon as the page is ready. Prefetches and link
  // previews do not run this script.
  var autoPayForm = doc.querySelector('form[data-autopay]');
  if (autoPayForm) {
    setTimeout(function () {
      if (body.dataset.sent === '1' || autoPayForm.dataset.sent === '1') return;
      if (typeof autoPayForm.checkValidity === 'function' && !autoPayForm.checkValidity()) return;
      if (typeof autoPayForm.requestSubmit === 'function') autoPayForm.requestSubmit();
      else autoPayForm.submit();
    }, 0);
  }
}());
