// Copyright 2023-2026 Ant Investor Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package collection defines portable collection extras and concepts so
// product apps (checkout, billing, opportunities) stay provider-agnostic.
//
// Switching PSPs means changing the payment Route and the integration worker
// that understands these extras — not the checkout UI or session model.
package collection

// Portable prompt Extra keys used across checkout → payment → provider adapters.
// Providers must accept these names (map as needed inside the adapter only).
const (
	// Identity (reuse profile data; only ask when missing).
	ExtraCustomerEmail = "customer_email"
	ExtraCustomerName  = "customer_name"
	ExtraEmail         = "email"
	ExtraDisplayName   = "display_name"

	// Return URLs (our domain — never the PSP multipay homepage as the product return).
	ExtraSuccessURL  = "success_url"
	ExtraRedirectURL = "redirect_url"

	// Correlation.
	ExtraSessionRef     = "session_ref"
	ExtraInvoiceID      = "invoice_id"
	ExtraSubscriptionID = "subscription_id"
	ExtraTxRef          = "tx_ref"

	// Method selection (adapter maps to PSP-specific payment_method.type).
	ExtraPaymentMethodType = "payment_method_type"
	// ExtraChannelType selects the provider rail directly: "momo" or "bank".
	ExtraChannelType = "channel_type"
	// ExtraNetwork names the mobile money operator or bank (id, code or name).
	ExtraNetwork = "network"
	// ExtraCountry / ExtraCurrency override corridor detection from the MSISDN.
	ExtraCountry  = "country"
	ExtraCurrency = "currency"
	// ExtraReason is the regulatory payment reason (gift, bills, ... other).
	ExtraReason = "reason"

	// Customer KYC metadata (only what the product already holds; providers
	// that need full KYC read these and fall back to reduced KYC when absent).
	ExtraCustomerCountry            = "customer_country"
	ExtraCustomerAddress            = "customer_address"
	ExtraCustomerDOB                = "customer_dob" // mm/dd/yyyy
	ExtraCustomerIDType             = "customer_id_type"
	ExtraCustomerIDNumber           = "customer_id_number"
	ExtraCustomerAdditionalIDType   = "customer_additional_id_type"
	ExtraCustomerAdditionalIDNumber = "customer_additional_id_number"

	// Embedded card (AES-GCM ciphertext + nonce) — never clear PAN in extras long-term logs.
	// Each field is sealed with its own IV: ExtraCardNonce with the final
	// byte replaced by the field index (0 PAN, 1 month, 2 year, 3 CVV).
	ExtraEncryptedCardNumber  = "encrypted_card_number"
	ExtraEncryptedExpiryMonth = "encrypted_expiry_month"
	ExtraEncryptedExpiryYear  = "encrypted_expiry_year"
	ExtraEncryptedCVV         = "encrypted_cvv"
	ExtraCardNonce            = "card_nonce"
	ExtraNonce                = "nonce"

	// Tokenized instrument (subscriptions + Link-style returning payers).
	ExtraPaymentMethodID = "payment_method_id"
	ExtraCustomerID      = "customer_id"
	ExtraRecurring       = "recurring"

	// Authorization continuation (PIN / OTP / AVS, or the instrument
	// the provider's JS tokenized on our page).
	ExtraAction            = "action" // "authorize"
	ExtraAuthorizationType = "authorization_type"
	ExtraChargeID          = "charge_id"
	ExtraEncryptedPIN      = "encrypted_pin"
	ExtraPIN               = "pin"
	ExtraOTP               = "otp"

	// Status extras returned by adapters (checkout consumes these).
	ExtraCheckoutURL        = "checkout_url" // 3DS or legacy hosted
	ExtraAuthRedirectURL    = "auth_redirect_url"
	ExtraNextAction         = "next_action"
	ExtraNextActionType     = "next_action_type"
	ExtraPaymentInstruction = "payment_instruction"
	ExtraProvider           = "provider"
	ExtraAPIVersion         = "api_version"
	ExtraMode               = "mode"
	// ExtraPayerName is the payer's name as the provider itself reported it
	// on a collection status (never the name we submitted). It is a
	// name-consistency signal only: integrations neither log nor store it.
	// Set it with SetPayerName.
	ExtraPayerName = "payer_name"

	// Bank transfer instructions returned by adapters when the payer must
	// push money to an account (checkout renders these on the confirm page).
	ExtraBankName          = "bank_name"
	ExtraBankAccountNumber = "bank_account_number"
	ExtraBankAccountName   = "bank_account_name"
	ExtraPaymentReference  = "payment_reference"
	ExtraPaymentExpiresAt  = "payment_expires_at" // RFC3339
)

