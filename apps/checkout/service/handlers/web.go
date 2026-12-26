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

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/config"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/web"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// rateLimiter — token bucket per key, mutex-protected
// ---------------------------------------------------------------------------

// rateLimiterPruneWindow is how long an entry must be idle before being pruned.
const (
	rateLimiterPruneWindow = 10 * time.Minute
	secondsPerMinute       = 60.0
	guestCookieMaxAge      = 180 * 24 * 60 * 60 // 180 days in seconds
	splitFirst             = 2                  // SplitN: keep first two parts only
)

type rateLimiterEntry struct {
	tokens   float64
	lastSeen time.Time
}

// rateLimiter implements a per-key token bucket rate limiter.
type rateLimiter struct {
	mu       sync.Mutex
	entries  map[string]*rateLimiterEntry
	capacity float64 // max tokens
	rate     float64 // tokens per second
	now      func() time.Time
}

func newRateLimiter(perMinute int, nowFn func() time.Time) *rateLimiter {
	if nowFn == nil {
		nowFn = time.Now
	}
	capacity := float64(perMinute)
	rate := capacity / secondsPerMinute
	return &rateLimiter{
		entries:  make(map[string]*rateLimiterEntry),
		capacity: capacity,
		rate:     rate,
		now:      nowFn,
	}
}

// Allow returns true when the key has remaining capacity, consuming one token.
// It also prunes entries older than rateLimiterPruneWindow on each access.
func (r *rateLimiter) Allow(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	r.pruneOlderThan(now, rateLimiterPruneWindow)

	entry, exists := r.entries[key]
	if !exists {
		entry = &rateLimiterEntry{
			tokens:   r.capacity,
			lastSeen: now,
		}
		r.entries[key] = entry
	} else {
		// Refill tokens based on elapsed time
		elapsed := now.Sub(entry.lastSeen).Seconds()
		entry.tokens += elapsed * r.rate
		if entry.tokens > r.capacity {
			entry.tokens = r.capacity
		}
		entry.lastSeen = now
	}

	if entry.tokens < 1 {
		return false
	}
	entry.tokens--
	return true
}

// pruneOlderThan removes entries that haven't been seen within the window.
// Caller must hold the mutex.
func (r *rateLimiter) pruneOlderThan(now time.Time, window time.Duration) {
	for k, e := range r.entries {
		if now.Sub(e.lastSeen) > window {
			delete(r.entries, k)
		}
	}
}

// ---------------------------------------------------------------------------
// WebServer
// ---------------------------------------------------------------------------

// WebServer serves the public checkout pages.
type WebServer struct {
	business     *business.CheckoutBusiness
	renderer     *Renderer
	registry     *business.MethodRegistry
	partitions   business.PartitionAllowlists
	cfg          *config.CheckoutConfig
	spawnLimiter *rateLimiter
	// saveLimiter bounds the save-a-changed-contact posts per session and
	// client (each may send a code).
	saveLimiter  *rateLimiter
	presentation business.PresentationResolver
	// autoStartWait bounds how long a bare GET waits for a provider's hosted
	// page URL before answering with the opening interstitial.
	autoStartWait time.Duration
}

// saveFlowPerMinute bounds the save flow posts per session.
const saveFlowPerMinute = 10

// Default wait for an automatically started card/hosted provider page to
// report its redirect URL. Dodo usually answers in 2–4 s; after this the
// page shows the opening interstitial and its poller takes over.
const (
	defaultAutoStartWait  = 5 * time.Second
	autoStartPollInterval = 300 * time.Millisecond
)

// NewWebServer creates a WebServer with a real clock rate limiter.
// partitions may be empty (no partition-level method filtering).
func NewWebServer(
	biz *business.CheckoutBusiness,
	renderer *Renderer,
	registry *business.MethodRegistry,
	cfg *config.CheckoutConfig,
	partitions business.PartitionAllowlists,
) *WebServer {
	if partitions == nil {
		partitions = business.PartitionAllowlists{}
	}
	return &WebServer{
		business:      biz,
		renderer:      renderer,
		registry:      registry,
		partitions:    partitions,
		cfg:           cfg,
		spawnLimiter:  newRateLimiter(cfg.LinkSpawnPerMinute, nil),
		saveLimiter:   newRateLimiter(saveFlowPerMinute, nil),
		presentation:  business.StaticPresentation{Defaults: business.PresentationDefaultsFromConfig(cfg)},
		autoStartWait: defaultAutoStartWait,
	}
}

// WithAutoStartWait sets how long a bare pay page waits for a provider page
// URL before answering with the opening interstitial (tests use 0).
func (s *WebServer) WithAutoStartWait(d time.Duration) *WebServer {
	if s != nil {
		s.autoStartWait = d
	}
	return s
}

// WithPresentation sets how partitions are presented (default: the house
// style for every partition).
func (s *WebServer) WithPresentation(p business.PresentationResolver) *WebServer {
	if p != nil {
		s.presentation = p
	}
	return s
}

// presentationFor returns the presentation of the session's partition.
func (s *WebServer) presentationFor(r *http.Request, session *models.CheckoutSession) business.Presentation {
	partitionID := ""
	if session != nil {
		partitionID = session.PartitionID
	}
	return s.presentation.Presentation(r.Context(), partitionID)
}

// NewRouter returns a ServeMux with all checkout routes registered.
func (s *WebServer) NewRouter() *http.ServeMux {
	mux := http.NewServeMux()
	// Versioned URLs (?v=hash) let us cache aggressively; unversioned requests
	// must revalidate so CF does not serve a stale confirm-page JS for hours.
	staticFS := http.FileServerFS(mustSub(web.Static, "static"))
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		}
		staticFS.ServeHTTP(w, r)
	})))
	mux.HandleFunc("GET /theme/{key}", s.HandleTheme)
	mux.HandleFunc("GET /c/{ref}", s.HandlePage)
	// Where a provider's hosted page sends the payer back: the page there
	// never sends them to the provider again.
	mux.HandleFunc("GET /c/{ref}/return", s.HandlePage)
	mux.HandleFunc("POST /c/{ref}/pay", s.HandlePay)
	mux.HandleFunc("GET /c/{ref}/status", s.HandleStatus)
	mux.HandleFunc("GET /c/{ref}/crypto", s.HandleCardCrypto)
	mux.HandleFunc("POST /c/{ref}/authorize", s.HandleAuthorize)
	mux.HandleFunc("POST /c/{ref}/resend", s.HandleResend)
	// Saving a changed payer contact to the profile (verified flow).
	mux.HandleFunc("GET /c/{ref}/contact", s.HandleContactPage)
	mux.HandleFunc("POST /c/{ref}/contact/start", s.HandleContactStart)
	mux.HandleFunc("POST /c/{ref}/contact/confirm", s.HandleContactConfirm)
	mux.HandleFunc("GET /l/{ref}", s.HandleLink)
	// Cluster product services create sessions here (token auth), then redirect
	// the browser to pay.*/c/{ref} — never a provider-built payment link.
	mux.HandleFunc("POST /internal/v1/sessions", s.HandleInternalCreateSession)
	mux.HandleFunc("GET /internal/v1/sessions/{ref}", s.HandleInternalGetSession)
	mux.HandleFunc("GET /internal/v1/sessions", s.HandleInternalGetSession)
	// The payer's tap on the product starts the payment (zero-screen).
	mux.HandleFunc("POST /internal/v1/sessions/{ref}/start", s.HandleInternalStartSession)
	// Support cases raised by changed payer contacts.
	mux.HandleFunc("GET /internal/v1/payer-changes", s.HandleInternalPayerChanges)
	// Purchases paid twice (the later payment refunded automatically).
	mux.HandleFunc("GET /internal/v1/duplicate-payments", s.HandleInternalDuplicatePayments)
	return mux
}

