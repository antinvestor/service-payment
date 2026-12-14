(function () {
  'use strict';

  var body = document.body;

  // =========================================================================
  // Confirm page: live status polling
  // =========================================================================

  var pollURL = body && body.dataset.poll;
  var returnURL = body && body.dataset.return;

  if (pollURL) {
    startPolling();
  }

  function startPolling() {
    var timer = null;
    var authTimer = null;
    var stopped = false;
    var inFlight = false;

    function stop() {
      stopped = true;
      if (timer) { clearInterval(timer); timer = null; }
      if (authTimer) { clearInterval(authTimer); authTimer = null; }
    }

    function pollOnce() {
      if (stopped || inFlight) return;
      inFlight = true;
      fetch(pollURL, { cache: 'no-store', headers: { Accept: 'application/json' } })
        .then(function (res) { return res.json(); })
        .then(function (data) {
          inFlight = false;
          if (stopped) return;
          // Terminal status always wins — never chase a redirect after completion.
          if (data.status === 'completed' || data.status === 'failed') {
            stop();
            finish(data);
            return;
          }
          updateRetry(data);
          showInstruction(data.payment_instruction);
          showBankTransfer(data.bank_transfer);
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
            stop();
            if (!openAuthFrame(data.redirect_url)) {
              window.location = data.redirect_url;
              return;
            }
            // Keep a soft poll so we leave the frame when the charge completes.
            authTimer = setInterval(function () {
              fetch(pollURL, { cache: 'no-store', headers: { Accept: 'application/json' } })
                .then(function (r) { return r.json(); })
                .then(function (d) {
                  if (d.status === 'completed' || d.status === 'failed') {
                    clearInterval(authTimer);
                    finish(d);
                  }
                })
                .catch(function () {});
            }, 2500);
          }
        })
        .catch(function () {
          // Network error — keep polling.
          inFlight = false;
        });
    }

    // Immediate first poll: no 2s dead time before the user sees progress.
    pollOnce();
    timer = setInterval(pollOnce, 2000);
  }

  function finish(data) {
    if (data.status === 'completed') {
      if (returnURL) {
        location.href = returnURL;
      } else {
        var dest = location.href;
        var sep = dest.indexOf('?') >= 0 ? '&' : '?';
        var session = body.dataset.session || '';
        location.href = dest + sep + 'status=completed' +
          (session ? '&session=' + encodeURIComponent(session) : '');
      }
    } else {
      location.reload();
    }
  }

  // Ignore redirects back to this checkout host (providers echo success_url).
  function isExternalAuthRedirect(url) {
    if (!url) return false;
    try {
      var u = new URL(url, window.location.href);
      if (u.protocol !== 'http:' && u.protocol !== 'https:') return false;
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

  // =========================================================================
  // Confirm page: retry countdown
  // =========================================================================

  var retryTimer = document.getElementById('retry-timer');
  var retryLink = document.getElementById('retry-link');
  var retryCount = document.getElementById('retry-count');
  var secondsLeft = retryTimer ? parseInt(retryTimer.getAttribute('data-seconds'), 10) : 0;
  if (isNaN(secondsLeft)) secondsLeft = 0;

  function formatSeconds(total) {
    var m = Math.floor(total / 60);
    var s = total % 60;
    return m + ':' + (s < 10 ? '0' : '') + s;
  }

  function renderCountdown() {
    if (!retryTimer) return;
    if (secondsLeft <= 0) {
      retryTimer.classList.add('hidden');
      if (retryLink) retryLink.classList.remove('hidden');
      return;
    }
    retryTimer.classList.remove('hidden');
    if (retryLink) retryLink.classList.add('hidden');
    if (retryCount) retryCount.textContent = formatSeconds(secondsLeft);
  }

  function updateRetry(data) {
    if (typeof data.prompt_seconds_left === 'number') {
      secondsLeft = data.prompt_seconds_left;
      renderCountdown();
    }
    if (data.retry_allowed && retryLink) {
      if (retryTimer) retryTimer.classList.add('hidden');
      retryLink.classList.remove('hidden');
    }
  }

  if (retryTimer) {
    renderCountdown();
    setInterval(function () {
      if (secondsLeft > 0) {
        secondsLeft--;
        renderCountdown();
      }
    }, 1000);
  }

  // =========================================================================
  // Pay page
  // =========================================================================

  var form = document.getElementById('pay-form');
  if (!form) return;

  var chips = toArray(document.querySelectorAll('.chip'));
  var contactRadios = toArray(document.querySelectorAll('input[name="contact_id"]'));
  var cardFields = document.getElementById('card-fields');
  var phoneField = document.getElementById('phone-field');
  var savedRow = document.getElementById('saved-card-row');
  var useSaved = document.getElementById('use-saved');
  var payBtn = document.getElementById('pay-btn');
  var payLabel = payBtn ? payBtn.querySelector('.btn-label') : null;
  var paySpinner = payBtn ? payBtn.querySelector('.btn-spinner') : null;
  var formError = document.getElementById('form-error');
  var payInitiallyDisabled = payBtn ? payBtn.disabled : false;
  var busy = false;

  var cardNumber = document.getElementById('card-number');
  var cardExp = document.getElementById('card-exp');
  var cardCvv = document.getElementById('card-cvv');

  function toArray(list) {
    return Array.prototype.slice.call(list || []);
  }

  function digitsOnly(value) {
    return (value || '').replace(/\D+/g, '');
  }

  function msg(key) {
    return form.getAttribute('data-msg-' + key) || '';
  }

  // --- selection -----------------------------------------------------------

  function selectedChip() {
    for (var i = 0; i < chips.length; i++) {
      var radio = chips[i].querySelector('input[type="radio"]');
      if (radio && radio.checked && chips[i].style.display !== 'none') return chips[i];
    }
    return null;
  }

  function selectedContactKind() {
    for (var i = 0; i < contactRadios.length; i++) {
      if (contactRadios[i].checked) {
        return (contactRadios[i].getAttribute('data-kind') || '').toLowerCase();
      }
    }
    // Single contact: no radio list, the kind comes from the server.
    return (form.getAttribute('data-contact-kind') || '').toLowerCase();
  }

  function filterMethodsForContact() {
    var kind = selectedContactKind();
    var firstVisible = null;
    var anyCheckedVisible = false;
    var anyVisible = false;
    chips.forEach(function (chip) {
      var isCard = chip.getAttribute('data-card') === '1' ||
        chip.getAttribute('data-embed') === '1' ||
        chip.getAttribute('data-key') === 'card';
      // Email contact: card only. Phone (or unknown): all chips.
      var allow = kind !== 'email' || isCard;
      chip.style.display = allow ? '' : 'none';
      var radio = chip.querySelector('input[type="radio"]');
      if (!allow && radio) radio.checked = false;
      if (allow) anyVisible = true;
      if (allow && radio) {
        if (!firstVisible) firstVisible = radio;
        if (radio.checked) anyCheckedVisible = true;
      }
    });
    if (!anyCheckedVisible && firstVisible) firstVisible.checked = true;
    var methodEmpty = document.getElementById('method-empty');
    if (methodEmpty) methodEmpty.classList.toggle('hidden', anyVisible || chips.length === 0);
    syncMethodUI();
  }

  function syncMethodUI() {
    var chip = selectedChip();
    var embed = chip && chip.getAttribute('data-embed') === '1';
    var card = chip && chip.getAttribute('data-card') === '1';
    var usingSaved = useSaved && useSaved.checked;

    chips.forEach(function (c) { c.classList.toggle('chip-selected', c === chip); });

    if (cardFields) {
      cardFields.classList.toggle('hidden', !(embed && !usingSaved));
    }
    if (savedRow) {
      savedRow.classList.toggle('hidden', !card);
    }
    if (phoneField) {
      var kind = chip && chip.getAttribute('data-kind');
      phoneField.classList.toggle('hidden', !chip || card || kind === 'bank_transfer');
    }
    if (!(embed && !usingSaved)) clearEncryptedFields();
    updateButtonLabel(chip);
    if (payBtn && !busy) payBtn.disabled = payInitiallyDisabled || !chip;
  }

  function updateButtonLabel(chip) {
    if (!payLabel || !chip) return;
    var suffix = form.getAttribute('data-amount-suffix') || '';
    var label;
    if (chip.getAttribute('data-card') === '1') {
      label = useSaved && useSaved.checked
        ? form.getAttribute('data-label-saved')
        : form.getAttribute('data-label-pay');
      label += suffix;
    } else if (chip.getAttribute('data-kind') === 'bank_transfer') {
      label = form.getAttribute('data-label-bank');
    } else {
      label = form.getAttribute('data-label-send');
    }
    payLabel.textContent = label;
  }

  contactRadios.forEach(function (radio) {
    radio.addEventListener('change', filterMethodsForContact);
  });
  chips.forEach(function (chip) {
    var radio = chip.querySelector('input[type="radio"]');
    if (radio) radio.addEventListener('change', syncMethodUI);
  });
  if (useSaved) useSaved.addEventListener('change', syncMethodUI);

  // Contact switcher: one line by default, full list on demand.
  var contactChange = document.getElementById('contact-change');
  var contactList = document.getElementById('contact-list');
  if (contactChange && contactList) {
    contactChange.addEventListener('click', function () {
      var expanded = contactChange.getAttribute('aria-expanded') === 'true';
      contactChange.setAttribute('aria-expanded', expanded ? 'false' : 'true');
      contactList.classList.toggle('hidden', expanded);
    });
  }

  // --- formatting ----------------------------------------------------------

  // Keep the caret on the same digit while inserting separators.
  function reformat(input, formatter) {
    var start = input.selectionStart || 0;
    var digitsBefore = digitsOnly(input.value.slice(0, start)).length;
    var formatted = formatter(input.value);
    input.value = formatted;
    var pos = 0;
    var seen = 0;
    while (pos < formatted.length && seen < digitsBefore) {
      if (/\d/.test(formatted.charAt(pos))) seen++;
      pos++;
    }
    while (pos < formatted.length && /[\s\/]/.test(formatted.charAt(pos))) pos++;
    try { input.setSelectionRange(pos, pos); } catch (e) { /* not supported */ }
  }

  function cardBrand(number) {
    if (/^4/.test(number)) return 'visa';
    if (/^(5[1-5]|2[2-7])/.test(number)) return 'mastercard';
    if (/^3[47]/.test(number)) return 'amex';
    if (/^6(?:011|5)/.test(number)) return 'discover';
    return 'generic';
  }

  function formatPan(value) {
    var digits = digitsOnly(value);
    var brand = cardBrand(digits);
    digits = digits.slice(0, brand === 'amex' ? 15 : 19);
    if (brand === 'amex') {
      return [digits.slice(0, 4), digits.slice(4, 10), digits.slice(10, 15)]
        .filter(Boolean).join(' ');
    }
    return digits.replace(/(.{4})/g, '$1 ').trim();
  }

  function formatExpiry(value) {
    var digits = digitsOnly(value).slice(0, 4);
    if (digits.length === 1 && parseInt(digits, 10) > 1) digits = '0' + digits;
    if (digits.length >= 3) return digits.slice(0, 2) + '/' + digits.slice(2);
    return digits;
  }

  function expectedCvv(brand) {
    return brand === 'amex' ? 4 : 3;
  }

  function luhn(digits) {
    var sum = 0;
    var alt = false;
    for (var i = digits.length - 1; i >= 0; i--) {
      var n = parseInt(digits.charAt(i), 10);
      if (alt) { n *= 2; if (n > 9) n -= 9; }
      sum += n;
      alt = !alt;
    }
    return digits.length > 0 && sum % 10 === 0;
  }

  function validPan(value) {
    var digits = digitsOnly(value);
    var brand = cardBrand(digits);
    var min = brand === 'amex' ? 15 : 12;
    var max = brand === 'amex' ? 15 : 19;
    return digits.length >= min && digits.length <= max && luhn(digits);
  }

  function validExpiry(value) {
    var m = /^(\d{2})\/(\d{2})$/.exec(value);
    if (!m) return false;
    var month = parseInt(m[1], 10);
    var year = 2000 + parseInt(m[2], 10);
    if (month < 1 || month > 12) return false;
    // Valid through the end of the expiry month.
    return new Date(year, month, 1) > new Date();
  }

  function setFieldError(id, message) {
    var input = document.getElementById(id);
    var error = document.getElementById(id + '-error');
    if (error) error.textContent = message || '';
    if (input) {
      if (message) input.setAttribute('aria-invalid', 'true');
      else input.removeAttribute('aria-invalid');
    }
  }

  function clearErrors() {
    ['card-number', 'card-exp', 'card-cvv', 'phone', 'amount'].forEach(function (id) {
      setFieldError(id, '');
    });
    if (formError) {
      formError.textContent = '';
      formError.classList.add('hidden');
    }
  }

  function showFormError(message) {
    if (!formError) return;
    formError.textContent = message;
    formError.classList.remove('hidden');
  }

  var cardBrandEl = document.getElementById('card-brand');

  function brandLabel(brand) {
    if (brand === 'generic') return '';
    return brand.charAt(0).toUpperCase() + brand.slice(1);
  }

  if (cardNumber) {
    cardNumber.addEventListener('input', function () {
      reformat(cardNumber, formatPan);
      setFieldError('card-number', '');
      var brand = cardBrand(digitsOnly(cardNumber.value));
      if (cardBrandEl) cardBrandEl.textContent = brandLabel(brand);
      if (cardCvv) cardCvv.maxLength = expectedCvv(brand);
    });
  }
  if (cardExp) {
    cardExp.addEventListener('input', function (ev) {
      reformat(cardExp, formatExpiry);
      setFieldError('card-exp', '');
      // Move to CVV once the expiry is complete (not while deleting).
      if (cardExp.value.length === 5 && cardCvv &&
          (!ev.inputType || ev.inputType.indexOf('delete') !== 0)) {
        cardCvv.focus();
      }
    });
  }
  if (cardCvv) {
    cardCvv.addEventListener('input', function () {
      cardCvv.value = digitsOnly(cardCvv.value).slice(0, 4);
      setFieldError('card-cvv', '');
    });
  }
  var phoneInput = document.getElementById('phone');
  if (phoneInput) {
    phoneInput.addEventListener('input', function () {
      setFieldError('phone', '');
    });
  }
  var amountInput = document.getElementById('amount');
  if (amountInput) {
    amountInput.addEventListener('input', function () {
      var pos = amountInput.selectionStart;
      if (amountInput.value.indexOf(',') >= 0) {
        amountInput.value = amountInput.value.replace(',', '.');
        try { amountInput.setSelectionRange(pos, pos); } catch (e) { /* ignore */ }
      }
      setFieldError('amount', '');
    });
  }

  // --- validation ----------------------------------------------------------

  function validateForm() {
    clearErrors();
    var chip = selectedChip();
    if (!chip) {
      showFormError(msg('generic'));
      return false;
    }
    var ok = true;
    var card = chip.getAttribute('data-card') === '1';
    var embed = chip.getAttribute('data-embed') === '1';
    var usingSaved = useSaved && useSaved.checked;

    if (card && embed && !usingSaved) {
      if (!validPan(cardNumber ? cardNumber.value : '')) {
        setFieldError('card-number', msg('card-number'));
        ok = false;
      }
      if (!validExpiry(cardExp ? cardExp.value : '')) {
        setFieldError('card-exp', msg('card-expiry'));
        ok = false;
      }
      var brand = cardBrand(digitsOnly(cardNumber ? cardNumber.value : ''));
      if (digitsOnly(cardCvv ? cardCvv.value : '').length < expectedCvv(brand)) {
        setFieldError('card-cvv', msg('card-cvv'));
        ok = false;
      }
    }

    if (phoneField && !phoneField.classList.contains('hidden') && phoneInput) {
      var phoneDigits = digitsOnly(phoneInput.value).length;
      if (phoneDigits < 8 || phoneDigits > 15) {
        setFieldError('phone', msg('phone'));
        ok = false;
      }
    }

    if (amountInput) {
      var amount = amountInput.value.trim();
      if (!/^\d+([.]\d{1,2})?$/.test(amount) || parseFloat(amount) <= 0) {
        setFieldError('amount', msg('amount'));
        ok = false;
      }
    }
    return ok;
  }

  // --- encrypted card ------------------------------------------------------

  function clearEncryptedFields() {
    ['enc-pan', 'enc-mm', 'enc-yy', 'enc-cvv', 'enc-nonce'].forEach(function (id) {
      var el = document.getElementById(id);
      if (el) el.value = '';
    });
  }

  function cryptoKey() {
    var embedded = form.getAttribute('data-crypto-key');
    if (embedded) return Promise.resolve(embedded);
    var cryptoURL = form.getAttribute('data-crypto');
    if (!cryptoURL) return Promise.reject(new Error('no crypto url'));
    return fetch(cryptoURL, { cache: 'no-store', headers: { Accept: 'application/json' } })
      .then(function (res) { return res.json(); })
      .then(function (cfg) {
        if (!cfg.encryption_key) throw new Error('no key');
        return cfg.encryption_key;
      });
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

  function encryptCardFields() {
    var pan = digitsOnly(cardNumber ? cardNumber.value : '');
    var exp = cardExp ? cardExp.value : '';
    var cvv = cardCvv ? cardCvv.value : '';
    var parts = exp.split('/');
    var mm = (parts[0] || '').trim();
    var yy = (parts[1] || '').trim();
    var nonce = generateNonce(12);
    return cryptoKey().then(function (key) {
      return Promise.all([
        encryptAESGCM(pan, key, fieldIV(nonce, 0)),
        encryptAESGCM(mm, key, fieldIV(nonce, 1)),
        encryptAESGCM(yy, key, fieldIV(nonce, 2)),
        encryptAESGCM(cvv, key, fieldIV(nonce, 3))
      ]).then(function (enc) {
        document.getElementById('enc-pan').value = enc[0];
        document.getElementById('enc-mm').value = enc[1];
        document.getElementById('enc-yy').value = enc[2];
        document.getElementById('enc-cvv').value = enc[3];
        document.getElementById('enc-nonce').value = nonce;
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

  // --- submit --------------------------------------------------------------

  function setBusy(on, labelKey) {
    busy = on;
    if (payBtn) {
      payBtn.disabled = on ? true : (payInitiallyDisabled || !selectedChip());
      payBtn.setAttribute('data-busy', on ? 'true' : 'false');
    }
    if (paySpinner) paySpinner.classList.toggle('hidden', !on);
    if (payLabel) {
      if (on) {
        payLabel.textContent = form.getAttribute('data-label-' + (labelKey || 'processing')) || '';
      } else {
        updateButtonLabel(selectedChip());
      }
    }
  }

  function submitPayload() {
    var fd = new FormData(form);
    fetch(form.action, {
      method: 'POST',
      body: fd,
      credentials: 'same-origin',
      headers: { Accept: 'application/json', 'X-Requested-With': 'fetch' }
    })
      .then(function (res) {
        return res.json().catch(function () { return {}; }).then(function (data) {
          return { httpOk: res.ok, data: data };
        });
      })
      .then(function (result) {
        var data = result.data || {};
        if (data.redirect) {
          window.location.href = data.redirect;
          return;
        }
        if (result.httpOk && data.ok) {
          window.location.href = data.redirect || window.location.href;
          return;
        }
        setBusy(false);
        var fieldMap = {
          card: 'card-number',
          phone: 'phone',
          amount: 'amount'
        };
        if (data.field && fieldMap[data.field]) setFieldError(fieldMap[data.field], data.message);
        showFormError(data.message || msg('generic'));
      })
      .catch(function () {
        setBusy(false);
        showFormError(msg('network'));
      });
  }

  form.addEventListener('submit', function (ev) {
    ev.preventDefault();
    if (busy) return;
    if (!validateForm()) return;

    var chip = selectedChip();
    var embed = chip && chip.getAttribute('data-embed') === '1';
    var usingSaved = useSaved && useSaved.checked;

    if (embed && !usingSaved) {
      setBusy(true, 'securing');
      encryptCardFields()
        .then(function () { submitPayload(); })
        .catch(function () {
          setBusy(false);
          showFormError(msg('card-key'));
        });
      return;
    }
    setBusy(true, 'processing');
    submitPayload();
  });

  // Initial state: exactly one chip selected, saved-card row only on card rails.
  filterMethodsForContact();
}());