// Payment method types understood by adapters (ExtraPaymentMethodType).
const (
	PaymentMethodTypeCard         = "card"
	PaymentMethodTypeMobileMoney  = "mobile_money"
	PaymentMethodTypeBankTransfer = "bank_transfer"
)

// ActionAuthorize is the portable action value for charge authorization prompts.
const ActionAuthorize = "authorize"

// AuthorizationTypePaymentMethod is the authorization step of a provider
// whose JS collects the instrument on our page: it carries the token the
// provider issued (ExtraPaymentMethodID) and, when the payer agreed to card
// on file for later charges, ExtraRecurring "true".
const AuthorizationTypePaymentMethod = "payment_method"

// NextAction types (normalized across providers).
const (
	NextActionRedirectURL  = "redirect_url"
	NextActionRequiresPIN  = "requires_pin"
	NextActionRequiresOTP  = "requires_otp"
	NextActionRequiresAVS  = "requires_additional_fields"
	NextActionBankTransfer = "requires_bank_transfer"
)

// DefaultCardRoute is the payment service route name for card collection.
// Override per tenant/partition via checkout method registry Route field.
const DefaultCardRoute = "dodo"

// Product and provider-session extras.
const (
	// ExtraProductID names the provider catalog product to charge (Dodo
	// products). Billing sets it from the plan.
	ExtraProductID = "product_id"
	// ExtraCancelURL is where a hosted page sends the payer on cancel.
	ExtraCancelURL = "cancel_url"
	// ExtraClientSecret is returned by adapters whose instrument is collected
	// by provider JS on our page.
	ExtraClientSecret = "client_secret"
	// ExtraClientOptions goes with ExtraClientSecret: a JSON object of the
	// public settings the provider JS needs on our page (environment,
	// account, amount in minor units, …). Never anything secret.
	ExtraClientOptions = "client_options"
	// ExtraCustomerExternalID is our stable payer id passed to the provider
	// so provider customers map back to profiles.
	ExtraCustomerExternalID = "customer_external_id"
	// ExtraExternalSubscriptionID is the provider's subscription id.
	ExtraExternalSubscriptionID = "external_subscription_id"
	// ExtraOrderRef is the merchant order / invoice reference on a session.
	ExtraOrderRef = "order_ref"
	// ExtraCollectionSource names the product that opened the collection.
	ExtraCollectionSource = "collection_source"
)

// Refund extras. A status update on a settled (successful) prompt that
// carries ExtraRefundID reports money the provider returned to the payer: a
// refund or a chargeback. The payment service posts the reversal of that
// prompt's receipt to the ledger, once per refund id.
const (
	// ExtraRefundID is the provider's id for the money returned (its
	// refund or adjustment id); it keys the ledger reversal, so a replay posts nothing.
	ExtraRefundID = "refund_id"
	// ExtraRefundAmount is the amount returned, a major-units decimal.
	ExtraRefundAmount = "refund_amount"
	// ExtraRefundCurrency is the ISO 4217 currency of ExtraRefundAmount.
	ExtraRefundCurrency = "refund_currency"
	// ExtraRefundReason is RefundReasonRefund or RefundReasonChargeback.
	ExtraRefundReason = "refund_reason"

	RefundReasonRefund     = "refund"
	RefundReasonChargeback = "chargeback"
	// RefundReasonReversal: the provider reversed money it had reported
	// collected (a failed or cancelled settlement, a reversed transaction).
	RefundReasonReversal = "reversal"
)

// ExtraFundsCollected, set to "false" on a successful prompt status, says the
// prompt succeeded without moving money (a free trial started, a card saved
// or verified). The prompt settles, but nothing is posted to the ledger.
// Absent, a successful prompt collected its amount.
const ExtraFundsCollected = "funds_collected"

// ExtraSupersededByPrompt, on a successful prompt status, names the prompt
// whose payment collected the money: the prompt was shown the same checkout
// (one charge, several attempts). It settles without a payment of its own,
// so the charge is received, routed and reported once.
const ExtraSupersededByPrompt = "superseded_by_prompt"

// SessionDuplicateOf, in a completed checkout session's public metadata,
// names the session whose payment settled the same purchase first. The
// session's own payment, if it collected any, was a duplicate that checkout
// refunds itself (or leaves to support): billing never receipts it.
const SessionDuplicateOf = "checkout_duplicate_of"

