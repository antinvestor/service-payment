(function () {
  'use strict';

  // --- polling for confirm page ---
  var body = document.body;
  var pollURL = body && body.dataset.poll;
  var returnURL = body && body.dataset.return;

  if (pollURL) {
    var intervalID = setInterval(function () {
      fetch(pollURL)
        .then(function (res) { return res.json(); })
        .then(function (data) {
          // Terminal status always wins — never chase a redirect after completion.
          if (data.status === 'completed' || data.status === 'failed') {
            clearInterval(intervalID);
            finish(data);
            return;
          }
          showInstruction(data.payment_instruction);
          showBankTransfer(data.bank_transfer);
          // A provider whose JS collects the card on this page. Keep
          // polling: the provider's answer (or signed webhook) settles it.
          if (data.client_secret) {
            if (openProviderCheckout(data.provider, data.client_secret, data.client_options || {})) return;
            showProviderUnavailable();
            return;
          }
          if (data.next_action === 'requires_pin') {
            showAuthStep('auth-pin');
            return;
          }
          if (data.next_action === 'requires_otp') {
            showAuthStep('auth-otp');
            return;
          }
          if (data.redirect_url && isExternalAuthRedirect(data.redirect_url)) {
            // 3DS / external auth — try iframe first, else top-level (banks often block iframe).
            clearInterval(intervalID);
            if (!openAuthFrame(data.redirect_url)) {
              window.location = data.redirect_url;
            } else {
              // Keep a soft poll so we leave the frame when charge completes.
              intervalID = setInterval(function () {
                fetch(pollURL)
                  .then(function (r) { return r.json(); })
                  .then(function (d) {
                    if (d.status === 'completed' || d.status === 'failed') {
                      clearInterval(intervalID);
                      finish(d);
                    }
                  })
                  .catch(function () {});
              }, 2500);
            }
          }
        })
        .catch(function () { /* network error — keep polling */ });
    }, 2000);
  }

  function finish(data) {
    if (data.status === 'completed') {
      if (returnURL) {
        location.href = returnURL;
      } else {
        var dest = returnURL || location.href;
        var sep = dest.indexOf('?') >= 0 ? '&' : '?';
        var session = body.dataset.session || '';
        location.href = dest + sep + 'status=completed' +
          (session ? '&session=' + encodeURIComponent(session) : '');
      }
    } else {
      location.reload();
    }
  }

  // --- provider checkouts on this page ---
  // Each adapter mounts its provider's card fields for the client-side key
  // and public options the provider's integration reported, and posts the
  // provider's token to the authorize step. Returns false when it cannot.
  var providerCheckouts = {
    paysafe: openPaysafeFields
  };
  var providerCheckoutOpened = '';

  function openProviderCheckout(provider, secret, options) {
    if (providerCheckoutOpened === secret) return true;
    var open = providerCheckouts[provider];
    if (!open || !open(secret, options)) return false;
    providerCheckoutOpened = secret;
    return true;
  }

  function loadScript(src, done) {
    var existing = document.querySelector('script[data-provider-src="' + src + '"]');
    if (existing && existing.dataset.loaded === 'true') { done(null); return; }
    var s = document.createElement('script');
    s.src = src;
    s.async = true;
    s.dataset.providerSrc = src;
    s.onload = function () { s.dataset.loaded = 'true'; done(null); };
    s.onerror = function () { done(new Error('load failed')); };
    document.head.appendChild(s);
  }

  function showProviderUnavailable() {
    var el = document.getElementById('provider-unavailable');
    if (el) el.classList.remove('hidden');
    var card = document.getElementById('provider-card');
    if (card) card.classList.add('hidden');
    var spin = document.querySelector('.spinner');
    if (spin) spin.classList.add('hidden');
  }

  function showSpinner(on) {
    var spin = document.querySelector('.spinner');
    if (spin) spin.classList.toggle('hidden', !on);
  }

  // Posts the provider's token to the authorize step (the same route as
  // PIN / OTP). The payment completes server side; polling picks it up.
  function submitProviderToken(form, token, done) {
    form.elements.payment_method_id.value = token;
    var body = new URLSearchParams(new FormData(form));
    fetch(form.action, {
      method: 'POST',
      headers: { 'Accept': 'application/json', 'Content-Type': 'application/x-www-form-urlencoded' },
      body: body.toString(),
      credentials: 'same-origin'
    }).then(function (res) { done(res.ok ? null : new Error('authorize ' + res.status)); })
      .catch(function (err) { done(err); });
  }

  // Paysafe (Paysafe.js hosted fields, https://developer.paysafe.com/en/paysafe-js/):
  // the single-use token key is public by design; tokenize runs 3-D Secure
  // and returns a payment handle token the integration charges.
  var PAYSAFE_JS = 'https://hosted.paysafe.com/js/v1/latest/paysafe.min.js';
  var paysafeAttempt = 0;

  // 3-D Secure 2 for a Paysafe.js tokenize
  // (https://developer.paysafe.com/en/api-docs/paysafe-js/tokenize/).
  // Paysafe.js permits only PAYMENT_TRANSACTION and INSTALMENT_TRANSACTION
  // as authenticationPurpose (RECURRING_TRANSACTION belongs to the Payments
  // API's own payment handle request), and billingCycle is required only
  // for INSTALMENT_TRANSACTION, whose fixed authorization count does not fit
  // an open-ended subscription. A card the payer agrees to keep is the
  // cardholder-initiated first payment of a recurring series: it is
  // authenticated with a mandated challenge (requestorChallengePreference),
  // and the payment marks it storedCredential RECURRING / INITIAL (the
  // Credentials-On-File guide), which the renewals then name.
  function paysafeThreeDs(saving) {
    var threeDs = {
      merchantUrl: window.location.origin + window.location.pathname,
      deviceChannel: 'BROWSER',
      messageCategory: 'PAYMENT',
      authenticationPurpose: 'PAYMENT_TRANSACTION',
      transactionIntent: 'GOODS_OR_SERVICE_PURCHASE',
      useThreeDSecureVersion2: true
    };
    if (saving) threeDs.requestorChallengePreference = 'CHALLENGE_MANDATED';
    return threeDs;
  }

  function openPaysafeFields(apiKey, opts) {
    var wrap = document.getElementById('provider-card');
    var form = document.getElementById('provider-card-form');
    if (!wrap || !form || !opts.currencyCode || !(opts.amount > 0) || !opts.merchantRefNum) return false;
    var submit = document.getElementById('pc-submit');
    var errorEl = document.getElementById('pc-error');
    var save = document.getElementById('pc-save');
    var holder = document.getElementById('pc-holder');
    if (holder && opts.holderName && !holder.value) holder.value = opts.holderName;
    var consent = form.elements.recurring;
    if (save) save.classList.toggle('hidden', !opts.saveCard);
    if (consent && !opts.saveCard) { consent.checked = false; consent.disabled = true; }

    function showError(message) {
      if (!errorEl) return;
      errorEl.textContent = message || errorEl.dataset.declined || '';
      errorEl.classList.toggle('hidden', !errorEl.textContent);
    }

    loadScript(PAYSAFE_JS, function (err) {
      if (err || !window.paysafe || !window.paysafe.fields) { showProviderUnavailable(); return; }
      var setup = {
        currencyCode: opts.currencyCode,
        environment: opts.environment === 'LIVE' ? 'LIVE' : 'TEST',
        fields: {
          cardNumber: { selector: '#pc-card-number', placeholder: '•••• •••• •••• ••••', separator: ' ' },
          expiryDate: { selector: '#pc-expiry', placeholder: 'MM / YY' },
          cvv: { selector: '#pc-cvv', placeholder: 'CVV', optional: false }
        },
        style: { input: { 'font-size': '16px', 'font-family': 'inherit' } }
      };
      if (opts.accountId) setup.accounts = { default: Number(opts.accountId) };
      window.paysafe.fields.setup(apiKey, setup).then(function (instance) {
        return instance.show().then(function (methods) {
          if (!methods || !methods.card || methods.card.error) throw new Error('card unavailable');
          showSpinner(false);
          wrap.classList.remove('hidden');
          if (submit) submit.disabled = false;
          form.addEventListener('submit', function (ev) {
            ev.preventDefault();
            if (submit) submit.disabled = true;
            showError('');
            paysafeAttempt++;
            var name = holder ? holder.value.trim() : '';
            // Read at submit: the payer may tick or untick it until then.
            var saving = !!(opts.saveCard && consent && consent.checked);
            var tokenizeOpts = {
              amount: opts.amount,
              transactionType: 'PAYMENT',
              paymentType: 'CARD',
              // One handle per attempt; the payment's merchantRefNum is the prompt.
              merchantRefNum: opts.merchantRefNum + '-' + paysafeAttempt + '-' + Date.now(),
              customerDetails: { holderName: name || opts.holderName || '' }
            };
            if (opts.accountId) tokenizeOpts.accountId = Number(opts.accountId);
            if (opts.threeDs) tokenizeOpts.threeDs = paysafeThreeDs(saving);
            instance.tokenize(tokenizeOpts).then(function (result) {
              submitProviderToken(form, result.token, function (postErr) {
                if (postErr) {
                  if (submit) submit.disabled = false;
                  showError();
                  return;
                }
                wrap.classList.add('hidden');
                showSpinner(true);
              });
            }).catch(function (tokErr) {
              if (submit) submit.disabled = false;
              showError(tokErr && tokErr.displayMessage);
            });
          });
        });
      }).catch(function () { showProviderUnavailable(); });
    });
    return true;
  }

  // Ignore redirects back to this checkout host (providers echo success_url).
  function isExternalAuthRedirect(url) {
    if (!url) return false;
    try {
      var u = new URL(url, window.location.href);
      if (u.protocol !== 'http:' && u.protocol !== 'https:') return false;
      // Same origin as the confirm page = our pay.* session, not a bank ACS.
      if (u.origin === window.location.origin) return false;
      return true;
    } catch (e) {
      return false;
    }
  }

  // Provider instructions (mobile money approval, bank transfer details)
  // may arrive after the confirm page rendered; surface them without a reload.
  function showInstruction(text) {
    var el = document.getElementById('payment-instruction');
    if (!el || !text) return;
    if (el.textContent !== text) el.textContent = text;
    el.classList.remove('hidden');
  }

  function showBankTransfer(bt) {
    var wrap = document.getElementById('bank-transfer');
    if (!wrap || !bt || !bt.account_number) return;
    var fields = {
      'bt-bank': bt.bank_name,
      'bt-account': bt.account_number,
      'bt-name': bt.account_name,
      'bt-ref': bt.reference,
      'bt-expires': bt.expires_at
    };
    Object.keys(fields).forEach(function (id) {
      var el = document.getElementById(id);
      if (!el) return;
      var value = fields[id] || '';
      if (el.textContent !== value) el.textContent = value;
      var row = el.parentElement;
      if (row) row.classList.toggle('hidden', value === '');
    });
    wrap.classList.remove('hidden');
    var spin = document.querySelector('.spinner');
    if (spin) spin.classList.add('hidden');
  }

  function showAuthStep(id) {
    ['auth-pin', 'auth-otp'].forEach(function (sid) {
      var el = document.getElementById(sid);
      if (el) el.classList.toggle('hidden', sid !== id);
    });
    var spin = document.querySelector('.spinner');
    if (spin) spin.classList.add('hidden');
  }

  function openAuthFrame(url) {
    var wrap = document.getElementById('auth-frame-wrap');
    var frame = document.getElementById('auth-frame');
    if (!wrap || !frame) return false;
    try {
      frame.src = url;
      wrap.classList.remove('hidden');
      var spin = document.querySelector('.spinner');
      if (spin) spin.classList.add('hidden');
      return true;
    } catch (e) {
      return false;
    }
  }

  // --- contact switch: email → card only; phone → card + mobile money ---
  var contactRadios = document.querySelectorAll('input[name="contact_id"]');
  var chips = document.querySelectorAll('.chip');
  var cardFields = document.getElementById('card-fields');
  var phoneField = document.getElementById('phone-field');
  var useSaved = document.getElementById('use-saved');

  function selectedContactKind() {
    for (var i = 0; i < contactRadios.length; i++) {
      if (contactRadios[i].checked) {
        return (contactRadios[i].getAttribute('data-kind') || '').toLowerCase();
      }
    }
    return '';
  }

  function selectedChip() {
    for (var i = 0; i < chips.length; i++) {
      var radio = chips[i].querySelector('input[type="radio"]');
      if (radio && radio.checked && chips[i].style.display !== 'none') return chips[i];
    }
    return null;
  }

  function filterMethodsForContact() {
    var kind = selectedContactKind();
    var firstVisible = null;
    var anyCheckedVisible = false;
    chips.forEach(function (chip) {
      var isCard = chip.getAttribute('data-card') === '1' ||
        chip.getAttribute('data-embed') === '1' ||
        chip.getAttribute('data-key') === 'card';
      // Email contact: card only. Phone (or unknown): all chips.
      var allow = kind !== 'email' || isCard;
      chip.style.display = allow ? '' : 'none';
      var radio = chip.querySelector('input[type="radio"]');
      if (!allow && radio) {
        radio.checked = false;
      }
      if (allow && radio) {
        if (!firstVisible) firstVisible = radio;
        if (radio.checked) anyCheckedVisible = true;
      }
    });
    if (!anyCheckedVisible && firstVisible) {
      firstVisible.checked = true;
    }
    syncMethodUI();
  }

  function syncMethodUI() {
    var chip = selectedChip();
    var embed = chip && chip.getAttribute('data-embed') === '1';
    var key = chip && chip.getAttribute('data-key');
    chips.forEach(function (c) { c.classList.remove('chip-selected'); });
    if (chip) chip.classList.add('chip-selected');
    if (cardFields) {
      var showCard = embed && !(useSaved && useSaved.checked);
      cardFields.classList.toggle('hidden', !showCard);
    }
    if (phoneField && key) {
      // Guest free-text phone only for MoMo-style methods (profile path has no free-text).
      phoneField.classList.toggle('hidden', embed || key === 'card');
    }
  }

  contactRadios.forEach(function (r) {
    r.addEventListener('change', filterMethodsForContact);
  });
  chips.forEach(function (chip) {
    var radio = chip.querySelector('input[type="radio"]');
    if (!radio) return;
    radio.addEventListener('change', syncMethodUI);
  });
  if (useSaved) {
    useSaved.addEventListener('change', syncMethodUI);
  }
  filterMethodsForContact();

  // --- card encryption on submit (AES-GCM, for providers that take encrypted card fields) ---
  var form = document.getElementById('pay-form');
  if (form) {
    form.addEventListener('submit', function (ev) {
      var chip = selectedChip();
      var embed = chip && chip.getAttribute('data-embed') === '1';
      if (!embed) return;
      if (useSaved && useSaved.checked) return; // token path — no PAN

      ev.preventDefault();
      var cryptoURL = form.getAttribute('data-crypto');
      if (!cryptoURL) {
        alert('Card encryption is not available. Please try again later.');
        return;
      }
      var pan = (document.getElementById('card-number') || {}).value || '';
      var exp = (document.getElementById('card-exp') || {}).value || '';
      var cvv = (document.getElementById('card-cvv') || {}).value || '';
      pan = pan.replace(/\s+/g, '');
      var parts = exp.split('/');
      var mm = (parts[0] || '').trim();
      var yy = (parts[1] || '').trim();
      if (yy.length === 4) yy = yy.slice(2);
      if (pan.length < 12 || mm.length !== 2 || yy.length !== 2 || cvv.length < 3) {
        alert('Please check your card details.');
        return;
      }
      var btn = document.getElementById('pay-btn');
      if (btn) { btn.disabled = true; btn.textContent = 'Securing…'; }

      fetch(cryptoURL)
        .then(function (r) { return r.json(); })
        .then(function (cfg) {
          if (!cfg.encryption_key) throw new Error('no key');
          return encryptCard(cfg.encryption_key, pan, mm, yy, cvv);
        })
        .then(function (enc) {
          document.getElementById('enc-pan').value = enc.encrypted_card_number;
          document.getElementById('enc-mm').value = enc.encrypted_expiry_month;
          document.getElementById('enc-yy').value = enc.encrypted_expiry_year;
          document.getElementById('enc-cvv').value = enc.encrypted_cvv;
          document.getElementById('enc-nonce').value = enc.nonce;
          // Clear cleartext before submit (defense in depth).
          document.querySelectorAll('[data-clear-card]').forEach(function (el) {
            el.value = '';
            el.removeAttribute('name');
          });
          form.submit();
        })
        .catch(function () {
          if (btn) { btn.disabled = false; btn.textContent = 'Pay'; }
          alert('Could not secure card details. Please try again.');
        });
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
    var keyBytes = b64ToBytes(keyB64);
    return crypto.subtle.importKey('raw', keyBytes, { name: 'AES-GCM' }, false, ['encrypt'])
      .then(function (key) {
        var iv = new TextEncoder().encode(nonce);
        return crypto.subtle.encrypt({ name: 'AES-GCM', iv: iv }, key, new TextEncoder().encode(plain));
      })
      .then(function (ct) { return bytesToB64(ct); });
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
    ]).then(function (parts) {
      return {
        encrypted_card_number: parts[0],
        encrypted_expiry_month: parts[1],
        encrypted_expiry_year: parts[2],
        encrypted_cvv: parts[3],
        nonce: nonce
      };
    });
  }
}());
