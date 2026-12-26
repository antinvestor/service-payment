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

package business

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/observability"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1/checkoutv1connect"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
)

// ErrCheckoutNotCompleted is returned when a checkout session has not yet
// reached the SESSION_STATUS_COMPLETED state.
var ErrCheckoutNotCompleted = errors.New("checkout session is not completed")

// ErrCheckoutDuplicatePayment is returned when a checkout session's payment
// was a duplicate of another session's payment of the same purchase
// (collection.SessionDuplicateOf): checkout owns its refund, so it is never
// receipted.
var ErrCheckoutDuplicatePayment = errors.New("checkout session paid a purchase another session already paid")

// duplicateOf is the session that settled sess's purchase first, when
// sess's payment was a duplicate.
func duplicateOf(sess *checkoutv1.CheckoutSession) string {
	return strings.TrimSpace(sess.GetMetadata()[collection.SessionDuplicateOf])
}

// InvoiceCheckout carries the result of a successfully created checkout
// session for an invoice.
type InvoiceCheckout struct {
	SessionRef string
	PageURL    string
	// AmountMin / AmountMax are a plan session's bounds (empty otherwise).
	AmountMin string
	AmountMax string
	// ProgressKey fingerprints a plan session's plan card (empty otherwise).
	ProgressKey string
}

// CheckoutOptions customises CreateInvoiceCheckout.
type CheckoutOptions struct {
	// ReturnURL overrides the integration-level default return URL when non-empty.
	ReturnURL string
	// Source is stored in session metadata (e.g. invoice | subscription).
	Source string
	// PayerDisplayName is used for checkout prefill when the invoice has a profile.
	PayerDisplayName string
	// Methods restricts payment method keys shown on the hosted page (empty = all).
	Methods []string
	// Layaway opens a plan invoice's session in plan mode: the bounded
	// instalment amount and the plan card. Off by default, so a plan invoice
	// can also be paid as an ordinary invoice.
	Layaway bool
	// PublicBaseURL is the externally visible origin and optional path prefix
	// the product wants the payer sent to (e.g. https://stawicv.com/pay).
	// Empty uses the checkout deployment's default.
	PublicBaseURL string
}

// CheckoutIntegration creates hosted checkout sessions for issued invoices
// and settles invoices from verified completed sessions.
// SubscriptionCheckoutInput opens hosted checkout for a provider-managed
// subscription: the provider charges its product, billing only needs the
// session to learn that the payer finished.
type SubscriptionCheckoutInput struct {
	Subscription *models.Subscription
	Plan         *models.Plan
	Provider     string
	ProductID    string
	Amount       *commonv1.Money
	Options      CheckoutOptions
}

// CheckoutSessionState is what billing reads back from a checkout session.
type CheckoutSessionState struct {
	Ref       string
	Completed bool
	// Status is the checkout session status name (pending, processing,
	// completed, failed, expired).
	Status   string
	PageURL  string
	OrderRef string
	Metadata map[string]string
	// PaidMethod / PaidRoute are the method key and payment route the
	// completed payment went through (empty until a payment is made).
	PaidMethod string
	PaidRoute  string
	// PaidMethodType is the instrument class the payment used (card,
	// mobile_money, …); PaidContactID the payer's phone contact id it was
	// paid from (mobile money on a profile contact; empty otherwise).
	PaidMethodType string
	PaidContactID  string
	// PromptID is the payment prompt that paid the session (empty until
	// paid); its payment-service status carries the refund summary.
	PromptID string
	// ExpiresAt is when an unpaid session stops taking payment (zero: no
	// expiry given).
	ExpiresAt time.Time
}

// CheckoutSessionReader reads checkout sessions (CheckoutIntegration).
type CheckoutSessionReader interface {
	SessionState(ctx context.Context, sessionRef string) (*CheckoutSessionState, error)
}