// ExtraChargeHeld, on a failed prompt status, says the provider charged the
// payer but the charge is not kept (a duplicate subscription, or a billing
// subscription that had already ended): it is refunded, never received.
// The value is the reason (duplicate, ended).
const ExtraChargeHeld = "charge_held"

// Fee extras. A successful prompt or payout status carrying ExtraFeeAmount
// reports a fee the provider took from money it holds for the partition
// (only fees the partition bears: never one the payer paid on top). The
// payment service posts it to the ledger once per payment and fee id: DR
// fees, CR the provider's clearing account. The receipt stays gross.
const (
	// ExtraFeeAmount is the fee, a positive major-units decimal.
	ExtraFeeAmount = "fee_amount"
	// ExtraFeeCurrency is the ISO 4217 currency of ExtraFeeAmount.
	ExtraFeeCurrency = "fee_currency"
	// ExtraFeeID is the provider's id for the fee. Absent, the fee is the
	// payment's own ("collection" on a prompt, "payout" on a payout); any
	// second fee on one payment needs its own id.
	ExtraFeeID = "fee_id"

	// EntityTypeFee is the status entity type the payment service records a
	// fee under when it is reported after its payment's success, so the
	// success's own status is left unchanged. Integrations never send it.
	EntityTypeFee = "fee"
	// ExtraFeeOf, on a fee status, is the entity type the fee is on
	// (prompt or payment).
	ExtraFeeOf = "fee_of"
)

// Settlement status. A status update with entity type EntityTypeSettlement
// reports money a provider moved from its balance into our bank account;
// its id is the provider's settlement id and it is recorded in the
// caller's tenancy. SUCCESSFUL posts DR bank (amount − fee), DR fees (fee)
// / CR the provider's clearing account (amount), once per provider and id.
const (
	EntityTypeSettlement = "settlement"
	// ExtraSettlementAmount is everything that left the provider balance,
	// fee included: a positive major-units decimal.
	ExtraSettlementAmount = "settlement_amount"
	// ExtraSettlementCurrency is the ISO 4217 currency of the settlement.
	ExtraSettlementCurrency = "settlement_currency"
	// ExtraSettlementFee is the provider's fee for the transfer, optional.
	ExtraSettlementFee = "settlement_fee"
	// ExtraSettledAt is when the money left the provider (RFC 3339);
	// absent, the status time.
	ExtraSettledAt = "settled_at"
	// ExtraSettlementReference is the bank or transfer reference, optional.
	ExtraSettlementReference = "settlement_reference"
)

// Refund summary extras. The payment service's Status of a settled prompt
// that has been refunded adds the running total of every refund reported
// for it, whichever provider reported them, so products can act on refunds
// without knowing the provider (end an entitlement on a full refund).
const (
	// ExtraRefundState is RefundStatePartial or RefundStateFull; absent when
	// nothing was refunded.
	ExtraRefundState = "refund_state"
	// ExtraRefundedAmount is the total refunded so far, a major-units decimal
	// in the prompt's currency (ExtraRefundCurrency).
	ExtraRefundedAmount = "refunded_amount"
	// ExtraRefunds lists each refund counted in the summary, once per
	// refund id: a list of objects with ExtraRefundID, ExtraRefundAmount,
	// ExtraRefundCurrency and ExtraRefundReason. Products that document
	// refunds (billing's credit notes) key them on the refund id.
	ExtraRefunds = "refunds"

	// RefundStatePartial: part of the payment was returned.
	RefundStatePartial = "partial"
	// RefundStateFull: the whole payment was returned, or charged back.
	RefundStateFull = "full"
)

// Prompt amount extras. The payment service's Status of a prompt carries
// the amount the prompt asked for, so a product settling a variable-amount
// checkout session receipts what the payment took, not what the session
// shows now (a retry at another amount overwrites the session's amount).
const (
	// ExtraRecordTenantID and ExtraRecordPartitionID are the tenant and
	// partition owning the prompt or payment a status was asked for. The
	// payment service sets them from the record itself on every answer;
	// whatever a status was stored with under these keys is ignored.
	ExtraRecordTenantID    = "record_tenant_id"
	ExtraRecordPartitionID = "record_partition_id"
	// ExtraPromptAmount is the prompt's amount, a major-units decimal.
	ExtraPromptAmount = "prompt_amount"
	// ExtraPromptCurrency is the prompt's ISO 4217 currency.
	ExtraPromptCurrency = "prompt_currency"
)

// Item extras: what the payer is buying, for hosted pages that show a line
// item (checkout sets them from the session name and description).
const (
	ExtraItemName        = "item_name"
	ExtraItemDescription = "item_description"
)
