/*
 * Paysafe adapter for the hosted checkout (Paysafe.js hosted fields,
 * https://developer.paysafe.com/en/paysafe-js/). Everything Paysafe-specific
 * on the page lives here; the core (checkout.js) only knows the generic
 * session contract: provider + client_secret + client_options.
 *
 * client_secret is Paysafe's single-use token key (public by design);
 * tokenize runs 3-D Secure and returns a payment handle token that the
 * integration charges after the authorize step.
 *
 * CSP: script-src https://hosted.paysafe.com; frame-src / connect-src
 * Paysafe hosts (handlers/security.go providerCSP).
 */
(function () {
  'use strict';

  var PAYSAFE_JS = 'https://hosted.paysafe.com/js/v1/latest/paysafe.min.js';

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
  function threeDs(saving) {
    var opts = {
      merchantUrl: window.location.origin + window.location.pathname,
      deviceChannel: 'BROWSER',
      messageCategory: 'PAYMENT',
      authenticationPurpose: 'PAYMENT_TRANSACTION',
      transactionIntent: 'GOODS_OR_SERVICE_PURCHASE',
      useThreeDSecureVersion2: true
    };
    if (saving) opts.requestorChallengePreference = 'CHALLENGE_MANDATED';
    return opts;
  }

  function mount(ctx) {
    var opts = ctx.options;
    if (!ctx.form || !opts.currencyCode || !(opts.amount > 0) || !opts.merchantRefNum) return false;
    var attempt = 0;
    if (ctx.holder && opts.holderName && !ctx.holder.value) ctx.holder.value = opts.holderName;
    if (ctx.saveRow) ctx.saveRow.classList.toggle('hidden', !opts.saveCard);
    if (ctx.consent && !opts.saveCard) { ctx.consent.checked = false; ctx.consent.disabled = true; }

    return ctx.loadScript(PAYSAFE_JS).then(function () {
      if (!window.paysafe || !window.paysafe.fields) throw new Error('paysafe.js unavailable');
      var inputStyle = { 'font-size': '16px', 'color': ctx.theme.ink || '#10160f' };
      if (ctx.theme.font) inputStyle['font-family'] = ctx.theme.font;
      var setup = {
        currencyCode: opts.currencyCode,
        environment: opts.environment === 'LIVE' ? 'LIVE' : 'TEST',
        fields: {
          cardNumber: { selector: '#pc-card-number', placeholder: '•••• •••• •••• ••••', separator: ' ' },
          expiryDate: { selector: '#pc-expiry', placeholder: 'MM / YY' },
          cvv: { selector: '#pc-cvv', placeholder: '•••', optional: false }
        },
        style: { input: inputStyle }
      };
      if (opts.accountId) setup.accounts = { default: Number(opts.accountId) };
      return window.paysafe.fields.setup(ctx.secret, setup);
    }).then(function (instance) {
      return instance.show().then(function (methods) {
        if (!methods || !methods.card || methods.card.error) throw new Error('card unavailable');
        ctx.ready();
        ctx.form.addEventListener('submit', function (ev) {
          ev.preventDefault();
          if (ctx.submit && ctx.submit.disabled) return;
          ctx.setBusy(true);
          ctx.clearError();
          attempt++;
          var name = ctx.holder ? ctx.holder.value.trim() : '';
          // Read at submit: the payer may tick or untick it until then.
          var saving = !!(opts.saveCard && ctx.consent && ctx.consent.checked);
          var tokenizeOpts = {
            amount: opts.amount,
            transactionType: 'PAYMENT',
            paymentType: 'CARD',
            // One handle per attempt; the payment's merchantRefNum is the prompt.
            merchantRefNum: opts.merchantRefNum + '-' + attempt + '-' + Date.now(),
            customerDetails: { holderName: name || opts.holderName || '' }
          };
          if (opts.accountId) tokenizeOpts.accountId = Number(opts.accountId);
          if (opts.threeDs) tokenizeOpts.threeDs = threeDs(saving);
          instance.tokenize(tokenizeOpts).then(function (result) {
            return ctx.submitToken(result.token);
          }).catch(function (err) {
            ctx.setBusy(false);
            ctx.showError(err && err.displayMessage);
          });
        });
        return true;
      });
    });
  }

  if (window.StawiCheckout) window.StawiCheckout.register('paysafe', mount);
}());