// mustSub panics if fs.Sub fails; the embedded FS is always valid.
func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(fmt.Sprintf("handlers: fs.Sub(%q) failed: %v", dir, err))
	}
	return sub
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// signingSecret returns the signing secret as bytes.
func (s *WebServer) signingSecret() []byte {
	return []byte(s.cfg.SigningSecret)
}

// pickLang resolves a display language from request signals.
// Priority: ?lang query → the preferred tags in order (the payer's
// prefill language, then the partition's locale) → Accept-Language → "en".
// Only languages with translations are chosen.
func pickLang(r *http.Request, preferred ...string) string {
	if q := r.URL.Query().Get("lang"); supportedLang(q) {
		return q
	}
	for _, p := range preferred {
		if tag := strings.ToLower(strings.SplitN(strings.TrimSpace(p), "-", splitFirst)[0]); supportedLang(tag) {
			return tag
		}
	}
	if al := r.Header.Get("Accept-Language"); al != "" {
		// First tag: strip region/quality (e.g. "fr-FR,fr;q=0.9" → "fr")
		if tags := strings.FieldsFunc(al, func(c rune) bool { return c == ',' || c == ';' }); len(tags) > 0 {
			tag := strings.ToLower(strings.SplitN(strings.TrimSpace(tags[0]), "-", splitFirst)[0])
			if supportedLang(tag) {
				return tag
			}
		}
	}
	return "en"
}

// supportedLang reports whether the page has translations for lang.
func supportedLang(lang string) bool {
	_, ok := translations[lang]
	return ok
}

// firstWord returns the first whitespace-delimited word of s.
func firstWord(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, ' '); idx >= 0 {
		return s[:idx]
	}
	return s
}

// buildReturnURL appends session=<ref>&status=<status> to the session's ReturnURL.
// Returns "" if ReturnURL is empty, not http(s), or outside the partition's
// allowed return origins: the page never links or redirects anywhere else.
func buildReturnURL(brand business.Presentation, returnURL, ref, status string) string {
	if !brand.ReturnAllowed(returnURL) {
		return ""
	}
	u, err := url.Parse(returnURL)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("session", ref)
	q.Set("status", status)
	u.RawQuery = q.Encode()
	return u.String()
}

// extractContacts builds profile contact chips (email + phone), preferred phone
// MSISDN for locality, all phone MSISDNs, default selected contact kind, and id.
func extractContacts(prefill map[string]any, clueContactID string) (
	contacts []ContactChoice,
	cluePhone string,
	allPhones []string,
	selectedKind string,
	selectedID string,
) {
	contactsRaw, hasContacts := prefill["contacts"]
	if !hasContacts {
		if p, _ := prefill["phone"].(string); p != "" {
			return nil, p, []string{p}, "phone", ""
		}
		return nil, "", nil, "", ""
	}
	list, isList := contactsRaw.([]any)
	if !isList {
		if p, _ := prefill["phone"].(string); p != "" {
			return nil, p, []string{p}, "phone", ""
		}
		return nil, "", nil, "", ""
	}

	if clueContactID == "" {
		if pid, _ := prefill["clueContactId"].(string); pid != "" {
			clueContactID = pid
		} else if pid, _ := prefill["cluePhoneContactId"].(string); pid != "" {
			clueContactID = pid
		} else if eid, _ := prefill["clueEmailContactId"].(string); eid != "" {
			clueContactID = eid
		}
	}

	contacts = make([]ContactChoice, 0, len(list))
	allPhones = make([]string, 0, len(list)+1)
	if p, _ := prefill["phone"].(string); p != "" {
		cluePhone = p
		allPhones = append(allPhones, p)
	}

	for i, raw := range list {
		m, isMap := raw.(map[string]any)
		if !isMap {
			continue
		}
		cid, _ := m["contactId"].(string)
		detail, _ := m["detail"].(string)
		msisdn, _ := m["msisdn"].(string)
		if detail == "" {
			detail = msisdn
		}
		kind, _ := m["kind"].(string)
		if kind == "" {
			if strings.Contains(detail, "@") {
				kind = "email"
			} else {
				kind = "phone"
			}
		}
		preferred, _ := m["preferred"].(bool)
		if kind == "phone" && msisdn != "" {
			allPhones = append(allPhones, msisdn)
		} else if kind == "phone" && detail != "" {
			allPhones = append(allPhones, detail)
			msisdn = detail
		}
		masked := detail
		switch kind {
		case "phone":
			masked = MaskMsisdn(msisdn)
		case "email":
			masked = maskEmail(detail)
		}
		isSel := preferred || (clueContactID != "" && cid == clueContactID)
		if isSel {
			selectedKind = kind
			selectedID = cid
			if kind == "phone" {
				cluePhone = msisdn
			}
		}
		// Default first contact if nothing preferred yet.
		if selectedID == "" && i == 0 {
			selectedKind = kind
			selectedID = cid
			if kind == "phone" {
				cluePhone = msisdn
			}
		}
		verified := business.PrefillContactTrusted(m)
		contacts = append(contacts, ContactChoice{
			ContactID: cid,
			Masked:    masked,
			Kind:      kind,
			Preferred: isSel,
			Verified:  verified,
		})
	}

	if cluePhone == "" {
		for _, c := range contacts {
			if c.Kind == "phone" {
				// find raw phone from list
				for _, raw := range list {
					m, _ := raw.(map[string]any)
					if m == nil {
						continue
					}
					if id, _ := m["contactId"].(string); id == c.ContactID {
						if msisdn, _ := m["msisdn"].(string); msisdn != "" {
							cluePhone = msisdn
						} else if d, _ := m["detail"].(string); d != "" {
							cluePhone = d
						}
					}
				}
				break
			}
		}
	}

	return contacts, cluePhone, allPhones, selectedKind, selectedID
}

// methodChoices builds []MethodChoice from available methods, marking the preselected one.
func methodChoices(available []business.Method, selected business.Method) []MethodChoice {
	choices := make([]MethodChoice, 0, len(available))
	for _, m := range available {
		choices = append(choices, MethodChoice{
			Key:      m.Key,
			Name:     m.Name,
			Selected: m.Key == selected.Key,
			Embed:    m.IsEmbedded(),
			Redirect: m.Redirect,
			Card:     m.IsCard(),
		})
	}
	return choices
}

// guestHintsFromCookie reads the co_hints cookie and decodes it.
// Returns zero-value GuestHints when absent or invalid.
func (s *WebServer) guestHintsFromCookie(r *http.Request) business.GuestHints {
	cookie, err := r.Cookie("co_hints")
	if err != nil {
		return business.GuestHints{}
	}
	hints, ok := business.DecodeGuestHints(s.signingSecret(), cookie.Value)
	if !ok {
		return business.GuestHints{}
	}
	return hints
}

