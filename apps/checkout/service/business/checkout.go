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
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/checkout/config"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/observability"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/presentation"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"
)

// Sentinel errors.
var (
	ErrSessionGone     = errors.New("checkout session is no longer payable")
	ErrTooManyAttempts = errors.New("too many payment attempts for this session")
	ErrCooldown        = errors.New("please wait before retrying")
	ErrUnknownMethod   = errors.New("unknown payment method")
	ErrLinkUnusable    = errors.New("checkout link is not usable")
	ErrAmountRequired  = errors.New("an amount is required for this payment")
	ErrContactRequired = errors.New("a profile contact is required to pay")
	// ErrContactNotOnProfile is returned when the payer picks a contact_id that is
	// not on the profile prefill list (forgery / stale form).
	ErrContactNotOnProfile = errors.New("selected contact is not on the payer profile")
	// ErrMethodNotAllowedForContact is returned when e.g. MoMo is chosen with an email contact.
	ErrMethodNotAllowedForContact = errors.New("payment method is not allowed for the selected contact")
	// ErrMethodCurrencyUnsupported is returned when the chosen method cannot
	// collect the session currency. It wraps ErrUnknownMethod so callers that
	// map "bad method" keep working.
	ErrMethodCurrencyUnsupported = fmt.Errorf("%w: method does not support the session currency", ErrUnknownMethod)
	// ErrMethodAmountUnsupported is returned when a whole-units rail (M-Pesa,
	// MTN, Airtel) is chosen for an amount with a fractional part.
	ErrMethodAmountUnsupported = fmt.Errorf("%w: method cannot charge a fractional amount", ErrUnknownMethod)
	// ErrMethodPhoneUnsupported is returned when the chosen rail serves no
	// country of the number to charge in the session currency (a number in
	// another country's currency, or typed without its country code).
	ErrMethodPhoneUnsupported = fmt.Errorf("%w: method cannot charge this number", ErrUnknownMethod)
	// ErrPaymentInProgress is returned when a new attempt is made while the
	// previous prompt may still be completed by the payer.
	ErrPaymentInProgress = errors.New("a payment is already in progress; complete or wait for it before trying again")
	// ErrRailUnavailable is returned when the payment service refused to
	// send the prompt because no integration serves the method's rail. The
	// rail joins the session's failed rails, so the page offers the next
	// method first.
	ErrRailUnavailable = errors.New("the payment method's rail cannot take this payment now")
)

// Ref length constants.
const (
	sessionRefLen       = 32
	linkRefLen          = 12
	sweepBatch          = 50
	clueWriteTimeoutSec = 10 // detached goroutine budget for profile clue write-back
)

// IsSafeReturnURL returns true when rawURL is a non-empty URL with scheme http
// or https (case-insensitive).  Empty string is NOT safe (caller decides).
func IsSafeReturnURL(rawURL string) bool {
	return presentation.IsSafeReturnURL(rawURL)
}

// IsExternalAuthRedirect returns true when rawURL is a safe http(s) URL that is
// NOT our own hosted checkout. Providers sometimes echo the success_url we sent
// them as next_action.redirect_url even after the charge already succeeded;
// treating that as a 3DS redirect loops the confirm page forever.
func IsExternalAuthRedirect(rawURL, publicBaseURL string) bool {
	return IsExternalAuthRedirectAny(rawURL, publicBaseURL)
}

// IsExternalAuthRedirectAny is IsExternalAuthRedirect against every known
// public base URL of the checkout. A URL whose host matches a base's host and
// whose path lies under that base's path prefix (or any path when the base has
// no prefix) is checkout's own page, not an external auth target.
func IsExternalAuthRedirectAny(rawURL string, publicBaseURLs ...string) bool {
	if !IsSafeReturnURL(rawURL) {
		return false
	}
	candidate, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	for _, rawBase := range publicBaseURLs {
		rawBase = strings.TrimSpace(rawBase)
		if rawBase == "" {
			continue
		}
		base, parseErr := url.Parse(strings.TrimRight(rawBase, "/"))
		if parseErr != nil || base.Host == "" {
			continue
		}
		if !strings.EqualFold(candidate.Host, base.Host) {
			continue
		}
		prefix := strings.TrimRight(base.Path, "/")
		if prefix == "" || candidate.Path == prefix ||
			strings.HasPrefix(candidate.Path, prefix+"/") {
			return false
		}
	}
	return true
}

// methodCategoryMobileMoney is the clue category written to the payer profile on
// a successful payment.  The registry models individual providers (e.g. "mpesa",
// "mtn_momo"), not categories, so the category is hard-coded here today.
const methodCategoryMobileMoney = "mobile_money"

// Input types.

// PayerContactInput is one phone contact for a known payer.
type PayerContactInput struct {
	ContactID string
	Msisdn    string
}

// PayerInput carries caller-provided payer information used during session creation.
type PayerInput struct {
	ProfileID   string
	DisplayName string
	Language    string
	// Email is used when the profile has no EMAIL contact / property yet.
	Email    string
	Contacts []PayerContactInput
}

// CreateSessionInput carries all fields needed to create a CheckoutSession.
type CreateSessionInput struct {
	Name         string
	Description  string
	Amount       string // decimal; may be "" for variable
	Currency     string
	AmountOption string // models.AmountOptionFixed|Variable
	OrderRef     string
	Metadata     map[string]string
	ReturnURL    string
	// CancelURL is where the payer lands when abandoning the page (optional).
	CancelURL string
	// PublicBaseURL is the externally visible origin and optional path prefix
	// (e.g. https://stawicv.com/pay) the payer reaches this session under.
	// Empty uses the deployment's CHECKOUT_PUBLIC_BASE_URL.
	PublicBaseURL string
	Payer         *PayerInput
	Methods       []string // restriction list; empty = all
	// AmountMin / AmountMax bound a variable session's amount (decimal
	// strings in Currency; "" = unbounded). Amount, when set, is the
	// suggestion and must lie within them.
	AmountMin string
	AmountMax string
	// Progress is the payment plan shown above the amount (layaway).
	Progress *InstalmentProgress
	// Layaway activates the plan presentation for this session. Off by
	// default: a bounded amount or progress alone does not turn it on.
	Layaway bool
}

// CreateLinkInput carries all fields needed to create a CheckoutLink.
type CreateLinkInput struct {
	Name         string
	Description  string
	Amount       string
	Currency     string
	AmountOption string
	OrderRef     string
	ReturnURL    string
	CancelURL    string
	// PublicBaseURL is the externally visible origin and optional path prefix
	// (e.g. https://stawicv.com/pay) for the link and the sessions it spawns.
	// Empty uses the deployment's CHECKOUT_PUBLIC_BASE_URL.
	PublicBaseURL string
	Metadata      map[string]string
	ExpiresAt     *time.Time
}

// EncryptedCardInput is AES-256-GCM card material produced in the browser.
// Raw PAN never touches our servers when the encryption key is served to the client.
type EncryptedCardInput struct {
	EncryptedCardNumber  string
	EncryptedExpiryMonth string
	EncryptedExpiryYear  string
	EncryptedCVV         string
	Nonce                string
}

// PayInput carries the fields submitted by the payer on the payment form.
type PayInput struct {
	MethodKey   string
	PhoneNumber string // guest payers
	ContactID   string // recognised payer: which prefill contact to charge
	Amount      string // VARIABLE sessions only
	// AmountChoice is a quick choice on a bounded session ("min" = next
	// instalment, "max" = pay it all); it takes precedence over Amount.
	AmountChoice string
	// Email / name only when profile did not already store them.
	Email string
	Name  string
	// Encrypted card (embedded checkout).
	Card *EncryptedCardInput
	// Saved instrument for Link-style one-click / subscription renewals.
	PaymentMethodID string
	CustomerID      string
	// Optional guest email when not on profile (card requires email for FW).
	GuestEmail string
	// ClientIP and UserAgent describe the request, for the support case a
	// changed payer contact raises.
	ClientIP  string
	UserAgent string
	// Direct is the route of an attempt StartDirect makes on the payer's
	// tap on the product ("" for an attempt from the page).
	Direct DirectRoute
}

// AuthorizeInput completes PIN / OTP / AVS on a processing charge.
type AuthorizeInput struct {
	// pin | otp | avs | payment_method
	Type string
	// PIN: either clear (server encrypts) or pre-encrypted.
	PIN          string
	EncryptedPIN string
	Nonce        string
	// OTP
	OTP string
	// AVS
	City       string
	Country    string
	Line1      string
	Line2      string
	PostalCode string
	State      string
	// PaymentMethodID is the token a provider's JS issued on this page
	// (payment_method); SaveForRecurring is the payer's consent to keep the
	// card on file for this subscription's renewals.
	PaymentMethodID  string
	SaveForRecurring bool
}

// ---------------------------------------------------------------------------
// CheckoutBusiness
// ---------------------------------------------------------------------------

// CheckoutBusiness orchestrates the full checkout lifecycle.
type CheckoutBusiness struct {
	cfg         *config.CheckoutConfig
	registry    *MethodRegistry
	sessionRepo repository.SessionRepository
	linkRepo    repository.LinkRepository
	paymentCli  paymentv1connect.PaymentServiceClient
	profileCli  profilev1connect.ProfileServiceClient
	obs         *observability.Metrics
	now         func() time.Time
	cluesSync   bool               // true in tests only: makes writeClues run synchronously
	workMan     workerpool.Manager // nil in tests → falls back to synchronous execution
	// partitionMethods restricts methods per partition; the same allowlist
	// the pay page applies, so Pay refuses what the page would not show.
	partitionMethods PartitionMethodSource
	// payerChanges stores the support cases of changed payer contacts.
	payerChanges repository.PayerChangeRepository
	// events emits the payer change settle event (optional).
	events EventEmitter
	// directGuard keeps one payer from two direct starts at once
	// (optional; StartDirect).
	directGuard DirectStartGuard
	// paymentGuard keeps one payment per purchase (optional; duplicates.go).
	paymentGuard repository.PaymentGuardRepository
}

// NewCheckoutBusiness creates a CheckoutBusiness with a real clock.
// workMan is the frame worker-pool manager (pass svc.WorkManager() in production,
// nil in tests — a nil workMan causes the clue write-back to run synchronously).
func NewCheckoutBusiness(
	cfg *config.CheckoutConfig,
	registry *MethodRegistry,
	sessionRepo repository.SessionRepository,
	linkRepo repository.LinkRepository,
	paymentCli paymentv1connect.PaymentServiceClient,
	profileCli profilev1connect.ProfileServiceClient,
	workMan workerpool.Manager,
) *CheckoutBusiness {
	return &CheckoutBusiness{
		cfg:         cfg,
		registry:    registry,
		sessionRepo: sessionRepo,
		linkRepo:    linkRepo,
		paymentCli:  paymentCli,
		profileCli:  profileCli,
		obs:         observability.NewMetrics(),
		now:         time.Now,
		workMan:     workMan,
	}
}

// WithPartitionAllowlists returns a copy of b that enforces per-partition
// method allowlists from CHECKOUT_PARTITION_METHODS alone.
func (b *CheckoutBusiness) WithPartitionAllowlists(p PartitionAllowlists) *CheckoutBusiness {
	return b.WithPartitionMethods(p)
}

// WithPartitionMethods returns a copy of b whose sessions offer only the
// methods src allows for their partition.
func (b *CheckoutBusiness) WithPartitionMethods(src PartitionMethodSource) *CheckoutBusiness {
	cp := *b
	cp.partitionMethods = src
	return &cp
}

// Registry exposes the method catalog (for the hosted page and ListPaymentMethods).
func (b *CheckoutBusiness) Registry() *MethodRegistry {
	return b.registry
}

// PartitionAllowlist returns the method keys a partition allows (nil = none).
func (b *CheckoutBusiness) PartitionAllowlist(ctx context.Context, tenantID, partitionID string) []string {
	if b.partitionMethods == nil {
		return nil
	}
	return b.partitionMethods.Allowlist(ctx, tenantID, partitionID)
}