type CheckoutIntegration interface {
	CreateInvoiceCheckout(ctx context.Context, invoiceID string, opts CheckoutOptions) (*InvoiceCheckout, error)
	CreateSubscriptionCheckout(ctx context.Context, in SubscriptionCheckoutInput) (*InvoiceCheckout, error)
	SettleFromCheckout(ctx context.Context, sessionRef string) (*models.Invoice, error)
	// SessionState reads a checkout session without settling anything.
	SessionState(ctx context.Context, sessionRef string) (*CheckoutSessionState, error)
	// CancelSession closes an unpaid session so it takes no payment and
	// returns its final state (completed when it was paid). It returns
	// ErrCheckoutPaymentInFlight while a payment on it may still succeed.
	CancelSession(ctx context.Context, sessionRef string) (*CheckoutSessionState, error)
	// PaymentEvidence verifies that the checkout session paid the invoice
	// and describes that payment for its receipt.
	PaymentEvidence(ctx context.Context, sessionRef string, invoice *models.Invoice) (PaymentEvidence, error)
}

// ErrSessionNotForInvoice: the checkout session paid something else.
var ErrSessionNotForInvoice = errors.New("checkout session did not pay this invoice")

type checkoutIntegration struct {
	checkoutCli  checkoutv1connect.CheckoutServiceClient
	invoiceRepo  repository.InvoiceRepository
	invoiceEng   InvoiceEngine
	returnURL    string
	prompts      PromptAmountReader
	now          func() time.Time
	obs          *observability.Metrics
	itemProducts ItemProducts
}

// CheckoutIntegrationOption configures the checkout integration.
type CheckoutIntegrationOption func(*checkoutIntegration)

// WithPromptAmounts reads what a payment took from the payment service, so
// a variable-amount session is receipted at its payment's amount, not the
// session's current one. Without it the session's amount is used.
func WithPromptAmounts(r PromptAmountReader) CheckoutIntegrationOption {
	return func(c *checkoutIntegration) { c.prompts = r }
}

// ItemProducts are the invoice line item types whose payments name the item
// as the session's provider product, by currency ("cv_report:USD"). A
// provider that charges products (the hosted card checkout) needs one to be
// offered on the session; its integration maps the item to a product of its
// own, charged the invoice's amount.
type ItemProducts map[string]bool

// ParseItemProducts reads "cv_report:USD,job_post:USD". Empty is none.
func ParseItemProducts(raw string) (ItemProducts, error) {
	out := ItemProducts{}
	for part := range strings.SplitSeq(raw, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		item, currency, ok := strings.Cut(part, ":")
		item, currency = strings.TrimSpace(item), strings.ToUpper(strings.TrimSpace(currency))
		if !ok || item == "" || len(currency) != 3 {
			return nil, fmt.Errorf("%q is not item_type:CURRENCY", part)
		}
		out[item+":"+currency] = true
	}
	return out, nil
}

// itemOf is the item type every line of the invoice shares, when its
// payments name it in the invoice's currency; "" otherwise.
func (p ItemProducts) itemOf(invoice *models.Invoice) string {
	item := ""
	for _, line := range invoice.Lines {
		if line.ItemType == "" || (item != "" && line.ItemType != item) {
			return ""
		}
		item = line.ItemType
	}
	if item == "" || !p[item+":"+strings.ToUpper(strings.TrimSpace(invoice.Currency))] {
		return ""
	}
	return item
}

// WithItemProducts names these items as the provider product of their
// invoices' sessions.
func WithItemProducts(p ItemProducts) CheckoutIntegrationOption {
	return func(c *checkoutIntegration) { c.itemProducts = p }
}

// WithCheckoutClock overrides the integration's clock (tests).
func WithCheckoutClock(now func() time.Time) CheckoutIntegrationOption {
	return func(c *checkoutIntegration) {
		if now != nil {
			c.now = now
		}
	}
}