// methodFilter is the Link-style method filter for a session: location +
// partition config + cached last-used preference. contactPhones enables
// country phone rails (M-PESA/MoMo) when contacts include MSISDNs — even if
// the session only requested card.
func (s *WebServer) methodFilter(
	session *models.CheckoutSession,
	r *http.Request,
	cluePhone string,
	contactPhones []string,
) business.MethodFilter {
	clueKey := ""
	phone := cluePhone
	guestMethod := ""

	if session.Prefill != nil {
		// Prefer last provider key; fall back to lastMethod if it is a registry key.
		if v, _ := session.Prefill["clueProvider"].(string); v != "" {
			clueKey = v
		} else if v, _ := session.Prefill["clueMethod"].(string); v != "" {
			clueKey = v
		}
	}

	// Guest device cookie supplies last method + phone locality hints
	// (never echo raw phone to HTML — privacy).
	hints := s.guestHintsFromCookie(r)
	if session.PayerProfileID == "" {
		guestMethod = hints.Method
		if phone == "" {
			phone = hints.Phone
		}
	} else if phone == "" && hints.Phone != "" {
		// Recognized payer with no contacts: still use device phone for locality only.
		phone = hints.Phone
	}

	// Location priority: edge geo headers → profile last country → guest cookie country.
	country := business.DetectCountryFromHeaders(r.Header.Get)
	if country == "" && session.Prefill != nil {
		if c, _ := session.Prefill["country"].(string); c != "" {
			country = strings.ToUpper(strings.TrimSpace(c))
		}
	}
	if country == "" && hints.Country != "" {
		country = strings.ToUpper(strings.TrimSpace(hints.Country))
	}

	// One definition of "what this session may pay with" (business), plus
	// the request-only signals: geo headers, device cookie, clue phone.
	filter := s.business.MethodFilterFor(r.Context(), session, phone)
	filter.Phone = phone
	if len(contactPhones) > 0 {
		filter.Phones = append(filter.Phones, contactPhones...)
	}
	if country != "" {
		filter.Country = country
	}
	filter.ClueMethod = clueKey
	filter.GuestMethod = guestMethod
	filter.Avoid = business.FailedRails(session)
	return filter
}

// buildMethods returns the method choices of the classic pay form.
// selectedContactKind filters further: email → card only; phone → card + MoMo.
func (s *WebServer) buildMethods(
	session *models.CheckoutSession,
	r *http.Request,
	cluePhone string,
	contactPhones []string,
	selectedContactKind string,
) []MethodChoice {
	filter := s.methodFilter(session, r, cluePhone, contactPhones)
	resolved := s.registry.Resolve(filter)
	if len(resolved.Available) == 0 {
		return nil
	}
	// Email contact → card only; phone keeps card + mobile money.
	kind := business.ContactKindFromString(selectedContactKind)
	available := business.FilterMethodsForContactKind(resolved.Available, kind)
	if len(available) == 0 {
		return nil
	}
	// Re-pick selected if filtered out: the first method offered that has
	// not failed to take this payment, else none (the payer picks one to
	// try again).
	selected := resolved.Selected
	if selected.Key != "" && !business.MethodAllowedForContact(selected, kind) {
		selected = business.Method{}
		for _, m := range available {
			if !slices.ContainsFunc(filter.Avoid, func(k string) bool { return strings.EqualFold(k, m.Key) }) {
				selected = m
				break
			}
		}
	}
	return methodChoices(available, selected)
}

// pageDataFor builds a PageData from a session and request (common fields).
func (s *WebServer) pageDataFor(session *models.CheckoutSession, r *http.Request) PageData {
	ref := session.Ref
	brand := s.presentationFor(r, session)

	// Resolve language
	prefillLang := ""
	if session.Prefill != nil {
		prefillLang, _ = session.Prefill["language"].(string)
	}
	lang := pickLang(r, prefillLang, brand.Locale)

	baseURL := s.publicBaseFor(session)
	prefix := business.PublicBasePrefix(baseURL)
	brand.LogoURL = prefixRelativeAsset(prefix, brand.LogoURL)
	data := PageData{
		Lang:         lang,
		SessionRef:   ref,
		Prefix:       prefix,
		Brand:        brand,
		ThemeCSS:     themePath(brand, prefix),
		ItemName:     session.Name,
		Description:  session.Description,
		Currency:     session.Currency,
		Variable:     session.AmountOption == models.AmountOptionVariable,
		CSRF:         CSRFToken(s.signingSecret(), ref),
		Status:       session.Status,
		AssetVersion: web.AssetVersion,
		CancelURL:    cancelURLFor(brand, session, ref),
		Reference:    session.OrderRef,
	}

	// Amount: only for fixed, non-empty amounts (on a parse error the page
	// shows no amount rather than a wrong one).
	if session.Amount != "" && session.AmountOption != models.AmountOptionVariable {
		if amount, ok := formatAmount(session.Amount, session.Currency, lang); ok {
			data.Amount = amount
			data.AmountDisplay = amount.String()
		}
	}

	// Layaway is an explicit mode: a bounded amount or plan progress alone
	// does not show the plan card or the instalment choices.
	layaway := business.SessionLayaway(session)
	if data.Variable {
		if _, _, err := business.ParseAmount(session.Amount); err == nil {
			data.AmountValue = session.Amount
		}
		data.WholeAmount = collection.CurrencyExponent(session.Currency) == 0
		if layaway {
			data.Bounds = amountBoundsFor(session, lang)
		}
	}
	if layaway {
		data.Plan = planViewFor(session, lang, s.business.Now())
	}

	// Payer block (cluePhone used internally for method preselect — never echoed to HTML)
	cluePhone := ""
	var contactPhones []string
	email := ""
	selectedKind := ""
	if session.Prefill != nil {
		clueContactID, _ := session.Prefill["clueContactId"].(string)
		var contacts []ContactChoice
		var selectedID string
		contacts, cluePhone, contactPhones, selectedKind, selectedID = extractContacts(session.Prefill, clueContactID)
		data.Contacts = contacts
		data.SelectedContactKind = selectedKind
		if selectedID != "" {
			// Mark the selected radio in template via Preferred when matching id.
			for i := range data.Contacts {
				data.Contacts[i].Preferred = data.Contacts[i].ContactID == selectedID
			}
		}
		if cluePhone != "" {
			data.MaskedPhone = MaskMsisdn(cluePhone)
		}
		displayName, _ := session.Prefill["displayName"].(string)
		data.PayerName = firstWord(displayName)
		email, _ = session.Prefill["email"].(string)
		if email != "" {
			data.MaskedEmail = maskEmail(email)
		}
		if pmd, _ := session.Prefill["paymentMethodId"].(string); pmd != "" {
			data.HasSavedCard = true
		}
		if loaded, ok := session.Prefill["profileLoaded"].(bool); ok && !loaded {
			data.ProfileUnavailable = true
		}
		if req, _ := session.Prefill["requireProfileContacts"].(bool); req {
			data.RequireProfileContacts = true
		} else if session.PayerProfileID != "" {
			data.RequireProfileContacts = true
		}
	}
	// Free-text email/name only for guests without a profile (anti-forgery).
	data.NeedEmail = !data.RequireProfileContacts && strings.TrimSpace(email) == ""
	data.NeedName = !data.RequireProfileContacts && strings.TrimSpace(data.PayerName) == ""
	data.Methods = s.buildMethods(session, r, cluePhone, contactPhones, selectedKind)
	data.OneTap = s.oneTapFor(session, r, &data, s.methodFilter(session, r, cluePhone, contactPhones))
	data.AllMethodsFailed = allMethodsFailed(session, data.Methods)

	// Choice-free checkout: one rail means there is nothing to choose. A card
	// rail also makes the contact choice irrelevant (the email identifies the
	// payer), so only the identity line stays.
	// Only a card rail is committed to silently: mobile money still shows the
	// rail and the number it will charge.
	data.SingleMethod = len(data.Methods) == 1 && data.Methods[0].Card
	if data.SingleMethod {
		data.SingleMethodKey = data.Methods[0].Key
	}
	cardOnly := data.SingleMethod
	data.ShowContactPicker = !cardOnly
	data.ShowPhoneField = !cardOnly
	data.ShowSavedCard = data.HasSavedCard &&
		(!data.SingleMethod || data.Methods[0].Embed)
	for i := range data.Contacts {
		if data.Contacts[i].Preferred {
			data.SelectedContactID = data.Contacts[i].ContactID
			break
		}
	}
	if data.SelectedContactID == "" && len(data.Contacts) > 0 {
		data.SelectedContactID = data.Contacts[0].ContactID
	}

	// Card form when selected method is embedded card and encryption is configured.
	selectedEmbed := false
	for _, m := range data.Methods {
		if m.Selected && m.Embed {
			selectedEmbed = true
			break
		}
	}
	if selectedEmbed && s.cfg.ResolvedCardEncryptionKey() != "" {
		data.ShowCardForm = true
		data.CardCryptoURL = prefix + "/c/" + ref + "/crypto"
	}
	data.AuthorizeURL = prefix + "/c/" + ref + "/authorize"

	// Surface next_action on processing sessions (PIN / OTP / 3DS).
	if session.Metadata != nil {
		if na, _ := session.Metadata["_next_action"].(string); na != "" {
			data.NextAction = na
		}
		if note, _ := session.Metadata["_payment_instruction"].(string); note != "" {
			data.PaymentInstruction = note
		}
		data.BankTransfer = bankTransferFromMetadata(session.Metadata)
	}
	return data
}