// Now is the business clock (the pages compare plan dates against it).
func (b *CheckoutBusiness) Now() time.Time {
	return b.now()
}

// WithClock returns a copy of b with an injectable clock for tests.
func (b *CheckoutBusiness) WithClock(now func() time.Time) *CheckoutBusiness {
	cp := *b
	cp.now = now
	return &cp
}

// configuredPublicBaseURL returns the deployment's fallback public base URL.
func (b *CheckoutBusiness) configuredPublicBaseURL() string {
	if b == nil || b.cfg == nil {
		return ""
	}
	return b.cfg.PublicBaseURL
}

// publicBaseForSession resolves the session's public base URL, falling back to
// the deployment configuration when the session carries none.
func (b *CheckoutBusiness) publicBaseForSession(session *models.CheckoutSession) string {
	return PublicBaseForSession(session, b.configuredPublicBaseURL())
}

// publicBaseCandidates lists the public base URLs that identify checkout's own
// pages for this session (the session's base and the deployment fallback).
func (b *CheckoutBusiness) publicBaseCandidates(session *models.CheckoutSession) []string {
	sessionBase := b.publicBaseForSession(session)
	fallbackBase := EffectivePublicBaseURL("", b.configuredPublicBaseURL())
	if fallbackBase == "" || fallbackBase == sessionBase {
		return []string{sessionBase}
	}
	return []string{sessionBase, fallbackBase}
}

// WithSynchronousClues returns a copy of b that runs writeClues synchronously.
// FOR TESTS ONLY — production code always uses the detached goroutine path.
func (b *CheckoutBusiness) WithSynchronousClues() *CheckoutBusiness {
	cp := *b
	cp.cluesSync = true
	return &cp
}

// ---------------------------------------------------------------------------
// CreateSession
// ---------------------------------------------------------------------------

// CreateSession validates input, optionally fetches a profile for prefill, and
// persists a new pending CheckoutSession.
func (b *CheckoutBusiness) CreateSession(
	ctx context.Context,
	in CreateSessionInput,
) (*models.CheckoutSession, error) {
	ctx, span := b.obs.StartSpan(ctx, "CreateSession")
	var err error
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	// Normalise defaults before validation so the stored session always carries
	// the resolved value (a local default inside the validator would not survive
	// back to this scope and would leave the session with an empty AmountOption).
	if in.AmountOption == "" {
		in.AmountOption = models.AmountOptionFixed
	}

	if err = b.validateSessionInput(in); err != nil {
		return nil, err
	}
	if in.PublicBaseURL != "" {
		if in.PublicBaseURL, err = NormalizePublicBaseURL(in.PublicBaseURL); err != nil {
			return nil, err
		}
	}

	session := &models.CheckoutSession{
		Ref:           util.RandomAlphaNumericString(sessionRefLen),
		Name:          in.Name,
		Description:   in.Description,
		Amount:        in.Amount,
		Currency:      in.Currency,
		AmountOption:  in.AmountOption,
		OrderRef:      in.OrderRef,
		ReturnURL:     in.ReturnURL,
		CancelURL:     in.CancelURL,
		PublicBaseURL: in.PublicBaseURL,
		Status:        models.SessionStatusPending,
		ExpiresAt:     b.now().Add(time.Duration(b.cfg.SessionTTLMinutes) * time.Minute),
		AmountMin:     in.AmountMin,
		AmountMax:     in.AmountMax,
		Progress:      progressColumn(in.Progress),
	}

	// Copy the creator's metadata, without the keys checkout owns.
	session.Metadata = creatorMetadata(ctx, in.Metadata)
	// Layaway is explicit: progress or amount bounds alone never turn on the
	// plan presentation.
	if in.Layaway {
		if session.Metadata == nil {
			session.Metadata = make(data.JSONMap)
		}
		session.Metadata[metaLayaway] = true
	}

	// Methods restriction
	if len(in.Methods) > 0 {
		keys := make([]any, len(in.Methods))
		for i, k := range in.Methods {
			keys[i] = k
		}
		session.Methods = data.JSONMap{"keys": keys}
	}

	// Payer prefill
	if in.Payer != nil {
		b.applyPayer(ctx, session, in.Payer)
	}

	if err = b.sessionRepo.Create(ctx, session); err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	b.obs.RecordSessionCreated(ctx, in.AmountOption, in.Payer != nil)
	return session, nil
}

// validateSessionInput checks the required fields on CreateSessionInput.
// AmountOption is normalised by the caller (CreateSession) before this is invoked.
func (b *CheckoutBusiness) validateSessionInput(in CreateSessionInput) error {
	if in.Name == "" {
		return errors.New("session name is required")
	}
	if in.AmountOption == models.AmountOptionFixed {
		if _, _, err := ParseAmount(in.Amount); err != nil {
			return fmt.Errorf("invalid amount: %w", err)
		}
	}
	if in.Currency == "" || len(in.Currency) != 3 {
		return errors.New("currency must be a 3-letter code")
	}
	if in.ReturnURL != "" && !IsSafeReturnURL(in.ReturnURL) {
		return errors.New("return_url must use http or https scheme")
	}
	if in.CancelURL != "" && !IsSafeReturnURL(in.CancelURL) {
		return errors.New("cancel_url must use http or https scheme")
	}
	if _, err := NormalizePublicBaseURL(in.PublicBaseURL); err != nil {
		return err
	}
	if err := validateBounds(in); err != nil {
		return err
	}
	if err := validateProgress(in.Progress, in.Currency); err != nil {
		return err
	}
	for _, key := range in.Methods {
		method, ok := b.registry.Get(key)
		if !ok {
			return fmt.Errorf("%w: %s", ErrUnknownMethod, key)
		}
		if method.RequiresProductID && MetadataProductID(in.Metadata) == "" {
			return fmt.Errorf("%w: %s needs product_id metadata", ErrUnknownMethod, key)
		}
	}
	return nil
}

// productIDKeys are the metadata keys product apps use for a provider
// catalog product (Dodo product). First non-empty wins.
var productIDKeys = []string{collection.ExtraProductID, "productId", "dodoProductId"}