// NewCheckoutIntegration returns a CheckoutIntegration that calls the checkout
// service and settles invoices via the invoice engine.
func NewCheckoutIntegration(
	checkoutCli checkoutv1connect.CheckoutServiceClient,
	invoiceRepo repository.InvoiceRepository,
	invoiceEng InvoiceEngine,
	returnURL string,
	opts ...CheckoutIntegrationOption,
) CheckoutIntegration {
	c := &checkoutIntegration{
		checkoutCli: checkoutCli,
		invoiceRepo: invoiceRepo,
		invoiceEng:  invoiceEng,
		returnURL:   returnURL,
		now:         func() time.Time { return time.Now().UTC() },
		obs:         observability.NewMetrics(),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Now is the integration's clock (WithCheckoutClock); plan bounds are
// worked out on it.
func (c *checkoutIntegration) Now() time.Time { return c.now() }

// CreateInvoiceCheckout creates a hosted checkout session for an issued
// invoice and returns the session reference and page URL.
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (c *checkoutIntegration) CreateInvoiceCheckout(
	ctx context.Context,
	invoiceID string,
	opts CheckoutOptions,
) (result *InvoiceCheckout, err error) {
	ctx, span := c.obs.StartSpan(ctx, "CreateInvoiceCheckout")
	defer func() {
		c.obs.EndSpan(ctx, span, err)
	}()

	if invoiceID == "" {
		return nil, ErrInvoiceIDRequired
	}

	invoice, err := c.invoiceWithLines(ctx, invoiceID)
	if err != nil {
		return nil, err
	}

	var plan *planCheckout
	if invoice.HasPlan() && opts.Layaway {
		// A plan is paid in instalments: a variable session bounded by the
		// next instalment and the balance.
		if !payable(invoice.State) {
			return nil, apperrors.ErrInvoiceNotPayable
		}
		if plan, err = planCheckoutOf(invoice, c.now()); err != nil {
			return nil, err
		}
	} else if invoice.State != models.InvoiceStateIssued {
		return nil, apperrors.ErrInvoiceNotPayable
	}

	var money *commonv1.Money
	if plan == nil {
		money, err = moneyFromDecimal(invoice.TotalAmount, invoice.Currency)
		if err != nil {
			return nil, fmt.Errorf("cannot build checkout amount: %w", err)
		}
	}

	metadata := map[string]string{
		"invoiceId":     invoice.GetID(),
		"invoiceNumber": invoice.InvoiceNumber,
	}
	if invoice.SubscriptionID != "" {
		metadata["subscriptionId"] = invoice.SubscriptionID
	}
	if opts.Source != "" {
		metadata["source"] = opts.Source
	}
	if item := c.itemProducts.itemOf(invoice); item != "" && plan == nil {
		metadata[collection.ExtraProductID] = item
	}

	name, description := invoiceSessionName(invoice)
	req := &checkoutv1.CreateCheckoutSessionRequest{
		Name:          name,
		Description:   description,
		OrderRef:      invoice.GetID(),
		Amount:        money,
		Metadata:      metadata,
		Methods:       opts.Methods,
		PublicBaseUrl: opts.PublicBaseURL,
	}
	plan.applyTo(req)

	if invoice.ProfileID != "" {
		req.Payer = &checkoutv1.PayerPrefill{
			ProfileId:   invoice.ProfileID,
			DisplayName: opts.PayerDisplayName,
		}
	}

	returnURL := c.returnURL
	if opts.ReturnURL != "" {
		returnURL = opts.ReturnURL
	}
	if returnURL != "" {
		req.ReturnUrl = returnURL
	}

	resp, err := c.checkoutCli.CreateCheckoutSession(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("create checkout session: %w", err)
	}

	data := resp.GetData()

	util.Log(ctx).
		WithField("invoice_id", invoiceID).
		WithField("session_ref", data.GetRef()).
		Info("checkout session created for invoice")

	out := &InvoiceCheckout{
		SessionRef: data.GetRef(),
		PageURL:    data.GetPageUrl(),
	}
	if plan != nil {
		out.AmountMin, out.AmountMax = plan.min.String(), plan.max.String()
		out.ProgressKey = plan.progressKey()
	}
	return out, nil
}

// invoiceWithLines loads the invoice with its lines (the session is named
// from them).
func (c *checkoutIntegration) invoiceWithLines(ctx context.Context, invoiceID string) (*models.Invoice, error) {
	if c.invoiceEng != nil {
		return c.invoiceEng.GetInvoice(ctx, invoiceID)
	}
	return c.invoiceRepo.GetByID(ctx, invoiceID)
}

// sessionNameMaxLines is how many line descriptions name a session; the
// rest are counted ("CV report, Job post and 2 more").
const sessionNameMaxLines = 2

// invoiceSessionName names the checkout session of an invoice after what
// the payer buys (its lines' descriptions; checkout shows the name as the
// item), with the invoice number as the description. An invoice without
// line descriptions is named by its number.
func invoiceSessionName(invoice *models.Invoice) (name, description string) {
	number := "Invoice " + invoice.InvoiceNumber
	seen := make(map[string]bool, len(invoice.Lines))
	items := make([]string, 0, len(invoice.Lines))
	for _, line := range invoice.Lines {
		d := strings.TrimSpace(line.Description)
		if d == "" || seen[strings.ToLower(d)] {
			continue
		}
		seen[strings.ToLower(d)] = true
		items = append(items, d)
	}
	switch {
	case len(items) == 0:
		return number, ""
	case len(items) <= sessionNameMaxLines:
		name = strings.Join(items, ", ")
	default:
		name = fmt.Sprintf("%s and %d more", strings.Join(items[:sessionNameMaxLines], ", "),
			len(items)-sessionNameMaxLines)
	}
	if utf8.RuneCountInString(name) > sessionNameMaxRunes {
		name = strings.TrimSpace(truncateRunes(name, sessionNameMaxRunes-1)) + "…"
	}
	return name, number
}

// sessionNameMaxRunes is the longest session name checkout stores.
const sessionNameMaxRunes = 100

// CreateSubscriptionCheckout opens hosted checkout restricted to the
// provider's rail. The session carries product_id so the provider adapter
// charges the catalog product, and subscriptionId so provider webhooks map
// back to this subscription.
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (c *checkoutIntegration) CreateSubscriptionCheckout(
	ctx context.Context,
	in SubscriptionCheckoutInput,
) (result *InvoiceCheckout, err error) {
	ctx, span := c.obs.StartSpan(ctx, "CreateSubscriptionCheckout")
	defer func() { c.obs.EndSpan(ctx, span, err) }()

	if in.Subscription == nil {
		return nil, ErrSubscriptionIDRequired
	}
	if in.Provider == "" || in.ProductID == "" {
		return nil, ErrPlanNotProviderCollected
	}
	// Only the provider's own rail can open a provider-managed subscription:
	// a caller may narrow the list, never widen it onto another rail.
	providerKey := in.Provider
	if p, ok := collection.ProviderByRoute(in.Provider); ok {
		providerKey = p.MethodKey
	}
	methods := []string{providerKey}
	if len(in.Options.Methods) > 0 {
		allowed := false
		for _, m := range in.Options.Methods {
			if strings.EqualFold(strings.TrimSpace(m), providerKey) {
				allowed = true
			}
		}
		if !allowed {
			return nil, fmt.Errorf("%w: plan is charged by %s, methods must include %q",
				ErrPlanNotProviderCollected, in.Provider, providerKey)
		}
	}
	name := "Subscription"
	if in.Plan != nil && in.Plan.Name != "" {
		name = in.Plan.Name
	}
	metadata := map[string]string{
		"subscriptionId":                 in.Subscription.GetID(),
		"source":                         CollectionSourceSubscription,
		models.SubDataCollectionMode:     models.CollectionModeProvider,
		models.SubDataPaymentProvider:    in.Provider,
		collection.ExtraProductID:        in.ProductID,
		models.PlanDataProviderProductID: in.ProductID,
	}
	if in.Plan != nil {
		metadata["planId"] = in.Plan.GetID()
	}
	req := &checkoutv1.CreateCheckoutSessionRequest{
		Name:          name,
		OrderRef:      in.Subscription.GetID(),
		Amount:        in.Amount,
		Metadata:      metadata,
		Methods:       methods,
		PublicBaseUrl: in.Options.PublicBaseURL,
	}
	if in.Subscription.ProfileID != "" {
		req.Payer = &checkoutv1.PayerPrefill{
			ProfileId:   in.Subscription.ProfileID,
			DisplayName: in.Options.PayerDisplayName,
		}
	}
	returnURL := c.returnURL
	if in.Options.ReturnURL != "" {
		returnURL = in.Options.ReturnURL
	}
	if returnURL != "" {
		req.ReturnUrl = returnURL
	}

	resp, err := c.checkoutCli.CreateCheckoutSession(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("create checkout session: %w", err)
	}
	data := resp.GetData()
	util.Log(ctx).
		WithField("subscription_id", in.Subscription.GetID()).
		WithField("provider", in.Provider).
		WithField("session_ref", data.GetRef()).
		Info("checkout session created for provider subscription")
	return &InvoiceCheckout{SessionRef: data.GetRef(), PageURL: data.GetPageUrl()}, nil
}

// SessionState reads a checkout session's status and metadata.
func (c *checkoutIntegration) SessionState(ctx context.Context, sessionRef string) (*CheckoutSessionState, error) {
	if sessionRef == "" {
		return nil, apperrors.ErrUnspecifiedReference
	}
	resp, err := c.checkoutCli.GetCheckoutSession(ctx, &checkoutv1.GetCheckoutSessionRequest{Ref: sessionRef})
	if err != nil {
		return nil, fmt.Errorf("get checkout session: %w", err)
	}
	session := resp.GetData()
	return &CheckoutSessionState{
		Ref:            session.GetRef(),
		Completed:      session.GetStatus() == checkoutv1.SessionStatus_SESSION_STATUS_COMPLETED,
		Status:         sessionStatusName(session.GetStatus()),
		PageURL:        session.GetPageUrl(),
		OrderRef:       session.GetOrderRef(),
		Metadata:       session.GetMetadata(),
		PaidMethod:     session.GetPaidMethod(),
		PaidRoute:      session.GetPaidRoute(),
		PaidMethodType: session.GetPaidMethodType(),
		PaidContactID:  session.GetPaidContactId(),
		PromptID:       session.GetPromptId(),
		ExpiresAt:      parseSessionExpiry(session.GetExpiresAt()),
	}, nil
}

// parseSessionExpiry reads a session's RFC3339 expiry (zero when absent
// or malformed).
func parseSessionExpiry(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// ErrCheckoutPaymentInFlight: a payment on the checkout session may still
// succeed, so it is not closed; try again later.
var ErrCheckoutPaymentInFlight = errors.New("a payment on the checkout session may still succeed")

// CancelSession implements CheckoutIntegration.
func (c *checkoutIntegration) CancelSession(ctx context.Context, sessionRef string) (*CheckoutSessionState, error) {
	if sessionRef == "" {
		return nil, apperrors.ErrUnspecifiedReference
	}
	resp, err := c.checkoutCli.CancelCheckoutSession(ctx, &checkoutv1.CancelCheckoutSessionRequest{Ref: sessionRef})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeFailedPrecondition {
			return nil, fmt.Errorf("%w: %w", ErrCheckoutPaymentInFlight, err)
		}
		return nil, fmt.Errorf("cancel checkout session: %w", err)
	}
	session := resp.GetData()
	return &CheckoutSessionState{
		Ref:       session.GetRef(),
		Completed: session.GetStatus() == checkoutv1.SessionStatus_SESSION_STATUS_COMPLETED,
		Status:    sessionStatusName(session.GetStatus()),
		OrderRef:  session.GetOrderRef(),
		PromptID:  session.GetPromptId(),
		ExpiresAt: parseSessionExpiry(session.GetExpiresAt()),
	}, nil
}

// sessionStatusName maps the proto enum to the checkout status names.
func sessionStatusName(s checkoutv1.SessionStatus) string {
	switch s {
	case checkoutv1.SessionStatus_SESSION_STATUS_PROCESSING:
		return "processing"
	case checkoutv1.SessionStatus_SESSION_STATUS_COMPLETED:
		return "completed"
	case checkoutv1.SessionStatus_SESSION_STATUS_FAILED:
		return "failed"
	case checkoutv1.SessionStatus_SESSION_STATUS_EXPIRED:
		return sessionStatusExpired
	default:
		return "pending"
	}
}

// SettleFromCheckout verifies that a checkout session is completed, matches
// the invoice amount, and then calls RecordPayment to mark the invoice paid.
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (c *checkoutIntegration) SettleFromCheckout(
	ctx context.Context,
	sessionRef string,
) (result *models.Invoice, err error) {
	ctx, span := c.obs.StartSpan(ctx, "SettleFromCheckout")
	defer func() {
		c.obs.EndSpan(ctx, span, err)
	}()

	if sessionRef == "" {
		return nil, apperrors.ErrUnspecifiedReference
	}

	resp, err := c.checkoutCli.GetCheckoutSession(
		ctx,
		&checkoutv1.GetCheckoutSessionRequest{Ref: sessionRef},
	)
	if err != nil {
		return nil, fmt.Errorf("get checkout session: %w", err)
	}

	session := resp.GetData()
	if session.GetStatus() != checkoutv1.SessionStatus_SESSION_STATUS_COMPLETED {
		return nil, ErrCheckoutNotCompleted
	}

	invoiceID := session.GetOrderRef()
	if invoiceID == "" {
		return nil, fmt.Errorf("checkout session %q has no order_ref", sessionRef)
	}

	invoice, err := c.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}

	if kept := duplicateOf(session); kept != "" {
		// A second payment of a purchase another session paid: checkout
		// refunds it. Nothing is receipted; the invoice is as the kept
		// session's settlement leaves it.
		util.Log(ctx).WithFields(map[string]any{
			"invoice_id": invoiceID, "checkout_session_ref": sessionRef, "kept_session_ref": kept,
		}).Info("checkout session paid a purchase already paid; checkout refunds it, not receipted")
		return invoice, nil
	}

	promptID := session.GetPromptId()
	if promptID == "" {
		promptID = session.GetPaymentId()
	}
	// Idempotent: a paid invoice whose payment by this session is already
	// receipted is returned as it is. A different payment of a paid invoice
	// (a second checkout session) moved money too: it is receipted below
	// and the invoice flagged overpaid.
	if invoice.State == models.InvoiceStatePaid {
		receipted, recErr := c.paymentReceipted(ctx, invoice, sessionRef, promptID)
		if recErr != nil {
			return nil, recErr
		}
		if receipted {
			return invoice, nil
		}
	}

	var paidAmount decimalx.Decimal
	if isVariable(session) || invoice.HasPlan() {
		// A variable session (a plan instalment) pays what its payment
		// took: receipted as it moved, never refused here. More than the
		// balance takes the overpaid path.
		var currency string
		if paidAmount, currency, err = c.paidAmount(ctx, session, promptID, true); err != nil {
			return nil, err
		}
		if !strings.EqualFold(currency, invoice.Currency) {
			// Money moved in another currency: it cannot be receipted on
			// this invoice, so it is held for a refund (never retried).
			return nil, c.holdForRefund(ctx, invoice, sessionRef, promptID, paidAmount, currency)
		}
	} else {
		// Verify session amount matches invoice total.
		if !moneyMatchesDecimal(session.GetAmount(), invoice.TotalAmount, invoice.Currency) {
			return nil, fmt.Errorf(
				"amount mismatch: checkout session amount does not match invoice total for invoice %s",
				invoiceID,
			)
		}
		paidAmount = decimalx.DerefOr(invoice.TotalAmount, decimalx.Zero())
	}
	invoice, _, err = c.invoiceEng.RecordPayment(ctx, invoiceID, PaymentEvidence{
		Kind:               models.ReceiptKindPayment,
		Amount:             &paidAmount,
		Currency:           invoice.Currency,
		PromptID:           promptID,
		CheckoutSessionRef: sessionRef,
		PaymentMethod:      session.GetPaidMethod(),
		PaymentRoute:       session.GetPaidRoute(),
		PayerContactID:     firstNonEmpty(session.GetPayerContactId(), session.GetPaidContactId()),
	})
	if err != nil {
		return nil, err
	}

	util.Log(ctx).
		WithField("invoice_id", invoiceID).
		WithField("session_ref", sessionRef).
		Info("invoice settled from checkout session")

	return invoice, nil
}

// paymentReceipted reports whether this session's payment is already on
// the paid invoice: its prompt has a receipt, or the invoice was issued
// before receipts existed and names this session as the one that paid. A paid invoice with no prompt to compare
// is treated as receipted.
func (c *checkoutIntegration) paymentReceipted(
	ctx context.Context,
	invoice *models.Invoice,
	sessionRef, promptID string,
) (bool, error) {
	if promptID == "" {
		return true, nil
	}
	receipts, err := c.invoiceEng.ListReceipts(ctx, invoice.GetID())
	if err != nil {
		return false, fmt.Errorf("list receipts of invoice %s: %w", invoice.GetID(), err)
	}
	for _, r := range receipts {
		if r.PromptID == promptID {
			return true, nil
		}
	}
	// Issued before receipts existed (no issuer snapshot): the session that
	// paid it is the one it names.
	if len(invoice.IssuerSnapshot) == 0 {
		if paidBy, _ := invoice.Data[InvoiceDataCheckoutSessionRef].(string); paidBy == sessionRef {
			return true, nil
		}
	}
	return false, nil
}

// PaymentEvidence verifies a completed checkout session paid invoice: the
// session's order is the invoice (or the product order it invoices), and
// it was paid in the invoice's currency. The amount is what the payment
// took (paidAmount).
func (c *checkoutIntegration) PaymentEvidence(
	ctx context.Context,
	sessionRef string,
	invoice *models.Invoice,
) (PaymentEvidence, error) {
	if sessionRef == "" {
		return PaymentEvidence{}, apperrors.ErrUnspecifiedReference
	}
	resp, err := c.checkoutCli.GetCheckoutSession(ctx, &checkoutv1.GetCheckoutSessionRequest{Ref: sessionRef})
	if err != nil {
		return PaymentEvidence{}, fmt.Errorf("get checkout session: %w", err)
	}
	session := resp.GetData()
	if session.GetStatus() != checkoutv1.SessionStatus_SESSION_STATUS_COMPLETED {
		return PaymentEvidence{}, ErrCheckoutNotCompleted
	}
	if kept := duplicateOf(session); kept != "" {
		return PaymentEvidence{}, fmt.Errorf("%w (kept session %s)", ErrCheckoutDuplicatePayment, kept)
	}
	orderRef := session.GetOrderRef()
	if orderRef == "" || (orderRef != invoice.GetID() && (invoice.SourceRef == "" || orderRef != invoice.SourceRef)) {
		return PaymentEvidence{}, ErrSessionNotForInvoice
	}
	promptID := session.GetPromptId()
	if promptID == "" {
		promptID = session.GetPaymentId()
	}
	paid, currency, err := c.paidAmount(ctx, session, promptID, isVariable(session) || invoice.HasPlan())
	if err != nil {
		return PaymentEvidence{}, err
	}
	if !strings.EqualFold(currency, invoice.Currency) {
		return PaymentEvidence{}, c.holdForRefund(ctx, invoice, sessionRef, promptID, paid, currency)
	}
	return PaymentEvidence{
		Kind:               models.ReceiptKindPayment,
		Amount:             &paid,
		Currency:           invoice.Currency,
		PromptID:           promptID,
		CheckoutSessionRef: sessionRef,
		PaymentMethod:      session.GetPaidMethod(),
		PaymentRoute:       session.GetPaidRoute(),
		PayerContactID:     firstNonEmpty(session.GetPayerContactId(), session.GetPaidContactId()),
	}, nil
}