// bankTransferFromMetadata reads the portable bank transfer details captured
// from provider status extras. Nil when no account number is known.
func bankTransferFromMetadata(meta map[string]any) *BankTransferDetails {
	get := func(key string) string {
		v, _ := meta[key].(string)
		return v
	}
	if get("_bank_account_number") == "" {
		return nil
	}
	return &BankTransferDetails{
		BankName:      get("_bank_name"),
		AccountNumber: get("_bank_account_number"),
		AccountName:   get("_bank_account_name"),
		Reference:     get("_payment_reference"),
		ExpiresAt:     get("_payment_expires_at"),
	}
}

// ProviderCheckout is a provider whose JS collects the instrument on the
// confirm page: its name (the checkout.js adapter), its client-side key and
// the public options its integration reported.
type ProviderCheckout struct {
	Provider     string
	ClientSecret string
	Options      map[string]any
}

// providerCheckoutFromMetadata reads the provider checkout captured from the
// integration's status extras. Nil unless both provider and client secret
// are known; unreadable options are dropped (the adapter then refuses).
func providerCheckoutFromMetadata(meta map[string]any) *ProviderCheckout {
	provider, _ := meta["_provider"].(string)
	secret, _ := meta["_client_secret"].(string)
	if provider == "" || secret == "" {
		return nil
	}
	pc := &ProviderCheckout{Provider: provider, ClientSecret: secret}
	if raw, _ := meta["_client_options"].(string); raw != "" {
		var opts map[string]any
		if err := json.Unmarshal([]byte(raw), &opts); err == nil {
			pc.Options = opts
		}
	}
	return pc
}

// maskEmail shows first char + domain for Link-style identity strip.
func maskEmail(email string) string {
	email = strings.TrimSpace(email)
	at := strings.IndexByte(email, '@')
	if at <= 0 {
		return "•••"
	}
	local := email[:at]
	domain := email[at:]
	if len(local) == 1 {
		return local + "•••" + domain
	}
	return string(local[0]) + "•••" + domain
}

// clientIP extracts the real client IP from X-Forwarded-For or RemoteAddr.
// The service runs behind a trusted gateway proxy that appends the connecting
// IP as the LAST comma-separated hop.  Leftmost values are attacker-controlled
// and MUST NOT be trusted for rate-limiting or security decisions.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		return strings.TrimSpace(parts[len(parts)-1])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// renderError writes a plain-text HTTP error response.
func renderError(w http.ResponseWriter, code int, msg string) {
	http.Error(w, msg, code)
}

