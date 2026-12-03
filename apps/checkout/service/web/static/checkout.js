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
          // A provider checkout that runs over this page (card provider JS).
          // Keep polling: the provider's signed webhook settles the payment.
          if (data.client_secret) {
            if (openProviderCheckout(data.provider, data.client_secret)) return;
            if (!data.redirect_url) showProviderUnavailable();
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

  // --- provider checkouts over this page ---
  // Each opens the provider's own checkout for the payment id the provider's
  // integration reported (client_secret); returns false when it cannot.
  var providerCheckouts = {
    paddle: openPaddleCheckout
  };
  var providerCheckoutOpened = '';

  function openProviderCheckout(provider, secret) {
    if (providerCheckoutOpened === secret) return true;
    var open = providerCheckouts[provider];
    if (!open || !open(secret)) return false;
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

  // Paddle (Paddle.js v2): opens the overlay checkout for transaction txn_….
  var paddleReady = false;
  function openPaddleCheckout(transactionId) {
    var token = body.dataset.paddleToken;
    if (!token || !/^txn_[a-z0-9]+$/i.test(transactionId)) return false;
    var settings = { displayMode: 'overlay', variant: 'one-page', allowLogout: false, theme: 'light' };
    loadScript('https://cdn.paddle.com/paddle/v2/paddle.js', function (err) {
      if (err || !window.Paddle) {
        showProviderUnavailable();
        return;
      }
      if (!paddleReady) {
        if (body.dataset.paddleEnv === 'sandbox') window.Paddle.Environment.set('sandbox');
        window.Paddle.Initialize({
          token: token,
          eventCallback: function (event) {
            if (!event) return;
            if (event.name === 'checkout.error') showProviderUnavailable();
            // Closed without paying: "Try again" reopens it (page reload).
            if (event.name === 'checkout.closed') showProviderClosed();
          }
        });
        paddleReady = true;
      }
      window.Paddle.Checkout.open({ transactionId: transactionId, settings: settings });
    });
    return true;
  }

  function showProviderClosed() {
    var spin = document.querySelector('.spinner');
    if (spin) spin.classList.add('hidden');
    var retry = document.querySelector('.retry-link');
    if (retry) retry.classList.add('btn-primary');
  }

  function showProviderUnavailable() {
    var el = document.getElementById('provider-unavailable');
    if (el) el.classList.remove('hidden');
    var spin = document.querySelector('.spinner');
    if (spin) spin.classList.add('hidden');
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