// creatorMetadata copies a session or link creator's metadata without the
// keys checkout owns: every internal "_" key (attempt state, the paid
// method, the duplicate mark) and the public keys checkout writes for
// billing (collection.SessionDuplicateOf). A creator could otherwise mark
// its own session as a duplicate, so billing would never receipt it, or
// forge attempt state. Nil when nothing is left.
func creatorMetadata(ctx context.Context, in map[string]string) data.JSONMap {
	if len(in) == 0 {
		return nil
	}
	m := make(data.JSONMap, len(in))
	var dropped []string
	for k, v := range in {
		if checkoutOwnedMetadataKey(k) {
			dropped = append(dropped, k)
			continue
		}
		m[k] = v
	}
	if len(dropped) > 0 {
		slices.Sort(dropped)
		util.Log(ctx).WithField("keys", dropped).Warn("dropped checkout-owned keys from creator metadata")
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

// checkoutOwnedMetadataKey reports a metadata key only checkout writes.
func checkoutOwnedMetadataKey(k string) bool {
	k = strings.TrimSpace(k)
	return strings.HasPrefix(k, "_") || strings.EqualFold(k, collection.SessionDuplicateOf)
}

// MetadataProductID returns the provider product reference in session metadata.
func MetadataProductID(meta map[string]string) string {
	for _, k := range productIDKeys {
		if v := strings.TrimSpace(meta[k]); v != "" {
			return v
		}
	}
	return ""
}

// SessionProductID returns the provider product reference stored on a session.
func SessionProductID(session *models.CheckoutSession) string {
	if session == nil || session.Metadata == nil {
		return ""
	}
	for _, k := range productIDKeys {
		if v, _ := session.Metadata[k].(string); strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// SessionRestrictionKeys extracts the merchant's methods[] restriction.
func SessionRestrictionKeys(methods map[string]any) []string {
	if methods == nil {
		return nil
	}
	keysRaw, hasKeys := methods["keys"]
	if !hasKeys {
		return nil
	}
	list, isList := keysRaw.([]any)
	if !isList {
		return nil
	}
	keys := make([]string, 0, len(list))
	for _, k := range list {
		if ks, isStr := k.(string); isStr {
			keys = append(keys, ks)
		}
	}
	return keys
}

// PrefillPhones lists the MSISDNs of the payer's prefill contacts.
func PrefillPhones(prefill map[string]any) []string {
	if prefill == nil {
		return nil
	}
	var out []string
	if raw, ok := prefill["contacts"].([]any); ok {
		for _, c := range raw {
			m, isMap := c.(map[string]any)
			if !isMap {
				continue
			}
			if msisdn, _ := m["msisdn"].(string); strings.TrimSpace(msisdn) != "" {
				out = append(out, strings.TrimSpace(msisdn))
			}
		}
	}
	if phone, _ := prefill["phone"].(string); strings.TrimSpace(phone) != "" {
		out = append(out, strings.TrimSpace(phone))
	}
	return out
}

// MethodFilterFor builds the resolution context for a session: what the pay
// page shows and what Pay accepts share this one definition.
func (b *CheckoutBusiness) MethodFilterFor(
	ctx context.Context, session *models.CheckoutSession, extraPhone string,
) MethodFilter {
	// Variable sessions carry no amount until Pay sets it; "" is unrestricted.
	amount := session.Amount
	country := ""
	if session.Prefill != nil {
		country, _ = session.Prefill["country"].(string)
	}
	return MethodFilter{
		Currency:           session.Currency,
		Amount:             amount,
		Phone:              strings.TrimSpace(extraPhone),
		Phones:             PrefillPhones(session.Prefill),
		Country:            country,
		SessionRestriction: SessionRestrictionKeys(session.Methods),
		PartitionAllowlist: b.PartitionAllowlist(ctx, session.TenantID, session.PartitionID),
		HasProductID:       SessionProductID(session) != "",
	}
}

// applyPayer enriches a session with prefill data from the payer + optional profile.
//
// Prefill is the source of truth for checkout UI and provider prompts (Dodo, etc.):
// display name, email, MSISDN contacts, last-used method, and country — so the payer
// does not re-type identity they already have on their profile.
//
// Display name: when profile_id is set, service_authentication's au_name (and
// legacy name keys) take precedence over merchant DisplayName so the pay page
// always reflects the authenticated profile, not a product-local label.
//
//nolint:gocognit,nestif // Profile enrichment requires sequential nil-guard checks; extracting further would reduce clarity.
func (b *CheckoutBusiness) applyPayer(
	ctx context.Context,
	session *models.CheckoutSession,
	payer *PayerInput,
) {
	session.PayerProfileID = payer.ProfileID

	callerDisplayName := strings.TrimSpace(payer.DisplayName)
	displayName := callerDisplayName
	language := payer.Language
	var clueProvider, clueMethod, clueContactID, clueEmailContactID, cluePhoneContactID, clueCountry string
	var paymentMethodID, providerCustomerID string
	var profileContacts []*profilev1.ContactObject
	var profileProps *structpb.Struct
	// A signed-in payer (profile_id) pays only from their profile's
	// contacts: product-supplied email or phone is never used for them.
	profileBound := payer.ProfileID != ""
	profileLoaded := false
	email := ""
	if !profileBound {
		email = strings.TrimSpace(payer.Email)
	}
	nameSource := "caller"

	// Fetch profile if ID provided — authoritative identity for the pay session.
	if payer.ProfileID != "" && b.profileCli != nil {
		resp, err := b.profileCli.GetById(
			ctx,
			&profilev1.GetByIdRequest{Id: payer.ProfileID},
		)
		if err != nil {
			util.Log(ctx).
				WithError(err).
				WithField("profile_id", payer.ProfileID).
				Warn("could not fetch profile for prefill — continuing without it")
		} else if resp.GetData() != nil {
			profileLoaded = true
			profile := resp.GetData()
			profileProps = profile.GetProperties()
			// The person's preferred language wins over the product's guess.
			if l := stringField(profileProps.GetFields(), ProfilePropPreferredLanguage); l != "" {
				language = l
			}
			// Identity from service_authentication (au_name) wins over caller label.
			if n := ResolveDisplayName(callerDisplayName, profileProps); n != "" {
				displayName = n
				if ProfileDisplayName(profileProps) != "" {
					nameSource = "profile"
				}
			}
			clues := CluesFromProperties(profileProps)
			// lastProvider is the registry key (e.g. mpesa); lastMethod may be a category.
			clueProvider = clues.LastProvider
			if clueProvider == "" {
				clueProvider = clues.LastMethod
			}
			clueMethod = clues.LastMethod
			clueContactID = clues.LastContactID
			clueEmailContactID = clues.LastEmailContactID
			cluePhoneContactID = clues.LastPhoneContactID
			if cluePhoneContactID == "" {
				cluePhoneContactID = clueContactID
			}
			clueCountry = clues.LastCountry
			paymentMethodID = clues.PaymentMethodID
			providerCustomerID = clues.ProviderCustomerID
			profileContacts = profile.GetContacts()
		}
	}

	// Profiles have multiple contacts (emails + phones). Classify carefully and
	// prefer previously successful payment contacts when present.
	// ContactType_EMAIL is protobuf zero (0) — shape corrects mislabels.
	var emailPick contactPick
	if !profileBound {
		emailPick = pickEmailFromCallerContacts(payer.Contacts, clueEmailContactID)
		if email == "" {
			email = emailPick.Detail
		}
	}
	if emailPick.ContactID == "" || email == "" {
		emailPick = pickEmailFromContacts(profileContacts, clueEmailContactID)
		if email == "" {
			email = emailPick.Detail
		}
	}
	if clueEmailContactID == "" && emailPick.ContactID != "" {
		clueEmailContactID = emailPick.ContactID
	}

	// Unified profile contacts (email + phone) — only these may pay when profile_id is set.
	// Prefer last successful payment contact; fall back to phone then email.
	contactMaps := unifiedProfileContacts(
		profileContacts,
		clueEmailContactID,
		cluePhoneContactID,
		clueContactID,
	)
	// Guests only: product-passed contacts are kept when they carry real
	// contact IDs (never free-text). Signed-in payers never get them.
	if !profileBound && len(contactMaps) == 0 && len(payer.Contacts) > 0 {
		for _, c := range payer.Contacts {
			raw := strings.TrimSpace(c.Msisdn)
			if raw == "" || strings.TrimSpace(c.ContactID) == "" {
				continue
			}
			kind := classifyContactDetail(raw)
			if kind != contactKindEmail && kind != contactKindPhone {
				continue
			}
			m := map[string]any{
				"contactId": c.ContactID,
				"detail":    raw,
				"kind":      contactKindString(kind),
			}
			if kind == contactKindPhone {
				m["msisdn"] = raw
			}
			contactMaps = append(contactMaps, m)
		}
	}

	// Preferred phone detail for locality / masked display.
	phone := ""
	phoneContactID := cluePhoneContactID
	for _, m := range contactMaps {
		if parseContactKind(fmtString(m["kind"])) != contactKindPhone {
			continue
		}
		id, _ := m["contactId"].(string)
		msisdn, _ := m["msisdn"].(string)
		if msisdn == "" {
			msisdn, _ = m["detail"].(string)
		}
		if phoneContactID != "" && id == phoneContactID {
			phone = msisdn
			break
		}
		if phone == "" {
			phone = msisdn
			if phoneContactID == "" {
				phoneContactID = id
			}
		}
	}
	if cluePhoneContactID == "" {
		cluePhoneContactID = phoneContactID
	}
	// Default selected contact for UI: last used, else first phone, else first email.
	if clueContactID == "" {
		if cluePhoneContactID != "" {
			clueContactID = cluePhoneContactID
		} else if clueEmailContactID != "" {
			clueContactID = clueEmailContactID
		} else if len(contactMaps) > 0 {
			if id, _ := contactMaps[0]["contactId"].(string); id != "" {
				clueContactID = id
			}
		}
	}

	contacts := make([]any, 0, len(contactMaps))
	for _, m := range contactMaps {
		contacts = append(contacts, m)
	}

	prefill := data.JSONMap{
		"displayName":        displayName,
		"language":           language,
		"clueProvider":       clueProvider,
		"clueMethod":         clueMethod,
		"clueContactId":      clueContactID,
		"clueEmailContactId": clueEmailContactID,
		"cluePhoneContactId": cluePhoneContactID,
		"country":            clueCountry,
		"email":              email,
		"emailContactId":     emailPick.ContactID,
		"phone":              phone,
		"contacts":           contacts,
		// nameSource is "profile" when au_name (or legacy profile keys) filled
		// displayName; "caller" when only the merchant/product label was used.
		"nameSource": nameSource,
		// requireProfileContacts: profile-bound payers never type free-text email/phone
		// (anti-forgery). Empty contacts → pay UI blocks until profile has email/phone.
		"requireProfileContacts": profileBound,
		// profileLoaded is false when the profile could not be read; the
		// page retries so a transient outage does not strand the payer.
		"profileLoaded": profileLoaded,
		// callerDisplayName is the product's label, kept for that retry.
		"callerDisplayName": callerDisplayName,
		"callerLanguage":    payer.Language,
	}
	if emailPick.ContactID != "" {
		prefill["emailContactId"] = emailPick.ContactID
	}
	if paymentMethodID != "" {
		prefill["paymentMethodId"] = paymentMethodID
	}
	if providerCustomerID != "" {
		prefill["providerCustomerId"] = providerCustomerID
	}
	// Surface avatar for optional UI (never required for pay).
	if profileProps != nil {
		if fields := profileProps.GetFields(); fields != nil {
			if u := strings.TrimSpace(fields[ProfilePropAvatarURL].GetStringValue()); u != "" {
				prefill["avatarUrl"] = u
			}
		}
	}
	session.Prefill = prefill
}

// ---------------------------------------------------------------------------
// GetSessionByRef
// ---------------------------------------------------------------------------

// GetSessionByOrderRef loads the newest session for a product order_ref (chk_*),
// then applies the same expiry/recovery rules as GetSessionByRef.
func (b *CheckoutBusiness) GetSessionByOrderRef(
	ctx context.Context,
	orderRef string,
) (*models.CheckoutSession, error) {
	session, err := b.sessionRepo.GetByOrderRef(ctx, orderRef)
	if err != nil {
		return nil, fmt.Errorf("get session by order_ref: %w", err)
	}
	return b.finalizeSessionRead(ctx, session)
}

// GetSessionByRef retrieves a session by ref, flipping status to expired if needed.
// Processing sessions that already succeeded at the payment provider are completed
// first (never expire a paid charge as "link expired"). Already-expired sessions
// with a PromptID are recovered the same way so users who paid while stuck on
// confirm still land on the success page.
func (b *CheckoutBusiness) GetSessionByRef(
	ctx context.Context,
	ref string,
) (*models.CheckoutSession, error) {
	session, err := b.sessionRepo.GetByRef(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("get session by ref: %w", err)
	}
	return b.finalizeSessionRead(ctx, session)
}

// cancelSessionAttempts bounds re-reads when an attempt races CancelSession.
const cancelSessionAttempts = 3

// CancelSession closes an unpaid session so it takes no payment (the
// merchant voided what it was for), and returns its final state. A session
// that was paid is returned completed. A payment that may still succeed is
// never closed under: the latest prompt is settled first, and while it may
// still be approved (promptLiveWindow) ErrPaymentInProgress is returned so
// the caller tries again later. The close is a compare-and-set against
// ClaimAttempt, so no attempt starts on a session after it was closed.
func (b *CheckoutBusiness) CancelSession(ctx context.Context, ref string) (*models.CheckoutSession, error) {
	ctx, span := b.obs.StartSpan(ctx, "CancelSession")
	var err error
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	for range cancelSessionAttempts {
		var session *models.CheckoutSession
		session, err = b.GetSessionByRef(ctx, ref)
		if err != nil {
			return nil, err
		}
		if session.IsTerminal() {
			return session, nil
		}
		if session.PromptID != "" &&
			(session.Status == models.SessionStatusProcessing || session.Status == models.SessionStatusFailed) {
			session, err = b.RefreshStatus(ctx, session)
			if err != nil {
				return nil, err
			}
			if session.Status == models.SessionStatusCompleted {
				return session, nil
			}
		}
		if b.paymentMayStillSucceed(session) {
			// Expected: the caller tries again later.
			return nil, ErrPaymentInProgress
		}
		closed, closeErr := b.sessionRepo.ExpireUnattempted(ctx, ref, session.Attempts)
		if closeErr != nil {
			err = closeErr
			return nil, err
		}
		if closed {
			session.Status = models.SessionStatusExpired
			util.Log(ctx).WithField("session_ref", ref).WithField("order_ref", session.OrderRef).
				Info("checkout session cancelled by its merchant")
			return session, nil
		}
		// An attempt claimed it or its state moved: look again.
	}
	return nil, ErrPaymentInProgress
}

// paymentMayStillSucceed reports whether the session's latest attempt may
// still be paid: its prompt awaits the payer (processing, inside
// promptLiveWindow), or the attempt was claimed but its prompt not yet
// recorded as sent (Pay is sending it).
func (b *CheckoutBusiness) paymentMayStillSucceed(session *models.CheckoutSession) bool {
	if !b.promptStillLive(session) {
		return false
	}
	if session.Status == models.SessionStatusProcessing {
		return true
	}
	raw, _ := session.Metadata[metaPromptSentAt].(string)
	sent, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		// Sessions from before the send time was recorded: a prompt id
		// means the latest attempt was sent.
		return session.PromptID == ""
	}
	return sent.Before(*session.LastAttemptAt)
}

// finalizeSessionRead recovers paid sessions and expires unpaid past-TTL ones.
func (b *CheckoutBusiness) finalizeSessionRead(
	ctx context.Context,
	session *models.CheckoutSession,
) (*models.CheckoutSession, error) {
	if session == nil {
		return nil, fmt.Errorf("get session: nil")
	}

	// Recover paid-but-stuck / paid-but-expired sessions before showing "gone".
	if session.PromptID != "" &&
		(session.Status == models.SessionStatusProcessing ||
			session.Status == models.SessionStatusExpired) {
		refreshed, refreshErr := b.RefreshStatus(ctx, session)
		if refreshErr == nil {
			session = refreshed
			if session.Status == models.SessionStatusCompleted {
				return session, nil
			}
		} else {
			// The page keeps showing the stored state; say why it did not move
			// on (a payment status read that fails looks like a stuck payment).
			util.Log(ctx).WithError(refreshErr).
				WithField("session_ref", session.Ref).
				WithField("prompt_id", session.PromptID).
				Warn("checkout session status refresh failed; showing the stored state")
		}
	}

	// Expire unpaid sessions that are pending/processing and past expiry.
	if (session.Status == models.SessionStatusPending || session.Status == models.SessionStatusProcessing) &&
		b.now().After(session.ExpiresAt) {
		session.Status = models.SessionStatusExpired
		if _, updateErr := b.sessionRepo.Update(ctx, session); updateErr != nil {
			util.Log(ctx).WithError(updateErr).Warn("could not mark session expired")
		}
	}
	return session, nil
}

// ---------------------------------------------------------------------------
// CreateLink
// ---------------------------------------------------------------------------

// CreateLink validates and persists a new reusable CheckoutLink.
func (b *CheckoutBusiness) CreateLink(
	ctx context.Context,
	in CreateLinkInput,
) (*models.CheckoutLink, error) {
	ctx, span := b.obs.StartSpan(ctx, "CreateLink")
	var err error
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	if in.Name == "" {
		return nil, errors.New("link name is required")
	}
	if in.Currency == "" || len(in.Currency) != 3 {
		return nil, errors.New("currency must be a 3-letter code")
	}
	amtOption := in.AmountOption
	if amtOption == "" {
		amtOption = models.AmountOptionFixed
	}
	if amtOption == models.AmountOptionFixed && in.Amount != "" {
		if _, _, parseErr := ParseAmount(in.Amount); parseErr != nil {
			return nil, fmt.Errorf("invalid amount: %w", parseErr)
		}
	}
	if in.ReturnURL != "" && !IsSafeReturnURL(in.ReturnURL) {
		return nil, errors.New("return_url must use http or https scheme")
	}
	if in.CancelURL != "" && !IsSafeReturnURL(in.CancelURL) {
		return nil, errors.New("cancel_url must use http or https scheme")
	}
	publicBase, err := NormalizePublicBaseURL(in.PublicBaseURL)
	if err != nil {
		return nil, err
	}

	link := &models.CheckoutLink{
		Ref:           util.RandomAlphaNumericString(linkRefLen),
		Name:          in.Name,
		Description:   in.Description,
		Amount:        in.Amount,
		Currency:      in.Currency,
		AmountOption:  amtOption,
		OrderRef:      in.OrderRef,
		ReturnURL:     in.ReturnURL,
		CancelURL:     in.CancelURL,
		PublicBaseURL: publicBase,
		ExpiresAt:     in.ExpiresAt,
		Active:        true,
	}

	link.Metadata = creatorMetadata(ctx, in.Metadata)

	if err = b.linkRepo.Create(ctx, link); err != nil {
		return nil, fmt.Errorf("create link: %w", err)
	}
	b.obs.RecordLinkCreated(ctx)
	return link, nil
}

// ---------------------------------------------------------------------------
// SpawnSession
// ---------------------------------------------------------------------------

// SpawnSession creates a CheckoutSession from a reusable CheckoutLink.
func (b *CheckoutBusiness) SpawnSession(
	ctx context.Context,
	linkRef string,
) (*models.CheckoutSession, error) {
	ctx, span := b.obs.StartSpan(ctx, "SpawnSession")
	var err error
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	link, err := b.linkRepo.GetByRef(ctx, linkRef)
	if err != nil {
		return nil, fmt.Errorf("get link by ref: %w", err)
	}
	if !link.IsUsable(b.now()) {
		err = ErrLinkUnusable
		return nil, err
	}

	session := &models.CheckoutSession{
		Ref:           util.RandomAlphaNumericString(sessionRefLen),
		LinkID:        link.GetID(),
		Name:          link.Name,
		Description:   link.Description,
		Amount:        link.Amount,
		Currency:      link.Currency,
		AmountOption:  link.AmountOption,
		OrderRef:      link.OrderRef,
		ReturnURL:     link.ReturnURL,
		CancelURL:     link.CancelURL,
		PublicBaseURL: link.PublicBaseURL,
		Status:        models.SessionStatusPending,
		ExpiresAt:     b.now().Add(time.Duration(b.cfg.SessionTTLMinutes) * time.Minute),
		Metadata:      link.Metadata,
	}

	if err = b.sessionRepo.Create(ctx, session); err != nil {
		return nil, fmt.Errorf("create spawned session: %w", err)
	}
	b.obs.RecordSessionSpawned(ctx)
	return session, nil
}

// ---------------------------------------------------------------------------
// Pay
// ---------------------------------------------------------------------------

// Pay executes a payment attempt against an existing session.
//
//nolint:funlen // Guard chain + observability instrumentation makes this function inherently long; extraction would reduce clarity without reducing complexity.
//nolint:gocognit // Pay orchestrates method resolve, payer, redirect vs prompt.
func (b *CheckoutBusiness) Pay(
	ctx context.Context,
	ref string,
	in PayInput,
) (*models.CheckoutSession, error) {
	ctx, span := b.obs.StartSpan(ctx, "Pay")
	var err error
	payStart := b.now()
	defer func() {
		b.obs.RecordPayLatency(ctx, float64(b.now().Sub(payStart).Milliseconds()), in.MethodKey)
		b.obs.EndSpan(ctx, span, err)
	}()

	session, sessionErr := b.GetSessionByRef(ctx, ref)
	if sessionErr != nil {
		err = sessionErr
		return nil, err
	}

	// Terminal status check.
	// A failed session intentionally remains payable: the page offers "Try again"
	// after a failed prompt, bounded by the MaxAttempts cap.
	if session.Status == models.SessionStatusCompleted ||
		session.Status == models.SessionStatusExpired {
		b.obs.RecordPayFailure(ctx, "session_gone")
		err = ErrSessionGone
		return nil, err
	}

	// A previous prompt may still complete: settle it before starting another,
	// otherwise a late success is never credited and the payer is charged twice.
	var switchFrom RailKind
	if session.PromptID != "" &&
		(session.Status == models.SessionStatusProcessing || session.Status == models.SessionStatusFailed) {
		refreshed, refreshErr := b.RefreshStatus(ctx, session)
		if refreshErr != nil {
			err = refreshErr
			return nil, err
		}
		session = refreshed
		if session.Status == models.SessionStatusCompleted {
			b.obs.RecordPayFailure(ctx, "session_gone")
			err = ErrSessionGone
			return nil, err
		}
		if session.Status == models.SessionStatusProcessing && b.promptStillLive(session) {
			// The other kind of rail may start while this attempt may still
			// be paid (card while a push waits, mobile money after leaving
			// the card page); never a second attempt of the same kind.
			next, known := b.registry.Get(in.MethodKey)
			if !known || !b.switchAllowed(session, next) {
				b.obs.RecordPayFailure(ctx, "payment_in_progress")
				err = ErrPaymentInProgress
				return nil, err
			}
			switchFrom = b.liveAttemptKind(session)
		}
	}

	// Max attempts check
	if session.Attempts >= b.cfg.MaxAttempts {
		b.obs.RecordPayFailure(ctx, "too_many_attempts")
		err = ErrTooManyAttempts
		return nil, err
	}

	// Cooldown check
	cooldown := time.Duration(b.cfg.AttemptCooldownSeconds) * time.Second
	if switchFrom == "" && session.LastAttemptAt != nil && b.now().Before(session.LastAttemptAt.Add(cooldown)) {
		b.obs.RecordPayFailure(ctx, "cooldown")
		err = ErrCooldown
		return nil, err
	}

	// Amount: variable sessions require in.Amount (or a quick choice of
	// one of the session's bounds), within the bounds when it has them.
	if session.AmountOption == models.AmountOptionVariable {
		in.Amount = chosenAmount(session, in)
		if in.Amount == "" {
			b.obs.RecordPayFailure(ctx, "amount_required")
			err = ErrAmountRequired
			return nil, err
		}
		if _, _, parseErr := ParseAmount(in.Amount); parseErr != nil {
			b.obs.RecordPayFailure(ctx, "amount_required")
			err = fmt.Errorf("%w: %w", ErrAmountRequired, parseErr)
			return nil, err
		}
		if boundsErr := checkAmountBounds(session, in.Amount); boundsErr != nil {
			if errors.Is(boundsErr, ErrAmountOutOfRange) {
				b.obs.RecordPayFailure(ctx, "amount_out_of_range")
			} else {
				b.obs.RecordPayFailure(ctx, "amount_required")
			}
			err = boundsErr
			return nil, err
		}
		session.Amount = in.Amount
	}

	// Method validation: the same resolution the page used (partition
	// allowlist, session restriction, currency, amount, locality, product).
	method, methodErr := b.resolveMethod(ctx, session, in)
	if methodErr != nil {
		b.obs.RecordPayFailure(ctx, "unknown_method")
		err = methodErr
		return nil, err
	}

	// Profile-bound contact: only contacts on the payer profile may pay.
	// Email contact → card only; phone contact → MoMo and/or card.
	resolved, payerErr := b.resolvePayContact(session, in, method)
	if payerErr != nil {
		if errors.Is(payerErr, ErrContactNotOnProfile) {
			b.obs.RecordPayFailure(ctx, "contact_not_on_profile")
		} else if errors.Is(payerErr, ErrMethodNotAllowedForContact) {
			b.obs.RecordPayFailure(ctx, "method_not_allowed_for_contact")
		} else {
			b.obs.RecordPayFailure(ctx, "contact_required")
		}
		err = payerErr
		return nil, err
	}
	msisdn, contactID := resolved.Phone, resolved.ContactID
	// The number charged (typed or a chosen profile contact) must be one the
	// rail serves in the session currency, not merely another of the payer's.
	if !methodServesNumber(method, msisdn, session.Currency) {
		b.obs.RecordPayFailure(ctx, "number_unsupported")
		err = fmt.Errorf("%w: %s cannot charge this number in %s", ErrMethodPhoneUnsupported, method.Key, session.Currency)
		return nil, err
	}
	// Inject resolved email into input for provider customer (profile email only).
	if resolved.Email != "" && strings.TrimSpace(in.Email) == "" {
		in.Email = resolved.Email
	}

	// Embedded card must include encrypted fields or a saved payment method.
	if method.IsEmbedded() && in.PaymentMethodID == "" {
		if in.Card == nil || strings.TrimSpace(in.Card.EncryptedCardNumber) == "" ||
			strings.TrimSpace(in.Card.Nonce) == "" {
			b.obs.RecordPayFailure(ctx, "card_required")
			err = fmt.Errorf("%w: encrypted card fields required", ErrUnknownMethod)
			return nil, err
		}
	}

	// All guards passed — record the attempt.
	b.obs.RecordPayAttempt(ctx, in.MethodKey, session.AmountOption == models.AmountOptionVariable)

	// Record attempt BEFORE calling provider so that even a rejected prompt counts
	// toward cooldown and max-attempts throttling. The claim is atomic: of
	// two concurrent attempts (a double tap, two tabs) only one sends.
	now := b.now()
	readAttempts, readLastAttempt := session.Attempts, session.LastAttemptAt
	claimed, claimErr := b.sessionRepo.ClaimAttempt(ctx, session.Ref, readAttempts, now)
	if claimErr != nil {
		err = fmt.Errorf("claim attempt: %w", claimErr)
		return nil, err
	}
	if !claimed {
		// Another attempt claimed the session first, or it was closed
		// (CancelSession) since it was read.
		if fresh, getErr := b.sessionRepo.GetByRef(ctx, session.Ref); getErr == nil && fresh.IsTerminal() {
			b.obs.RecordPayFailure(ctx, "session_gone")
			err = ErrSessionGone
			return nil, err
		}
		b.obs.RecordPayFailure(ctx, "payment_in_progress")
		err = ErrPaymentInProgress
		return nil, err
	}
	session.Attempts = readAttempts + 1
	session.LastAttemptAt = &now
	// What the waiting page shows describes the prompt actually sent: if the
	// send fails, the previous prompt's view stays.
	previous := promptMetadata(session.Metadata)
	previousSwitch, hadSwitch := session.Metadata[metaSwitchedFrom]
	if switchFrom != "" {
		recordSwitch(session, switchFrom)
		if in.Direct == "" && railKindOf(method) == RailPage {
			// The payer chose a provider page from the waiting page: it
			// opens at once, like a direct start's.
			in.Direct = DirectHosted
			if IsCardMethod(method) {
				in.Direct = DirectCard
			}
		}
	}

	// Store internal keys for clue write-back (preferred payment contacts).
	if session.Metadata == nil {
		session.Metadata = make(data.JSONMap)
	}
	session.Metadata["_method"] = in.MethodKey
	session.Metadata["_route"] = method.Route
	// Contact ids describe this attempt only: an earlier attempt's choice
	// must not be credited with this attempt's payment.
	for _, k := range []string{"_contact_id", "_phone_contact_id", "_email_contact_id", metaOneOffContactID} {
		delete(session.Metadata, k)
	}
	if resolved.OneOff && session.Prefill != nil {
		// A one-off number must not erase the payer's saved preferred
		// phone from the clues written after this payment.
		if pid, _ := session.Prefill["cluePhoneContactId"].(string); pid != "" {
			session.Metadata["_phone_contact_id"] = pid
		}
	}
	session.Metadata[MetaPaidMethodType] = method.ResolvedMethodType()
	// Only a direct attempt sends the payer straight on to a provider page;
	// an attempt from the page keeps the page.
	if in.Direct != "" {
		session.Metadata[metaDirect] = string(in.Direct)
	} else {
		delete(session.Metadata, metaDirect)
	}
	// The number the prompt goes to, masked, for the waiting page.
	if msisdn != "" && !IsCardMethod(method) {
		session.Metadata[metaPromptTo] = MaskPhone(msisdn)
	} else {
		delete(session.Metadata, metaPromptTo)
	}
	// The phone contact this attempt pays from (billing renews a mobile
	// money subscription on it); a card or guest attempt has none.
	if resolved.Kind == contactKindPhone && contactID != "" {
		session.Metadata[MetaPaidContactID] = contactID
	} else {
		delete(session.Metadata, MetaPaidContactID)
	}
	if contactID != "" {
		session.Metadata["_contact_id"] = contactID
	}
	if resolved.Kind == contactKindPhone && contactID != "" {
		session.Metadata["_phone_contact_id"] = contactID
	}
	if resolved.Kind == contactKindEmail && contactID != "" {
		session.Metadata["_email_contact_id"] = contactID
	} else if resolved.EmailContactID != "" {
		session.Metadata["_email_contact_id"] = resolved.EmailContactID
	} else if session.Prefill != nil {
		if eid, _ := session.Prefill["emailContactId"].(string); eid != "" {
			session.Metadata["_email_contact_id"] = eid
		} else if eid, _ := session.Prefill["clueEmailContactId"].(string); eid != "" {
			session.Metadata["_email_contact_id"] = eid
		}
	}
	if resolved.Kind != contactKindPhone {
		if session.Prefill != nil {
			if pid, _ := session.Prefill["cluePhoneContactId"].(string); pid != "" {
				session.Metadata["_phone_contact_id"] = pid
			}
		}
	}

	if _, updateErr := b.sessionRepo.Update(ctx, session); updateErr != nil {
		err = fmt.Errorf("persist attempt increment: %w", updateErr)
		return nil, err
	}

	// Build and send prompt; on failure the attempt is already persisted.
	promptID, promptErr := b.sendPrompt(ctx, session, method, msisdn, in)
	if promptErr != nil {
		restorePromptMetadata(session, previous)
		if hadSwitch {
			session.Metadata[metaSwitchedFrom] = previousSwitch
		} else {
			delete(session.Metadata, metaSwitchedFrom)
		}
		err = promptErr
		if railRefusedPrompt(promptErr) {
			// The rail cannot take the payment (no integration serves it):
			// the page offers the next method first, as after a prompt
			// that failed at the provider for the same reason.
			b.obs.RecordPayFailure(ctx, "rail_unavailable")
			noteRailRefused(session, in.MethodKey)
			err = fmt.Errorf("%w: %w", ErrRailUnavailable, promptErr)
		} else {
			b.obs.RecordPayFailure(ctx, "prompt_error")
		}
		if _, updateErr := b.sessionRepo.Update(ctx, session); updateErr != nil {
			util.Log(ctx).WithError(updateErr).Warn("could not record the failed send on the session")
		}
		if errors.Is(err, ErrRailUnavailable) {
			// Nothing was sent: the attempt is not counted, so the next
			// method can be tried at once (no cooldown) and a session
			// whose every rail was refused can still be paid.
			released, releaseErr := b.sessionRepo.ReleaseAttempt(ctx, session.Ref, session.Attempts, readAttempts, readLastAttempt)
			if releaseErr != nil {
				util.Log(ctx).WithError(releaseErr).Warn("could not release the attempt of a refused prompt")
			} else if released {
				session.Attempts, session.LastAttemptAt = readAttempts, readLastAttempt
			}
		}
		return nil, err
	}

	if switchFrom != "" {
		b.obs.RecordRailSwitch(ctx, string(switchFrom), string(railKindOf(method)))
	}
	if resolved.OneOff {
		// The number is used for this payment only; only the profile
		// service's contact id for it is kept, for payer-name signals.
		// Resolved once a prompt was really sent, never for refused input.
		oneOffID := b.oneOffContactID(ctx, resolved.Phone)
		if oneOffID != "" {
			session.Metadata[metaOneOffContactID] = oneOffID
		}
		if session.PayerProfileID != "" {
			// A signed-in payer paying from a number that is not a
			// verified contact of their profile: a support case.
			b.raisePayerChange(ctx, session, method, resolved.Phone, oneOffID, in)
		}
	}

	session.PromptID = promptID
	recordPromptID(session, promptID)
	session.Metadata[metaPromptSentAt] = now.UTC().Format(time.RFC3339Nano)
	delete(session.Metadata, MetaFailureCode)
	// Nor is an earlier prompt's amount mismatch this prompt's failure.
	delete(session.Metadata, metaAmountMismatchPrompt)
	// The previous prompt's provider checkout is not this prompt's.
	delete(session.Metadata, "_client_secret")
	delete(session.Metadata, "_client_options")
	delete(session.Metadata, "_provider")
	delete(session.Metadata, metaProviderSubmitted)
	// Nor are its next step, instructions, account details or operator.
	for _, k := range []string{
		"_redirect_url", MetaRedirectKind, "_next_action", "_payment_instruction",
		"_bank_name", "_bank_account_number", "_bank_account_name", "_payment_reference", "_payment_expires_at",
		metaNetwork, metaNetworkName, metaPaymentFallback,
	} {
		delete(session.Metadata, k)
	}
	session.Status = models.SessionStatusProcessing

	if _, updateErr := b.sessionRepo.Update(ctx, session); updateErr != nil {
		err = fmt.Errorf("persist prompt id: %w", updateErr)
		return nil, err
	}
	return session, nil
}

// resolveMethod validates the submitted method against the session's
// resolution so a crafted POST cannot pick a rail the page never offered.
func (b *CheckoutBusiness) resolveMethod(
	ctx context.Context,
	session *models.CheckoutSession,
	in PayInput,
) (Method, error) {
	return b.registry.MethodForPay(b.MethodFilterFor(ctx, session, in.PhoneNumber), in.MethodKey)
}

// sendPrompt builds the prompt request, calls the payment service, and returns the promptID.
//
// Prefill identity (email, name) and return URLs are forwarded in Extra so provider
// integrations (Dodo) can build the customer object without re-prompting.
// Encrypted card fields are portable keys so the payment route can switch PSPs.
//
//nolint:gocognit,funlen // Builds prompt extras from prefill, metadata, card, and success URL.
func (b *CheckoutBusiness) sendPrompt(
	ctx context.Context,
	session *models.CheckoutSession,
	method Method,
	msisdn string,
	in PayInput,
) (string, error) {
	methodKey := in.MethodKey
	extraMap := map[string]any{
		collection.ExtraSessionRef:        session.Ref,
		collection.ExtraOrderRef:          session.OrderRef,
		collection.ExtraProvider:          methodKey,
		collection.ExtraPaymentMethodType: method.ResolvedMethodType(),
	}
	if session.PayerProfileID != "" {
		extraMap[collection.ExtraCustomerExternalID] = session.PayerProfileID
	}
	// What is being bought, for hosted pages that show a line item.
	if name := strings.TrimSpace(session.Name); name != "" {
		extraMap[collection.ExtraItemName] = name
	}
	if description := strings.TrimSpace(session.Description); description != "" {
		extraMap[collection.ExtraItemDescription] = description
	}
	if productID := SessionProductID(session); productID != "" {
		extraMap[collection.ExtraProductID] = productID
	}
	// Provider return after 3DS / hosted: land back on our checkout session page,
	// using the session's own public base (origin plus optional path prefix).
	if session.Ref != "" {
		if base := b.publicBaseForSession(session); base != "" {
			pageURL := PublicBaseURLForPage(base, "/c/"+session.Ref)
			// The payer comes back from the provider to the return path: the
			// page there never sends them to the provider again.
			successURL := pageURL + ReturnPathSuffix
			extraMap[collection.ExtraSuccessURL] = successURL
			extraMap[collection.ExtraRedirectURL] = successURL
			extraMap[collection.ExtraCancelURL] = pageURL + "?cancelled=1"
		}
	}
	// Profile / prefill identity — only fill gaps from form input.
	email := strings.TrimSpace(in.Email)
	if email == "" {
		email = strings.TrimSpace(in.GuestEmail)
	}
	name := strings.TrimSpace(in.Name)
	if session.Prefill != nil {
		if email == "" {
			if v, _ := session.Prefill["email"].(string); strings.TrimSpace(v) != "" {
				email = strings.TrimSpace(v)
			}
		}
		if name == "" {
			if v, _ := session.Prefill["displayName"].(string); strings.TrimSpace(v) != "" {
				name = strings.TrimSpace(v)
			}
		}
	}
	if email != "" {
		extraMap["customer_email"] = email
		extraMap["email"] = email
	}
	if name != "" {
		extraMap["customer_name"] = name
		extraMap["display_name"] = name
	}
	// Embedded encrypted card (never clear PAN).
	if in.Card != nil {
		extraMap["encrypted_card_number"] = in.Card.EncryptedCardNumber
		extraMap["encrypted_expiry_month"] = in.Card.EncryptedExpiryMonth
		extraMap["encrypted_expiry_year"] = in.Card.EncryptedExpiryYear
		extraMap["encrypted_cvv"] = in.Card.EncryptedCVV
		extraMap["card_nonce"] = in.Card.Nonce
		extraMap["nonce"] = in.Card.Nonce
	}
	// Tokenized / Link-style saved card (subscriptions + returning payers).
	if strings.TrimSpace(in.PaymentMethodID) != "" {
		extraMap["payment_method_id"] = strings.TrimSpace(in.PaymentMethodID)
	}
	if strings.TrimSpace(in.CustomerID) != "" {
		extraMap["customer_id"] = strings.TrimSpace(in.CustomerID)
	}
	// Saved instrument from profile clues when form did not send one.
	if session.Prefill != nil && extraMap["payment_method_id"] == nil {
		if pmd, _ := session.Prefill["paymentMethodId"].(string); strings.TrimSpace(pmd) != "" {
			extraMap["payment_method_id"] = strings.TrimSpace(pmd)
			if cus, _ := session.Prefill["providerCustomerId"].(string); strings.TrimSpace(cus) != "" {
				extraMap["customer_id"] = strings.TrimSpace(cus)
			}
		}
	}
	if session.OrderRef != "" {
		extraMap["invoice_id"] = session.OrderRef
	}
	for k, v := range session.Metadata {
		if len(k) > 0 && k[0] == '_' {
			continue
		}
		if vStr, isStr := v.(string); isStr {
			extraMap["meta_"+k] = vStr
			switch k {
			case "invoiceId", "invoice_id":
				extraMap["invoice_id"] = vStr
			case "subscriptionId", "subscription_id":
				extraMap["subscription_id"] = vStr
			case "source":
				extraMap[collection.ExtraCollectionSource] = vStr
			case "paymentMethodId", "payment_method_id":
				if extraMap["payment_method_id"] == nil {
					extraMap["payment_method_id"] = vStr
				}
			case "customerId", "customer_id", "providerCustomerId":
				if extraMap["customer_id"] == nil {
					extraMap["customer_id"] = vStr
				}
			}
		}
	}

	extra, extraErr := structpb.NewStruct(extraMap)
	if extraErr != nil {
		return "", fmt.Errorf("build extra struct: %w", extraErr)
	}

	money, moneyErr := MoneyFromAmount(session.Amount, session.Currency)
	if moneyErr != nil {
		return "", fmt.Errorf("build money: %w", moneyErr)
	}

	promptReq := &paymentv1.InitiatePromptRequest{
		Source: &commonv1.ContactLink{
			ProfileId: session.PayerProfileID,
			ContactId: msisdn,
		},
		Recipient: &commonv1.ContactLink{
			ProfileId: session.PayerProfileID,
			ContactId: msisdn,
		},
		Amount: money,
		Route:  method.Route,
		Extra:  extra,
	}

	resp, respErr := b.paymentCli.InitiatePrompt(sessionTenancy(ctx, session), promptReq)
	if respErr != nil {
		return "", fmt.Errorf("initiate prompt: %w", respErr)
	}
	return resp.GetData().GetId(), nil
}

// Authorize completes PIN / OTP / AVS for a processing session by re-using the
// same payment route with action=authorize (provider-portable extras).
func (b *CheckoutBusiness) Authorize(
	ctx context.Context,
	ref string,
	in AuthorizeInput,
) (*models.CheckoutSession, error) {
	session, err := b.GetSessionByRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	if session.Status != models.SessionStatusProcessing {
		return nil, ErrSessionGone
	}
	chargeID := ""
	methodKey := "card"
	route := collection.DefaultCardRoute
	if session.Metadata != nil {
		if v, _ := session.Metadata["_charge_id"].(string); v != "" {
			chargeID = v
		}
		if v, _ := session.Metadata["_method"].(string); v != "" {
			methodKey = v
		}
	}
	if m, ok := b.registry.Get(methodKey); ok {
		route = m.Route
	}
	if chargeID == "" {
		// Fall back to payment external id = charge id after StatusUpdate.
		chargeID = session.PaymentID
	}
	if chargeID == "" {
		return nil, fmt.Errorf("charge id not ready for authorization")
	}

	extraMap := map[string]any{
		"action":             "authorize",
		"authorization_type": strings.ToLower(strings.TrimSpace(in.Type)),
		"charge_id":          chargeID,
		"session_ref":        session.Ref,
		"provider":           methodKey,
	}
	switch strings.ToLower(in.Type) {
	case "pin":
		if in.EncryptedPIN != "" {
			extraMap["encrypted_pin"] = in.EncryptedPIN
			extraMap["nonce"] = in.Nonce
		} else {
			extraMap["pin"] = in.PIN
		}
	case "otp":
		extraMap["otp"] = in.OTP
	case "avs":
		extraMap["avs_city"] = in.City
		extraMap["avs_country"] = in.Country
		extraMap["avs_line1"] = in.Line1
		extraMap["avs_line2"] = in.Line2
		extraMap["avs_postal_code"] = in.PostalCode
		extraMap["avs_state"] = in.State
	case collection.AuthorizationTypePaymentMethod:
		if strings.TrimSpace(in.PaymentMethodID) == "" {
			return nil, fmt.Errorf("%w: payment method token required", ErrUnknownMethod)
		}
		extraMap[collection.ExtraPaymentMethodID] = strings.TrimSpace(in.PaymentMethodID)
		if in.SaveForRecurring {
			extraMap[collection.ExtraRecurring] = "true"
		}
	default:
		return nil, fmt.Errorf("%w: authorization type", ErrUnknownMethod)
	}
	extra, err := structpb.NewStruct(extraMap)
	if err != nil {
		return nil, fmt.Errorf("build authorize extras: %w", err)
	}
	money, err := MoneyFromAmount(session.Amount, session.Currency)
	if err != nil {
		return nil, err
	}
	// Same prompt id so status updates continue on this session.
	promptReq := &paymentv1.InitiatePromptRequest{
		Id: session.PromptID,
		Source: &commonv1.ContactLink{
			ProfileId: session.PayerProfileID,
		},
		Recipient: &commonv1.ContactLink{
			ProfileId: session.PayerProfileID,
		},
		Amount: money,
		Route:  route,
		Extra:  extra,
	}
	if _, err := b.paymentCli.InitiatePrompt(sessionTenancy(ctx, session), promptReq); err != nil {
		return nil, fmt.Errorf("authorize prompt: %w", err)
	}
	if strings.EqualFold(in.Type, collection.AuthorizationTypePaymentMethod) {
		// The card is submitted: the page must not mount the provider's
		// card fields for this prompt again (a reload, another tab).
		if session.Metadata == nil {
			session.Metadata = make(data.JSONMap)
		}
		delete(session.Metadata, "_client_secret")
		delete(session.Metadata, "_client_options")
		session.Metadata[metaProviderSubmitted] = true
		if _, updateErr := b.sessionRepo.Update(ctx, session); updateErr != nil {
			util.Log(ctx).WithError(updateErr).Warn("could not record the submitted card on the session")
		}
	}
	return session, nil
}

// metaProviderSubmitted marks a session whose prompt already received the
// instrument a provider's JS collected: its card fields are not offered
// again for that prompt.
const metaProviderSubmitted = "_provider_submitted"

// payContactResolved is the profile contact (+ companion email) used for a charge.
type payContactResolved struct {
	ContactID      string
	Kind           contactKind
	Phone          string // MSISDN when kind is phone
	Email          string // email used for card rails (selected email contact or profile email)
	EmailContactID string
	// OneOff marks a number a signed-in payer typed for this payment only.
	OneOff bool
}

// MetaOneOffContactID holds the profile-service contact id of a one-off
// number (a standalone contact, never linked to the payer's profile). The
// session exposes it as payer_contact_id, where billing sends a receipt
// for a payer without a profile.
const MetaOneOffContactID = "_one_off_contact_id"

const metaOneOffContactID = MetaOneOffContactID

// OneOffContactID is the contact choice of a signed-in payer who types a
// mobile money number for this payment only. The number is not added to
// their profile: the checkout page is reachable by anyone holding the
// link, so saving (and verifying) a number from it would let a link
// holder attach their own number to someone else's profile.
const OneOffContactID = "one_off"

// resolvePayContact enforces profile-bound payment:
//   - Signed-in payers (profile_id) pay from a contact on their profile
//     (no free-text forgery), or with a one-off mobile money number used
//     for this payment only and never saved.
//   - Email contact → method must be card; Phone contact → card or MoMo.
//   - Guests (no profile) may still type phone for MoMo-only paths.
func (b *CheckoutBusiness) resolvePayContact(
	session *models.CheckoutSession,
	in PayInput,
	method Method,
) (payContactResolved, error) {
	if session.PayerProfileID != "" {
		return resolveProfilePayContact(session, in, method)
	}

	// Guest / no profile contacts: phone free-text only for non-card rails.
	if !IsCardMethod(method) {
		// Typed numbers reach the rail in international form, as for a
		// signed-in payer's one-off number.
		phone := NormalizeTypedPhone(in.PhoneNumber, method, session.Currency)
		if phone == "" {
			return payContactResolved{}, ErrContactRequired
		}
		return payContactResolved{Phone: phone, Kind: contactKindPhone}, nil
	}
	// Guest card: optional free-text email (no profile to bind).
	email := strings.TrimSpace(in.Email)
	if email == "" {
		email = strings.TrimSpace(in.GuestEmail)
	}
	return payContactResolved{Email: email, Kind: contactKindEmail}, nil
}

// oneOffContactID resolves the profile-service contact id of a one-off
// number without attaching it to any profile (CreateContact returns the
// existing contact for a known number). Best effort: payment never waits
// on it.
func (b *CheckoutBusiness) oneOffContactID(ctx context.Context, phone string) string {
	if b.profileCli == nil || phone == "" {
		return ""
	}
	resp, err := b.profileCli.CreateContact(ctx, &profilev1.CreateContactRequest{Contact: phone})
	if err != nil {
		util.Log(ctx).WithError(err).Warn("could not resolve a contact id for a one-off payment number")
		return ""
	}
	return resp.GetData().GetId()
}

// resolveProfilePayContact resolves the paying contact of a signed-in payer.
func resolveProfilePayContact(
	session *models.CheckoutSession,
	in PayInput,
	method Method,
) (payContactResolved, error) {
	cid := strings.TrimSpace(in.ContactID)
	hasContacts := prefillHasContacts(session.Prefill)
	if cid == "" && hasContacts {
		// Default to prefill preferred contact when form omitted radio
		// (single contact), when it is still on the profile.
		if v, _ := session.Prefill["clueContactId"].(string); v != "" {
			if _, onProfile := FindProfileContact(session.Prefill, v); onProfile {
				cid = v
			}
		}
	}

	if cid == OneOffContactID || cid == "" {
		return resolveOneOffPayContact(session, in, method, cid == OneOffContactID)
	}

	pc, ok := findPrefillContact(session.Prefill, cid)
	if !ok {
		return payContactResolved{}, ErrContactNotOnProfile
	}
	if !MethodAllowedForContact(method, pc.Kind) {
		return payContactResolved{}, ErrMethodNotAllowedForContact
	}
	out := payContactResolved{ContactID: pc.ContactID, Kind: pc.Kind}
	switch pc.Kind {
	case contactKindPhone:
		out.Phone = pc.Detail
		// Companion email from profile for card customer object.
		out.Email, out.EmailContactID = profileEmail(session.Prefill)
	case contactKindEmail:
		out.Email = pc.Detail
		out.EmailContactID = pc.ContactID
	}
	// MoMo / non-card requires a phone contact.
	if !IsCardMethod(method) && out.Phone == "" {
		return payContactResolved{}, ErrContactRequired
	}
	return out, nil
}

// resolveOneOffPayContact handles a signed-in payer paying without one of
// their profile contacts: a card needs none (the card itself pays); mobile
// money needs a number typed for this payment only.
func resolveOneOffPayContact(
	session *models.CheckoutSession,
	in PayInput,
	method Method,
	chosen bool,
) (payContactResolved, error) {
	email, emailContactID := profileEmail(session.Prefill)
	if IsCardMethod(method) {
		return payContactResolved{Kind: contactKindEmail, Email: email, EmailContactID: emailContactID}, nil
	}
	if !chosen && prefillHasContacts(session.Prefill) {
		return payContactResolved{}, ErrContactRequired
	}
	if classifyContactDetail(strings.TrimSpace(in.PhoneNumber)) != contactKindPhone {
		return payContactResolved{}, ErrContactRequired
	}
	phone := NormalizeTypedPhone(in.PhoneNumber, method, session.Currency)
	// Typing a number already on the profile (any link source) is not a
	// change: pay from that contact as if it had been chosen, so it is
	// also the saved renewal contact.
	if own, isOwn := profilePhone(session.Prefill, phone); isOwn {
		return payContactResolved{
			ContactID: own.ContactID, Phone: own.Detail, Kind: contactKindPhone,
			Email: email, EmailContactID: emailContactID,
		}, nil
	}
	return payContactResolved{
		Phone: phone, Kind: contactKindPhone, OneOff: true,
		Email: email, EmailContactID: emailContactID,
	}, nil
}

// profileEmail returns the profile email (and its contact id) from prefill.
func profileEmail(prefill map[string]any) (string, string) {
	if em, ok := firstPrefillContactOfKind(prefill, contactKindEmail); ok {
		return em.Detail, em.ContactID
	}
	if prefill != nil {
		if v, _ := prefill["email"].(string); strings.TrimSpace(v) != "" {
			id, _ := prefill["emailContactId"].(string)
			return strings.TrimSpace(v), id
		}
	}
	return "", ""
}

func prefillHasContacts(prefill map[string]any) bool {
	if prefill == nil {
		return false
	}
	raw, ok := prefill["contacts"]
	if !ok {
		return false
	}
	list, ok := raw.([]any)
	return ok && len(list) > 0
}

// findMsisdnFromPrefill looks up a msisdn for contactID in session prefill contacts.
func (b *CheckoutBusiness) findMsisdnFromPrefill(
	session *models.CheckoutSession,
	contactID string,
) string {
	if session.Prefill == nil {
		return ""
	}
	contactsRaw, ok := session.Prefill["contacts"]
	if !ok {
		return ""
	}
	contacts, ok := contactsRaw.([]any)
	if !ok {
		return ""
	}
	for _, raw := range contacts {
		c, isMap := raw.(map[string]any)
		if !isMap {
			continue
		}
		cid, hasCID := c["contactId"].(string)
		if hasCID && cid == contactID {
			if msisdn, hasMSISDN := c["msisdn"].(string); hasMSISDN {
				return msisdn
			}
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// RefreshStatus
// ---------------------------------------------------------------------------

// RefreshStatus polls the payment service for every prompt issued for the
// session (earlier attempts included), so a late success on any attempt
// completes it. A SUCCESSFUL prompt whose reported amount or currency differs
// from the session is never accepted.
//
// Processing, failed and expired sessions are refreshed: only a verified
// success changes a failed or expired session; a processing session also
// moves to failed when its current prompt fails.
func (b *CheckoutBusiness) RefreshStatus(
	ctx context.Context,
	session *models.CheckoutSession,
) (*models.CheckoutSession, error) {
	promptIDs := sessionPromptIDs(session)
	if len(promptIDs) == 0 {
		return session, nil
	}
	switch session.Status {
	case models.SessionStatusProcessing, models.SessionStatusExpired, models.SessionStatusFailed:
		// continue
	default:
		return session, nil
	}

	var current *commonv1.StatusResponse
	currentMismatch := false
	for _, promptID := range promptIDs {
		resp, ok := b.pollPrompt(sessionTenancy(ctx, session), promptID)
		if !ok {
			continue
		}
		if resp.GetStatus() == commonv1.STATUS_SUCCESSFUL {
			if reason := paidAmountMismatch(session, resp.GetExtras()); reason != "" {
				util.Log(ctx).WithFields(map[string]any{
					"session_ref": session.Ref,
					"prompt_id":   promptID,
					"reason":      reason,
				}).Error("payment reported SUCCESSFUL with a different amount or currency — not completing session")
				if promptID == session.PromptID {
					currentMismatch = true
				}
				continue
			}
			return b.completeSession(ctx, session, promptID, resp)
		}
		if promptID == session.PromptID {
			current = resp
		}
	}

	if session.Status != models.SessionStatusProcessing {
		return session, nil
	}
	if currentMismatch {
		// Counted here, once: the session fails and is not polled again.
		route, _ := session.Metadata["_route"].(string)
		b.obs.RecordPaidAmountMismatch(ctx, route)
		session.Metadata = ensureMetadata(session.Metadata)
		session.Metadata[metaAmountMismatchPrompt] = session.PromptID
		noteAttemptFailure(session)
		return b.failSession(ctx, session)
	}
	if current == nil {
		return session, nil
	}
	if current.GetStatus() == commonv1.STATUS_FAILED {
		if code := firstStringField(current.GetExtras().GetFields(), "failure_code"); code != "" {
			session.Metadata = ensureMetadata(session.Metadata)
			session.Metadata[MetaFailureCode] = code
		}
		noteAttemptFailure(session)
		return b.failSession(ctx, session)
	}
	// Capture provider next steps (3DS URL, PIN/OTP, charge/token ids) while processing.
	b.captureProviderExtras(ctx, session, current.GetExtras())
	return session, nil
}

// Refund is what the payment service reports refunded on a completed
// session's payment, whichever provider took it.
type Refund struct {
	// State is collection.RefundStatePartial or RefundStateFull, or "" when
	// nothing was refunded.
	State string
	// Amount is the total refunded, a major-units decimal.
	Amount   string
	Currency string
}

// ErrRefundUnknown means the payment service could not be asked about the
// session's refunds; the caller should ask again later.
var ErrRefundUnknown = errors.New("refund status unavailable")

// RefundOf reports the refunds on a completed session's payment from the
// payment service's status of its prompt. Sessions that are not completed
// have no payment to refund.
func (b *CheckoutBusiness) RefundOf(ctx context.Context, session *models.CheckoutSession) (Refund, error) {
	if session == nil || session.Status != models.SessionStatusCompleted || session.PromptID == "" {
		return Refund{}, nil
	}
	statusExtras, _ := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	resp, err := b.paymentCli.Status(sessionTenancy(ctx, session),
		&commonv1.StatusRequest{Id: session.PromptID, Extras: statusExtras})
	if connect.CodeOf(err) == connect.CodeNotFound {
		// The payment service has no such prompt: nothing to refund.
		return Refund{}, nil
	}
	if err != nil {
		return Refund{}, fmt.Errorf("%w: %w", ErrRefundUnknown, err)
	}
	fields := resp.GetExtras().GetFields()
	return Refund{
		State:    firstStringField(fields, collection.ExtraRefundState),
		Amount:   firstStringField(fields, collection.ExtraRefundedAmount),
		Currency: firstStringField(fields, collection.ExtraRefundCurrency),
	}, nil
}

// pollPrompt reads a prompt's latest status. Status rows are keyed by
// (entity_id, entity_type); InitiatePrompt writes entity_type=prompt, and
// omitting it queries entity_type=” and always 404s.
func (b *CheckoutBusiness) pollPrompt(ctx context.Context, promptID string) (*commonv1.StatusResponse, bool) {
	statusExtras, _ := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	resp, err := b.paymentCli.Status(
		ctx,
		&commonv1.StatusRequest{
			Id:     promptID,
			Extras: statusExtras,
		},
	)
	if err != nil {
		util.Log(ctx).
			WithError(err).
			WithField("prompt_id", promptID).
			Warn("payment status poll transport error — staying processing")
		return nil, false
	}
	return resp, true
}

// completeSession marks the session completed by promptID.
func (b *CheckoutBusiness) completeSession(
	ctx context.Context,
	session *models.CheckoutSession,
	promptID string,
	resp *commonv1.StatusResponse,
) (*models.CheckoutSession, error) {
	// Persist tokenized instrument for Link-style reuse / subscription renewals.
	b.captureProviderExtras(ctx, session, resp.GetExtras())

	// A superseded prompt (one card checkout shown to several attempts) is
	// settled by its opener's payment: the session completes with that one.
	payPrompt, collected := promptPayment(promptID, resp)
	if !b.settleCompletion(ctx, session, payPrompt, collected, resp) {
		// Another attempt of this session paid it first (a concurrent
		// completion): it stays the session's payment; this one is refunded
		// when it collected money of its own.
		if fresh, getErr := b.sessionRepo.GetByRef(ctx, session.Ref); getErr == nil {
			return fresh, nil
		}
		return session, nil
	}
	recordPromptID(session, promptID)
	recordPromptID(session, payPrompt)
	session.Status = models.SessionStatusCompleted
	session.PromptID = payPrompt
	session.PaymentID = resp.GetId()
	if payPrompt != promptID {
		session.PaymentID = payPrompt
	}
	if _, updateErr := b.sessionRepo.Update(ctx, session); updateErr != nil {
		return nil, fmt.Errorf("update session completed: %w", updateErr)
	}
	b.watchOtherPrompts(ctx, session)
	b.obs.RecordOutcomeCompleted(ctx)
	// The provider-verified payer name travels to the profile service in
	// memory only: checkout never stores it.
	payerName := payerNameFromExtras(resp.GetExtras())
	// writeClues is best-effort hint persistence. Loss is tolerable, so the
	// frame workerpool (not a durable queue) is the right tier of the async
	// decision tree: bounded parallel, survives nothing. Raw goroutines are
	// forbidden by repo Go patterns; when workMan is nil (tests) or cluesSync
	// is set (WithSynchronousClues), we fall back to synchronous execution.
	if b.cluesSync || b.workMan == nil {
		// Synchronous path: FOR TESTS ONLY (cluesSync via WithSynchronousClues,
		// or nil workMan when constructed without one).
		b.writeClues(ctx, session)
		b.recordPayerName(ctx, session, payerName)
	} else {
		snapshot := *session // shallow copy — capture values before submission to avoid racing on caller's pointer
		job := workerpool.NewJob(func(jobCtx context.Context, _ workerpool.JobResultPipe[any]) error {
			clueCtx, cancel := context.WithTimeout(context.WithoutCancel(jobCtx), clueWriteTimeoutSec*time.Second)
			defer cancel()
			b.writeClues(clueCtx, &snapshot)
			b.recordPayerName(clueCtx, &snapshot, payerName)
			return nil
		})
		if submitErr := workerpool.SubmitJob(ctx, b.workMan, job); submitErr != nil {
			util.Log(ctx).WithError(submitErr).Warn("could not submit clue write-back job")
		}
	}
	return session, nil
}

// failSession marks a processing session failed (still payable via retry).
func (b *CheckoutBusiness) failSession(
	ctx context.Context,
	session *models.CheckoutSession,
) (*models.CheckoutSession, error) {
	session.Status = models.SessionStatusFailed
	if _, updateErr := b.sessionRepo.Update(ctx, session); updateErr != nil {
		return nil, fmt.Errorf("update session failed: %w", updateErr)
	}
	b.obs.RecordOutcomeFailed(ctx)
	return session, nil
}

// promptStillLive reports whether the session's current prompt may still be
// approved (promptLiveWindow).
func (b *CheckoutBusiness) promptStillLive(session *models.CheckoutSession) bool {
	if session.LastAttemptAt == nil {
		return false
	}
	return b.now().Before(session.LastAttemptAt.Add(b.promptLiveWindow(session)))
}

// sessionTenancy names the session's tenancy on calls to the payment service
// (the client sends it as X-Tenant-Id / X-Partition-Id), so the prompt is
// raised in the payer's partition: its payment routes there (the partition's
// rx route and receipt) and the provider's record carries that tenancy. The
// hosted page's requests carry no claims of their own.
func sessionTenancy(ctx context.Context, session *models.CheckoutSession) context.Context {
	if session == nil || session.TenantID == "" || session.PartitionID == "" {
		return ctx
	}
	return util.SetTenancy(ctx, &security.AuthenticationClaims{
		TenantID: session.TenantID, PartitionID: session.PartitionID, AccessID: session.AccessID,
	})
}

// MetaRedirectKind records what the session's redirect URL is: a provider's
// hosted payment page (RedirectKindPage, opened in place of the checkout) or
// a bank authentication step (RedirectKindAuth, framed when the bank allows).
const (
	MetaRedirectKind = "_redirect_kind"
	RedirectKindPage = "page"
	RedirectKindAuth = "auth"
)

// MetaFailureCode is the session metadata key holding the failure_code of
// the current prompt when it failed.
const MetaFailureCode = "_failure_code"

// metaAmountMismatchPrompt names the current prompt when its provider
// reported success for another amount or currency.
const metaAmountMismatchPrompt = "_amount_mismatch_prompt"

// MetaPaidMethodType and MetaPaidContactID record the latest attempt's
// instrument class and payer phone contact id (CheckoutSession
// paid_method_type / paid_contact_id).
const (
	MetaPaidMethodType = "_method_type"
	MetaPaidContactID  = "_paid_contact_id"
)

// FailureCodeProviderUnavailable is the failure_code a rail reports when
// its provider account is not configured (every adapter reports CREDENTIALS_ERROR): the
// payer did nothing wrong and cannot pay with that rail for now.
const FailureCodeProviderUnavailable = "CREDENTIALS_ERROR"

// ProviderUnavailable reports whether the session's last attempt failed
// because the rail's provider is not configured.
func ProviderUnavailable(session *models.CheckoutSession) bool {
	if session == nil || session.Metadata == nil {
		return false
	}
	code, _ := session.Metadata[MetaFailureCode].(string)
	return strings.EqualFold(code, FailureCodeProviderUnavailable)
}

// defaultPromptTimeout applies when CHECKOUT_PROMPT_TIMEOUT_SECONDS is unset.
const defaultPromptTimeout = 3 * time.Minute

// metaPromptIDs is the internal metadata key listing every prompt issued for
// the session, oldest first.
const metaPromptIDs = "_prompt_ids"

// recordPromptID appends promptID to the session's prompt history.
func recordPromptID(session *models.CheckoutSession, promptID string) {
	if promptID == "" {
		return
	}
	session.Metadata = ensureMetadata(session.Metadata)
	ids := promptIDHistory(session.Metadata)
	for _, id := range ids {
		if id == promptID {
			return
		}
	}
	list := make([]any, 0, len(ids)+1)
	for _, id := range ids {
		list = append(list, id)
	}
	session.Metadata[metaPromptIDs] = append(list, promptID)
}

// sessionPromptIDs returns every prompt issued for the session, including the
// current PromptID (sessions created before the history existed only have it).
func sessionPromptIDs(session *models.CheckoutSession) []string {
	ids := promptIDHistory(session.Metadata)
	if session.PromptID != "" {
		found := false
		for _, id := range ids {
			found = found || id == session.PromptID
		}
		if !found {
			ids = append(ids, session.PromptID)
		}
	}
	return ids
}

func promptIDHistory(meta data.JSONMap) []string {
	var ids []string
	switch list := meta[metaPromptIDs].(type) {
	case []any:
		for _, v := range list {
			if id, ok := v.(string); ok && id != "" {
				ids = append(ids, id)
			}
		}
	case []string:
		for _, id := range list {
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func ensureMetadata(meta data.JSONMap) data.JSONMap {
	if meta == nil {
		return make(data.JSONMap)
	}
	return meta
}

// paidAmountMismatch compares the amount/currency a SUCCESSFUL prompt status
// reports with the session. Providers record them under different keys:
// M-Pesa "Amount" (callback) and "requested_amount", Dodo "Amount"/
// "Currency" (the product's listed price), MTN "amount"/"currency" (confirmed by its
// API), Airtel "requested_amount"/"requested_currency". Returns "" when they
// match or nothing is reported.
func paidAmountMismatch(session *models.CheckoutSession, extras *structpb.Struct) string {
	fields := extras.GetFields()
	if cur := firstStringField(fields, "currency", "Currency", "requested_currency"); cur != "" &&
		session.Currency != "" && !strings.EqualFold(cur, session.Currency) {
		return fmt.Sprintf("paid currency %s, session currency %s", cur, session.Currency)
	}
	var paid *structpb.Value
	for _, key := range []string{"Amount", "amount", "requested_amount"} {
		if v, ok := fields[key]; ok {
			paid = v
			break
		}
	}
	if paid == nil || strings.TrimSpace(session.Amount) == "" {
		return ""
	}
	wantUnits, wantNanos, err := ParseAmount(session.Amount)
	if err != nil {
		return fmt.Sprintf("session amount %q unparsable", session.Amount)
	}
	wantCents := wantUnits*centsPerUnit + int64(wantNanos)/nanosPerCent
	gotCents, ok := valueToCents(paid)
	if !ok {
		return fmt.Sprintf("paid amount %v unparsable", paid.AsInterface())
	}
	if gotCents != wantCents {
		return fmt.Sprintf("paid amount %v, session amount %s", paid.AsInterface(), session.Amount)
	}
	return ""
}

func firstStringField(fields map[string]*structpb.Value, keys ...string) string {
	for _, key := range keys {
		if v, ok := fields[key]; ok {
			if s := strings.TrimSpace(v.GetStringValue()); s != "" {
				return s
			}
		}
	}
	return ""
}

// valueToCents converts a numeric or decimal-string status value to cents.
func valueToCents(v *structpb.Value) (int64, bool) {
	var f float64
	switch k := v.GetKind().(type) {
	case *structpb.Value_NumberValue:
		f = k.NumberValue
	case *structpb.Value_StringValue:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(k.StringValue), 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return int64(math.Round(f * centsPerUnit)), true
}

// captureProviderExtras persists portable provider fields on the session:
// 3DS redirect, next_action type (pin/otp/avs), charge_id, payment_method_id.
func (b *CheckoutBusiness) captureProviderExtras(
	ctx context.Context,
	session *models.CheckoutSession,
	extras *structpb.Struct,
) {
	if extras == nil {
		return
	}
	if session.Metadata == nil {
		session.Metadata = make(data.JSONMap)
	}
	changed := false
	set := func(key, val string) {
		if val == "" {
			return
		}
		if existing, _ := session.Metadata[key].(string); existing == val {
			return
		}
		session.Metadata[key] = val
		changed = true
	}
	// 3DS / legacy hosted URL — never store our own checkout success URL as a
	// redirect; that freezes the confirm spinner in a self-navigation loop.
	publicBases := b.publicBaseCandidates(session)
	// checkout_url is a provider's hosted payment page (the payer leaves for
	// it); auth_redirect_url is a bank authentication step the page may frame.
	hadRedirect, _ := session.Metadata["_redirect_url"].(string)
	if f, ok := extras.GetFields()["checkout_url"]; ok {
		urlStr := f.GetStringValue()
		if IsExternalAuthRedirectAny(urlStr, publicBases...) {
			set("_redirect_url", urlStr)
			set(MetaRedirectKind, RedirectKindPage)
		}
	}
	if hadRedirect == "" {
		b.recordProviderPageReady(ctx, session)
	}
	if f, ok := extras.GetFields()["auth_redirect_url"]; ok {
		urlStr := f.GetStringValue()
		if IsExternalAuthRedirectAny(urlStr, publicBases...) {
			set("_redirect_url", urlStr)
			set(MetaRedirectKind, RedirectKindAuth)
		}
	}
	// Resolve whether any redirect URL in extras is an external bank/ACS target.
	pairedRedirect := ""
	if f, ok := extras.GetFields()["checkout_url"]; ok {
		pairedRedirect = f.GetStringValue()
	}
	if pairedRedirect == "" {
		if f, ok := extras.GetFields()["auth_redirect_url"]; ok {
			pairedRedirect = f.GetStringValue()
		}
	}
	externalRedirect := IsExternalAuthRedirectAny(pairedRedirect, publicBases...)

	submitted, _ := session.Metadata[metaProviderSubmitted].(bool)
	for _, k := range []struct{ from, to string }{
		{"next_action_type", "_next_action"},
		{"next_action", "_next_action"},
		{"charge_id", "_charge_id"},
		{"payment_method_id", "_payment_method_id"},
		{"customer_id", "_customer_id"},
		{collection.ExtraClientSecret, "_client_secret"},
		{collection.ExtraClientOptions, "_client_options"},
		{collection.ExtraProvider, "_provider"},
		{collection.ExtraExternalSubscriptionID, "_external_subscription_id"},
		{"payment_instruction", "_payment_instruction"},
		{collection.ExtraBankName, "_bank_name"},
		{collection.ExtraBankAccountNumber, "_bank_account_number"},
		{collection.ExtraBankAccountName, "_bank_account_name"},
		{collection.ExtraPaymentReference, "_payment_reference"},
		{collection.ExtraPaymentExpiresAt, "_payment_expires_at"},
		{collection.ExtraNetwork, metaNetwork},
		{collection.ExtraNetworkName, metaNetworkName},
		{collection.ExtraPaymentFallback, metaPaymentFallback},
	} {
		if f, ok := extras.GetFields()[k.from]; ok {
			if submitted && (k.to == "_client_secret" || k.to == "_client_options") {
				continue
			}
			val := f.GetStringValue()
			// Drop redirect_url next_action when it only points at our own checkout.
			if k.to == "_next_action" && val == "redirect_url" && !externalRedirect {
				continue
			}
			set(k.to, val)
		}
	}
	if !changed {
		return
	}
	if _, updateErr := b.sessionRepo.Update(ctx, session); updateErr != nil {
		util.Log(ctx).WithError(updateErr).Warn("could not persist provider extras on session")
	}
}

// writeClues persists checkout clues to the payer's profile (best-effort).
// Always stores the method key so the next visit can preselect one-click,
// including card/redirect payments that may not have a linked contact.
//
// Also marks preferred payment contacts (phone + email) when the profile has
// multiple contacts so the next checkout reuses them without re-entry.
func (b *CheckoutBusiness) writeClues(ctx context.Context, session *models.CheckoutSession) {
	if session.PayerProfileID == "" || b.profileCli == nil {
		return
	}

	contactID := ""
	phoneContactID := ""
	emailContactID := ""
	methodKey := ""
	if session.Metadata != nil {
		if cid, ok := session.Metadata["_contact_id"].(string); ok {
			contactID = cid
		}
		if pid, ok := session.Metadata["_phone_contact_id"].(string); ok {
			phoneContactID = pid
		}
		if eid, ok := session.Metadata["_email_contact_id"].(string); ok {
			emailContactID = eid
		}
		if mk, ok := session.Metadata["_method"].(string); ok {
			methodKey = mk
		}
	}
	if phoneContactID == "" {
		phoneContactID = contactID
	}
	if methodKey == "" {
		return
	}

	// Category is informational; LastProvider is the registry key used for preselect.
	category := methodCategoryMobileMoney
	if m, ok := b.registry.Get(methodKey); ok && (m.Redirect || m.IsEmbedded()) {
		category = "card"
	}

	// Infer country from the payer MSISDN (not contact ID).
	msisdn := ""
	if phoneContactID != "" {
		msisdn = b.findMsisdnFromPrefill(session, phoneContactID)
	}
	country := InferCountryFromPhone(msisdn)
	if country == "" && session.Prefill != nil {
		if c, _ := session.Prefill["country"].(string); c != "" {
			country = strings.ToUpper(strings.TrimSpace(c))
		}
	}

	clues := Clues{
		LastMethod:         category,
		LastProvider:       methodKey,
		LastContactID:      phoneContactID,
		LastPhoneContactID: phoneContactID,
		LastEmailContactID: emailContactID,
		LastCurrency:       session.Currency,
		LastCountry:        country,
		LastPaidAt:         b.now().Format(time.RFC3339),
	}
	// Tokenized card for one-click reuse and subscription renewals.
	if session.Metadata != nil {
		if pmd, _ := session.Metadata["_payment_method_id"].(string); pmd != "" {
			clues.PaymentMethodID = pmd
		}
		if cus, _ := session.Metadata["_customer_id"].(string); cus != "" {
			clues.ProviderCustomerID = cus
		}
	}

	_, err := b.profileCli.Update(ctx, &profilev1.UpdateRequest{
		Id:         session.PayerProfileID,
		Properties: clues.ToProperties(),
	})
	if err != nil {
		util.Log(ctx).WithError(err).Warn("could not write checkout clues to profile")
		b.obs.RecordClueWritebackFailure(ctx)
		return
	}
	util.Log(ctx).
		WithField("profile_id", session.PayerProfileID).
		WithField("phone_contact_id", phoneContactID).
		WithField("email_contact_id", emailContactID).
		WithField("method", methodKey).
		Debug("wrote preferred payment contacts to profile clues")
}

// ---------------------------------------------------------------------------
// SweepProcessing
// ---------------------------------------------------------------------------

// SweepProcessing polls live sessions for status and expires overdue ones.
//
// Processing and failed sessions that still have a prompt and have not
// expired are refreshed (a late provider success completes them). Sessions
// past their expiry are refreshed one last time, then expired so a stuck
// prompt never keeps a session alive forever.
func (b *CheckoutBusiness) SweepProcessing(ctx context.Context) error {
	ctx, span := b.obs.StartSpan(ctx, "SweepProcessing")
	sweepStart := b.now()
	var firstErr error
	defer func() {
		b.obs.RecordSweepLatency(ctx, float64(b.now().Sub(sweepStart).Milliseconds()))
		b.obs.EndSpan(ctx, span, firstErr)
	}()
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	for _, status := range []string{models.SessionStatusProcessing, models.SessionStatusFailed} {
		live, err := b.sessionRepo.ListUnexpiredWithPrompt(ctx, status, b.now(), sweepBatch)
		if err != nil {
			keep(fmt.Errorf("list %s sessions: %w", status, err))
			continue
		}
		for _, s := range live {
			if _, refreshErr := b.RefreshStatus(ctx, s); refreshErr != nil {
				keep(refreshErr)
			}
		}
	}

	keep(b.sweepDuplicatePayments(ctx))

	overdue, listErr := b.sessionRepo.ListExpiredBefore(ctx,
		[]string{models.SessionStatusPending, models.SessionStatusProcessing, models.SessionStatusFailed},
		b.now(), sweepBatch)
	if listErr != nil {
		keep(fmt.Errorf("list expired sessions: %w", listErr))
		return firstErr
	}
	for _, s := range overdue {
		if s.PromptID != "" {
			refreshed, refreshErr := b.RefreshStatus(ctx, s)
			if refreshErr != nil {
				keep(refreshErr)
				continue
			}
			if refreshed.Status == models.SessionStatusCompleted {
				continue
			}
			s = refreshed
		}
		s.Status = models.SessionStatusExpired
		if _, updateErr := b.sessionRepo.Update(ctx, s); updateErr != nil {
			keep(updateErr)
			continue
		}
		b.obs.RecordSweepExpired(ctx)
	}

	return firstErr
}