// renderPage renders a named page with the given data, writing the status code first.
func (s *WebServer) renderPage(w http.ResponseWriter, r *http.Request, code int, page string, data PageData) {
	if data.AssetVersion == "" {
		data.AssetVersion = web.AssetVersion
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// HTML must not be cached long — it embeds the asset version query string.
	w.Header().Set("Cache-Control", "no-store")
	setPageSecurityHeaders(w.Header(), s.cfg, data.Brand.LogoURL)
	w.WriteHeader(code)
	if err := s.renderer.Render(w, page, data); err != nil {
		// Template rendering failed after headers sent — log and emit a comment.
		util.Log(r.Context()).WithError(err).Error("template render failed")
		_, _ = w.Write([]byte("<!-- render error -->"))
	}
}

// ---------------------------------------------------------------------------
// HandlePage — GET /c/{ref}
// ---------------------------------------------------------------------------

// HandlePage renders the appropriate checkout page for the session.
func (s *WebServer) HandlePage(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	session, err := s.business.GetSessionByRef(r.Context(), ref)
	if err != nil {
		if isNotFoundErr(err) {
			s.renderGone(w, r, nil, http.StatusNotFound, "not_found_title", "not_found_hint")
			return
		}
		util.Log(r.Context()).WithError(err).Error("checkout page: session lookup failed")
		s.renderGone(w, r, nil, http.StatusInternalServerError, "error_title", "error_hint")
		return
	}

	switch session.Status {
	case models.SessionStatusCompleted:
		data := s.pageDataFor(session, r)
		data.OneTap = nil
		data.RedirectURL = buildReturnURL(data.Brand, session.ReturnURL, ref, "completed")
		data.ReturnURL = data.RedirectURL
		if r.URL.Query().Get("skip") != "1" {
			// A changed number the payer may save: the automatic return
			// waits for their answer.
			if change := s.business.PendingPayerChange(r.Context(), session); change != nil {
				data.PayerChange = change
				data.RedirectURL = ""
			}
		}
		if data.RedirectURL != "" {
			if r.URL.Query().Get("receipt") != "1" {
				// Paid and nothing to ask: straight back to the product, which
				// confirms access from its own server. No receipt page and no
				// timed refresh in between (?receipt=1 still shows it).
				w.Header().Set("Cache-Control", "no-store")
				//nolint:gosec // G710: buildReturnURL only returns a partition-allowed origin.
				http.Redirect(w, r, data.RedirectURL, http.StatusSeeOther)
				return
			}
			data.RedirectURL = "" // a receipt asked for stays put
		}
		data.PaidAt = formatDate(session.ModifiedAt, data.Lang)
		if data.Reference == "" {
			data.Reference = shortRef(ref)
		}
		s.renderPage(w, r, http.StatusOK, "done", data)

	case models.SessionStatusExpired:
		// Safe return URL only — never echo amount/payer on an expired link.
		// Prefer sending the user back to the product so they can start a new session.
		s.renderGone(w, r, session, http.StatusOK, "gone_title", "gone_hint")

	case models.SessionStatusProcessing:
		s.renderProcessingPage(w, r, session)

	case models.SessionStatusFailed:
		if another := anotherParam(r); another != "" {
			s.renderPayAnother(w, r, session, another)
			return
		}
		session = s.business.RefreshPayerProfile(r.Context(), session)
		data := s.pageDataFor(session, r)
		data.Prompt = s.promptPageFor(r, session)
		data.FailureReason, data.FailureHint = failureCopy(data.Lang, session, data.Prompt != nil)
		if data.AllMethodsFailed {
			data.FailureReason, data.FailureHint = allFailedCopy(data.Lang, data.Methods)
		}
		s.renderPage(w, r, http.StatusOK, "pay", data)

	default: // pending
		if s.autoStartPending(w, r, session) {
			return
		}
		session = s.business.RefreshPayerProfile(r.Context(), session)
		data := s.pageDataFor(session, r)
		if r.URL.Query().Get("cancelled") == "1" {
			data.Notice = T(data.Lang, "cancelled_title")
		}
		s.renderPage(w, r, http.StatusOK, "pay", data)
	}
}

// renderProcessingPage renders the waiting/approve/opening page for a
// processing session. A direct attempt that has opened its provider page
// answers 303 straight to it (no checkout screen).
func (s *WebServer) renderProcessingPage(w http.ResponseWriter, r *http.Request, session *models.CheckoutSession) {
	ref := session.Ref
	// Once the prompt is over the payer may change the number or the
	// method (?another=); until then the waiting page stays.
	if another := anotherParam(r); another != "" &&
		(!s.business.PromptLive(session) || (another == anotherMethod && s.business.CanSwitch(session))) {
		s.renderPayAnother(w, r, session, another)
		return
	}
	returned := providerReturn(r)
	if !returned && autoStartAllowed(r) &&
		business.DirectOpening(session, s.publicBaseFor(session), s.defaultPublicBase()) {
		session = s.waitForProviderPage(r.Context(), session)
		if session.Status == models.SessionStatusCompleted || session.Status == models.SessionStatusFailed {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, s.sessionPath(session, ""), http.StatusSeeOther)
			return
		}
	}
	publicBase := s.publicBaseFor(session)
	fallbackBase := s.defaultPublicBase()
	if page, ok := business.DirectProviderPage(session, publicBase, fallbackBase); ok && !returned {
		// A direct start opened the provider's page: the payer goes straight
		// to it, no checkout screen.
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, page, http.StatusSeeOther)
		return
	}
	data := s.pageDataFor(session, r)
	data.PollURL = s.sessionPath(session, "/status")
	data.ReturnURL = buildReturnURL(data.Brand, session.ReturnURL, ref, "completed")
	data.Prompt = s.promptPageFor(r, session)
	data.Opening = !returned && business.DirectOpening(session, publicBase, fallbackBase)
	if returned {
		data.ProviderLeft = true
		if r.URL.Query().Get("cancelled") == "1" {
			data.ProviderCancelled = true
			if s.business.OtherWayAvailable(r.Context(), session) {
				data.OtherMethodURL = s.sessionPath(session, "?another="+anotherMethod)
			}
		}
		data.ProviderUnpaid = !data.ProviderCancelled && returnedUnpaid(r, session)
		// The way back to the provider is a second chance to pay: only
		// for a payer who left without paying, never while a payment is
		// being confirmed.
		if page, ok := session.Metadata["_redirect_url"].(string); ok && data.ProviderResume() &&
			business.IsExternalAuthRedirectAny(page, publicBase, fallbackBase) {
			data.ProviderURL = page
		}
		// A refresh stays on the return page: the session's own page
		// sends a direct start to the provider again.
		data.RefreshURL = returnRefreshURL(r, s.prefixForSession(session), ref)
	}
	if data.Opening || data.ProviderLeft {
		w.Header().Set("Cache-Control", "no-store")
	}
	s.renderPage(w, r, http.StatusOK, "confirm", data)
}

// autoStartAllowed is a bare pay-page visit: no chooser, another-way,
// cancelled/return or receipt query.
func autoStartAllowed(r *http.Request) bool {
	if r == nil || strings.HasSuffix(r.URL.Path, business.ReturnPathSuffix) {
		return false
	}
	q := r.URL.Query()
	return q.Get("choose") == "" && q.Get("another") == "" &&
		q.Get("cancelled") == "" && q.Get("skip") == "" && q.Get("receipt") == ""
}

// autoStartPending starts the configured, functionally available method for
// this payer on a bare GET of a pending session, using the browser's country
// for method availability. Card/hosted provider pages are waited for briefly
// so the browser can be sent directly to the provider (no pay-options page, no
// auto-submit form). Returns true when it handled the response.
func (s *WebServer) autoStartPending(
	w http.ResponseWriter, r *http.Request, session *models.CheckoutSession,
) bool {
	if !autoStartAllowed(r) {
		return false
	}
	country := business.DetectCountryFromHeaders(r.Header.Get)
	res, err := s.business.StartDirectFor(r.Context(), session.Ref, country)
	if err != nil {
		util.Log(r.Context()).WithError(err).WithField("session_ref", session.Ref).
			Warn("checkout page: automatic start failed; showing the page")
		return false
	}
	switch res.Outcome {
	case business.StartedPush, business.StartedCard, business.StartedHosted:
	default:
		return false
	}

	fresh, err := s.business.GetSessionByRef(r.Context(), session.Ref)
	if err != nil {
		util.Log(r.Context()).WithError(err).WithField("session_ref", session.Ref).
			Warn("checkout page: could not reload automatically started session")
		return false
	}
	if fresh.Status == models.SessionStatusCompleted {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, s.sessionPath(fresh, ""), http.StatusSeeOther)
		return true
	}
	if fresh.Status == models.SessionStatusFailed {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, s.sessionPath(fresh, ""), http.StatusSeeOther)
		return true
	}
	// renderProcessingPage waits briefly for a card/hosted provider page and
	// redirects straight to it, or renders the approve/opening state.
	s.renderProcessingPage(w, r, fresh)
	return true
}

// waitForProviderPage polls the session briefly until a started card/hosted
// provider reports its redirect URL, so the browser gets one redirect to the
// provider. On timeout the caller renders the opening interstitial.
func (s *WebServer) waitForProviderPage(
	ctx context.Context, session *models.CheckoutSession,
) *models.CheckoutSession {
	current := session
	if s.autoStartWait <= 0 {
		return current
	}
	deadline := time.Now().Add(s.autoStartWait)
	for current != nil && current.Status == models.SessionStatusProcessing {
		if _, ok := business.DirectProviderPage(current, s.publicBaseFor(current), s.defaultPublicBase()); ok {
			return current
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return current
		}
		timer := time.NewTimer(autoStartPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return current
		case <-timer.C:
		}
		fresh, err := s.business.GetSessionByRef(ctx, current.Ref)
		if err != nil {
			return current
		}
		current = fresh
	}
	return current
}

// providerReturn reports a request from the payer coming back from a
// provider's page: the return path, or its cancel link.
func providerReturn(r *http.Request) bool {
	return strings.HasSuffix(r.URL.Path, business.ReturnPathSuffix) || r.URL.Query().Get("cancelled") == "1"
}

// providerRouteDodo is the route of the provider whose return link always
// names the payment once there is one.
const providerRouteDodo = "dodo"

// returnedUnpaid reports that the provider sent the payer back without a
// payment being made. The return link is the payer's to edit, so this only
// chooses what the page says: the session's state never follows from it, and
// anything unclear counts as a payment being confirmed.
func returnedUnpaid(r *http.Request, session *models.CheckoutSession) bool {
	q := r.URL.Query()
	switch strings.ToLower(q.Get("status")) {
	case "cancelled", "canceled", "expired", "requires_payment_method":
		return true
	case "":
		// Dodo adds payment_id or subscription_id, and status, to every
		// return that has a payment behind it.
		route, _ := session.Metadata["_route"].(string)
		return route == providerRouteDodo && q.Get("payment_id") == "" && q.Get("subscription_id") == ""
	default:
		return false
	}
}

// returnRefreshURL is the page a returned payer is on, with what the
// provider said on it.
func returnRefreshURL(r *http.Request, prefix, ref string) string {
	u := prefix + "/c/" + ref
	if strings.HasSuffix(r.URL.Path, business.ReturnPathSuffix) {
		u += business.ReturnPathSuffix
	}
	keep := url.Values{}
	for _, key := range []string{"cancelled", "status", "payment_id", "subscription_id"} {
		if v := r.URL.Query().Get(key); v != "" {
			keep.Set(key, v)
		}
	}
	if len(keep) > 0 {
		u += "?" + keep.Encode()
	}
	return u
}

// renderPayAnother renders the pay page to change the number or the method
// of a payment whose prompt is over.
func (s *WebServer) renderPayAnother(w http.ResponseWriter, r *http.Request, session *models.CheckoutSession, another string) {
	session = s.business.RefreshPayerProfile(r.Context(), session)
	data := s.pageDataFor(session, r)
	lastContactID := ""
	if session.Metadata != nil {
		lastContactID, _ = session.Metadata["_contact_id"].(string)
	}
	applyAnother(&data, another, lastContactID)
	applyAnotherOneTap(data.OneTap, another)
	s.renderPage(w, r, http.StatusOK, "pay", data)
}

// renderGone renders the page for a link that cannot be paid (expired, not
// found, inactive, internal error). It never shows the amount or payer.
func (s *WebServer) renderGone(
	w http.ResponseWriter,
	r *http.Request,
	session *models.CheckoutSession,
	code int,
	titleKey, hintKey string,
) {
	brand := s.presentationFor(r, session)
	prefix := s.defaultPrefixForRequest(r)
	if session != nil {
		prefix = s.prefixForSession(session)
	}
	brand.LogoURL = prefixRelativeAsset(prefix, brand.LogoURL)
	data := PageData{
		Lang:         pickLang(r, brand.Locale),
		Prefix:       prefix,
		Brand:        brand,
		ThemeCSS:     themePath(brand, prefix),
		AssetVersion: web.AssetVersion,
	}
	if session != nil {
		data.ReturnURL = buildReturnURL(brand, session.ReturnURL, session.Ref, "expired")
	}
	data.GoneTitle = T(data.Lang, titleKey)
	data.GoneHint = T(data.Lang, hintKey)
	s.renderPage(w, r, code, "gone", data)
}

// allMethodsFailed reports a page whose every method's rail could not take
// this payment: no untried method is left to lead.
func allMethodsFailed(session *models.CheckoutSession, offered []MethodChoice) bool {
	failed := business.FailedRails(session)
	if len(offered) == 0 || len(failed) == 0 {
		return false
	}
	for _, c := range offered {
		if !slices.ContainsFunc(failed, func(k string) bool { return strings.EqualFold(k, c.Key) }) {
			return false
		}
	}
	return true
}

// allFailedCopy explains that none of the session's methods could take the
// payment: the payer may try one again or, where a card method is offered,
// pay by card.
func allFailedCopy(lang string, methods []MethodChoice) (string, string) {
	for _, m := range methods {
		if m.Card || m.Embed {
			return T(lang, "all_failed_title"), T(lang, "all_failed_card")
		}
	}
	return T(lang, "all_failed_title"), T(lang, "all_failed_retry")
}

// failureCopy returns the title and the explanation for a failed session,
// from the portable failure kind its provider reported. phone says the
// attempt was a phone approval prompt, whose copy talks of the phone and
// the PIN rather than a card where the two differ.
func failureCopy(lang string, session *models.CheckoutSession, phone bool) (string, string) {
	kind := business.FailureKind(session)
	if kind == business.FailureKindUnavailable {
		return T(lang, "failed_title"), T(lang, "provider_unavailable")
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v := T(lang, k); v != k {
				return v
			}
		}
		return ""
	}
	title, hint := pick("fail_title_"+kind, "failed_title"), pick("fail_"+kind, "fail_generic")
	if phone {
		title = pick("fail_title_"+kind+"_phone", "fail_title_"+kind, "failed_title")
		hint = pick("fail_"+kind+"_phone", "fail_"+kind, "fail_generic")
	}
	return title, hint
}

// formatDate renders a receipt timestamp (UTC; the page has no payer zone).
func formatDate(t time.Time, lang string) string {
	if t.IsZero() {
		return ""
	}
	t = t.UTC()
	if lang == "fr" {
		return t.Format("02/01/2006 15:04 UTC")
	}
	return t.Format("2 Jan 2006, 15:04 UTC")
}

// shortRef is the receipt reference shown when the product gave no order
// reference: enough of the session ref to quote to support.
func shortRef(ref string) string {
	const shown = 10
	if len(ref) > shown {
		return strings.ToUpper(ref[:shown])
	}
	return strings.ToUpper(ref)
}

// cancelURLFor is the page's "cancel and return" target: the merchant's
// cancel_url, else its return_url flagged cancelled, else nothing.
func cancelURLFor(brand business.Presentation, session *models.CheckoutSession, ref string) string {
	if session == nil {
		return ""
	}
	if session.CancelURL != "" {
		return buildReturnURL(brand, session.CancelURL, ref, "cancelled")
	}
	if session.ReturnURL != "" {
		return buildReturnURL(brand, session.ReturnURL, ref, "cancelled")
	}
	return ""
}

// ---------------------------------------------------------------------------
// HandlePay — POST /c/{ref}/pay
// ---------------------------------------------------------------------------

// HandlePay processes a payment form submission.
func (s *WebServer) HandlePay(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")

	if err := r.ParseForm(); err != nil {
		renderError(w, http.StatusBadRequest, "bad request")
		return
	}

	// CSRF check
	token := r.FormValue("csrf")
	if !VerifyCSRF(s.signingSecret(), ref, token) {
		renderError(w, http.StatusForbidden, "forbidden")
		return
	}

	in := business.PayInput{
		MethodKey:       r.FormValue("method"),
		PhoneNumber:     strings.TrimSpace(r.FormValue("phone")),
		ContactID:       strings.TrimSpace(r.FormValue("contact_id")),
		Amount:          r.FormValue("amount"),
		AmountChoice:    r.FormValue("amount_choice"),
		Email:           strings.TrimSpace(r.FormValue("email")),
		GuestEmail:      strings.TrimSpace(r.FormValue("email")),
		Name:            strings.TrimSpace(r.FormValue("name")),
		ClientIP:        clientIP(r),
		UserAgent:       r.UserAgent(),
		PaymentMethodID: strings.TrimSpace(r.FormValue("payment_method_id")),
		CustomerID:      strings.TrimSpace(r.FormValue("customer_id")),
	}
	// A signed-in payer's number for this payment only.
	if in.ContactID == business.OneOffContactID {
		in.PhoneNumber = strings.TrimSpace(r.FormValue("one_off_phone"))
	}
	// Encrypted card fields (browser AES-GCM) — never clear PAN.
	if enc := strings.TrimSpace(r.FormValue("encrypted_card_number")); enc != "" {
		in.Card = &business.EncryptedCardInput{
			EncryptedCardNumber:  enc,
			EncryptedExpiryMonth: strings.TrimSpace(r.FormValue("encrypted_expiry_month")),
			EncryptedExpiryYear:  strings.TrimSpace(r.FormValue("encrypted_expiry_year")),
			EncryptedCVV:         strings.TrimSpace(r.FormValue("encrypted_cvv")),
			Nonce:                strings.TrimSpace(r.FormValue("card_nonce")),
		}
	}
	// Saved card one-click: use profile token when form checkbox set.
	if r.FormValue("use_saved_card") == "1" && in.PaymentMethodID == "" {
		if session, err := s.business.GetSessionByRef(r.Context(), ref); err == nil && session.Prefill != nil {
			if pmd, _ := session.Prefill["paymentMethodId"].(string); pmd != "" {
				in.PaymentMethodID = pmd
			}
			if cus, _ := session.Prefill["providerCustomerId"].(string); cus != "" {
				in.CustomerID = cus
			}
		}
	}

	paid, payErr := s.business.Pay(r.Context(), ref, in)
	if payErr != nil {
		s.handlePayError(w, r, ref, payErr)
		return
	}

	// Success: cache device hints (method + optional phone locality) like Link.
	if in.MethodKey != "" || in.PhoneNumber != "" {
		country := business.InferCountryFromPhone(in.PhoneNumber)
		if country == "" {
			country = business.DetectCountryFromHeaders(r.Header.Get)
		}
		// A signed-in payer's typed number is for this payment only: it is
		// not remembered on the device either.
		hintPhone := in.PhoneNumber
		if in.ContactID == business.OneOffContactID || (paid != nil && paid.PayerProfileID != "") {
			hintPhone = ""
		}
		hints := business.GuestHints{
			Phone:   hintPhone,
			Method:  in.MethodKey,
			Country: country,
		}
		cookieVal := business.EncodeGuestHints(s.signingSecret(), hints)
		http.SetCookie(w, &http.Cookie{
			Name:     "co_hints",
			Value:    cookieVal,
			Path:     s.cookiePathFor(paid),
			MaxAge:   guestCookieMaxAge,
			HttpOnly: true,
			Secure:   true,
			SameSite: http.SameSiteLaxMode,
		})
	}

	//nolint:gosec // G710: ref is retrieved from the database; it is not user-controlled redirect input.
	http.Redirect(w, r, s.sessionPathForRef(r.Context(), ref, ""), http.StatusSeeOther)
}

// handlePayError maps business errors to HTTP responses for HandlePay.
// Error messages are localised via translation keys — the raw error text is
// never reflected to the page to prevent user-input leakage.
func (s *WebServer) handlePayError(w http.ResponseWriter, r *http.Request, ref string, payErr error) {
	switch {
	case errors.Is(payErr, business.ErrSessionGone):
		//nolint:gosec // G710: ref is retrieved from the database; not user-controlled redirect input.
		http.Redirect(w, r, s.sessionPathForRef(r.Context(), ref, ""), http.StatusSeeOther)
		return

	case errors.Is(payErr, business.ErrTooManyAttempts):
		s.reRenderPayWithError(w, r, ref, "too_many_attempts", http.StatusTooManyRequests)
		return

	case errors.Is(payErr, business.ErrCooldown):
		s.reRenderPayWithError(w, r, ref, "cooldown", http.StatusTooManyRequests)
		return

	case errors.Is(payErr, business.ErrPaymentInProgress):
		// A double tap (or a second tab) while the first prompt is live:
		// show the payer that prompt instead of an error.
		//nolint:gosec // G710: ref is retrieved from the database; not user-controlled redirect input.
		http.Redirect(w, r, s.sessionPathForRef(r.Context(), ref, ""), http.StatusSeeOther)
		return

	case errors.Is(payErr, business.ErrRailUnavailable):
		// The rail is now among the session's failed rails: the page
		// offers the next method first.
		s.reRenderPayWithError(w, r, ref, "fail_unavailable", http.StatusUnprocessableEntity)
		return

	case errors.Is(payErr, business.ErrMethodPhoneUnsupported):
		s.reRenderPayWithError(w, r, ref, "number_unsupported", http.StatusBadRequest)
		return

	case errors.Is(payErr, business.ErrUnknownMethod):
		s.reRenderPayWithError(w, r, ref, "bad_method", http.StatusBadRequest)
		return

	case errors.Is(payErr, business.ErrAmountPrecision):
		s.reRenderPayWithError(w, r, ref, "amount_whole_only", http.StatusBadRequest)
		return

	case errors.Is(payErr, business.ErrAmountRequired):
		s.reRenderPayWithError(w, r, ref, "amount_required", http.StatusBadRequest)
		return

	case errors.Is(payErr, business.ErrAmountOutOfRange):
		s.reRenderPayWithError(w, r, ref, "amount_out_of_range", http.StatusBadRequest)
		return

	case errors.Is(payErr, business.ErrContactRequired):
		s.reRenderPayWithError(w, r, ref, "contact_required", http.StatusBadRequest)
	case errors.Is(payErr, business.ErrContactNotOnProfile):
		s.reRenderPayWithError(w, r, ref, "contact_not_on_profile", http.StatusBadRequest)
	case errors.Is(payErr, business.ErrMethodNotAllowedForContact):
		s.reRenderPayWithError(w, r, ref, "method_not_allowed_contact", http.StatusBadRequest)
		return

	default:
		if isNotFoundErr(payErr) {
			renderError(w, http.StatusNotFound, "not found")
			return
		}
		s.reRenderPayWithError(w, r, ref, "failed_title", http.StatusInternalServerError)
	}
}

// reRenderPayWithError reloads the session and re-renders the pay page with a localised
// failure reason. msgKey is a translation key; it is resolved after the session's language
// is determined so the message always appears in the payer's language.
func (s *WebServer) reRenderPayWithError(w http.ResponseWriter, r *http.Request, ref, msgKey string, code int) {
	session, sessionErr := s.business.GetSessionByRef(r.Context(), ref)
	if sessionErr != nil || session == nil {
		renderError(w, code, "")
		return
	}
	data := s.pageDataFor(session, r)
	switch msgKey {
	case "amount_required", "amount_out_of_range", "amount_whole_only":
		keepPostedAmount(&data, r)
	}
	data.FailureReason = T(data.Lang, msgKey)
	data.FailureHint = ""
	if r.FormValue("contact_id") == business.OneOffContactID {
		// The typed number was refused: show its form again, open.
		applyAnotherOneTap(data.OneTap, anotherNumber)
		data.NumberInvalid = true
	}
	if msgKey == "fail_unavailable" && data.AllMethodsFailed {
		data.FailureReason, data.FailureHint = allFailedCopy(data.Lang, data.Methods)
	}
	s.renderPage(w, r, code, "pay", data)
}

// ---------------------------------------------------------------------------
// HandleStatus — GET /c/{ref}/status
// ---------------------------------------------------------------------------

// HandleStatus returns the session status as JSON for polling.
func (s *WebServer) HandleStatus(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")

	session, err := s.business.GetSessionByRef(r.Context(), ref)
	if err != nil {
		if isNotFoundErr(err) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}

	// GetSessionByRef already refreshed a live prompt; no second poll here.
	payload := map[string]any{
		"status": session.Status,
	}
	if session.Status == models.SessionStatusFailed {
		prefillLang := ""
		if session.Prefill != nil {
			prefillLang, _ = session.Prefill["language"].(string)
		}
		lang := pickLang(r, prefillLang)
		_, phone := s.business.PromptView(session)
		title, hint := failureCopy(lang, session, phone)
		payload["failure_reason"] = hint
		payload["failure_title"] = title
		payload["failure_kind"] = business.FailureKind(session)
		if business.ProviderUnavailable(session) {
			payload["failure_code"] = "provider_unavailable"
		}
	}
	if session.Status == models.SessionStatusProcessing || session.Status == models.SessionStatusPending {
		if remaining := time.Until(session.ExpiresAt); !session.ExpiresAt.IsZero() && remaining > 0 {
			payload["expires_in"] = int(remaining.Seconds())
		}
	}
	// A phone approval prompt: operator, number, countdown, resend.
	if session.Status == models.SessionStatusProcessing {
		if prompt := s.promptPageFor(r, session); prompt != nil {
			payload["prompt"] = promptPayload(prompt)
		}
	}
	// Surface next steps for embedded card (3DS URL, PIN/OTP) while processing.
	// Never emit our own pay.* URL as redirect_url — that loops confirm forever.
	if session.Status == models.SessionStatusProcessing && session.Metadata != nil {
		publicBase := s.publicBaseFor(session)
		if redirectURL, ok := session.Metadata["_redirect_url"].(string); ok && redirectURL != "" {
			if business.IsExternalAuthRedirectAny(redirectURL, publicBase, s.defaultPublicBase()) {
				payload["redirect_url"] = redirectURL
				kind, _ := session.Metadata[business.MetaRedirectKind].(string)
				if kind != business.RedirectKindPage {
					kind = business.RedirectKindAuth
				}
				payload["redirect_kind"] = kind
			}
		}
		if na, ok := session.Metadata["_next_action"].(string); ok && na != "" {
			if na == "redirect_url" && payload["redirect_url"] == nil {
				// No external target — ignore self/empty redirect next_action.
			} else {
				payload["next_action"] = na
			}
		}
		if note, ok := session.Metadata["_payment_instruction"].(string); ok && note != "" {
			payload["payment_instruction"] = note
		}
		// A provider whose JS collects the instrument on this page names
		// itself, its client-side key and its public options.
		if checkout := providerCheckoutFromMetadata(session.Metadata); checkout != nil {
			payload["provider"] = checkout.Provider
			payload["client_secret"] = checkout.ClientSecret
			if checkout.Options != nil {
				payload["client_options"] = checkout.Options
			}
		}
		if bt := bankTransferFromMetadata(session.Metadata); bt != nil {
			payload["bank_transfer"] = map[string]string{
				"bank_name":      bt.BankName,
				"account_number": bt.AccountNumber,
				"account_name":   bt.AccountName,
				"reference":      bt.Reference,
				"expires_at":     bt.ExpiresAt,
			}
		}
	}
	writeJSON(w, http.StatusOK, payload)
}

// HandleCardCrypto returns the AES-256 key for browser-side card encryption.
// Only the encryption key (not secret/client secrets) is exposed — same model as FW docs.
func (s *WebServer) HandleCardCrypto(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	if _, err := s.business.GetSessionByRef(r.Context(), ref); err != nil {
		if isNotFoundErr(err) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	key := s.cfg.ResolvedCardEncryptionKey()
	if key == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "card_encryption_not_configured",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"encryption_key": key,
		"algorithm":      "AES-GCM",
		"nonce_length":   "12",
	})
}

// HandleAuthorize accepts PIN / OTP / AVS for a processing card charge.
func (s *WebServer) HandleAuthorize(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	if err := r.ParseForm(); err != nil {
		renderError(w, http.StatusBadRequest, "bad request")
		return
	}
	token := r.FormValue("csrf")
	if !VerifyCSRF(s.signingSecret(), ref, token) {
		renderError(w, http.StatusForbidden, "forbidden")
		return
	}
	in := business.AuthorizeInput{
		Type:         strings.TrimSpace(r.FormValue("auth_type")),
		PIN:          strings.TrimSpace(r.FormValue("pin")),
		EncryptedPIN: strings.TrimSpace(r.FormValue("encrypted_pin")),
		Nonce:        strings.TrimSpace(r.FormValue("nonce")),
		OTP:          strings.TrimSpace(r.FormValue("otp")),
		City:         strings.TrimSpace(r.FormValue("avs_city")),
		Country:      strings.TrimSpace(r.FormValue("avs_country")),
		Line1:        strings.TrimSpace(r.FormValue("avs_line1")),
		Line2:        strings.TrimSpace(r.FormValue("avs_line2")),
		PostalCode:   strings.TrimSpace(r.FormValue("avs_postal_code")),
		State:        strings.TrimSpace(r.FormValue("avs_state")),
		// Token issued by the provider's JS on the confirm page.
		PaymentMethodID:  strings.TrimSpace(r.FormValue("payment_method_id")),
		SaveForRecurring: r.FormValue("recurring") == "true",
	}
	if _, err := s.business.Authorize(r.Context(), ref, in); err != nil {
		if isNotFoundErr(err) {
			renderError(w, http.StatusNotFound, "not found")
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "authorize_failed"})
		return
	}
	// Prefer redirect back to confirm page for form posts; JSON for XHR.
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, map[string]string{"status": "processing"})
		return
	}
	//nolint:gosec // G710: ref from path after session lookup
	http.Redirect(w, r, s.sessionPathForRef(r.Context(), ref, ""), http.StatusSeeOther)
}

// writeJSON writes a JSON response with the given status code.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ---------------------------------------------------------------------------
// HandleLink — GET /l/{ref}
// ---------------------------------------------------------------------------

// HandleLink spawns a session from a link and redirects to the session page.
func (s *WebServer) HandleLink(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.spawnLimiter.Allow(ip) {
		renderError(w, http.StatusTooManyRequests, "too many requests")
		return
	}

	ref := r.PathValue("ref")
	session, err := s.business.SpawnSession(r.Context(), ref)
	if err != nil {
		if errors.Is(err, business.ErrLinkUnusable) {
			s.renderGone(w, r, nil, http.StatusGone, "unusable_title", "unusable_hint")
			return
		}
		if isNotFoundErr(err) {
			s.renderGone(w, r, nil, http.StatusNotFound, "not_found_title", "not_found_hint")
			return
		}
		s.renderGone(w, r, nil, http.StatusInternalServerError, "error_title", "error_hint")
		return
	}

	//nolint:gosec // G710: session.Ref is generated by the database, not a user-supplied redirect target.
	http.Redirect(w, r, s.sessionPath(session, ""), http.StatusSeeOther)
}

// ---------------------------------------------------------------------------
// isNotFoundErr checks whether an error wraps gorm.ErrRecordNotFound.
// ---------------------------------------------------------------------------

func isNotFoundErr(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}
