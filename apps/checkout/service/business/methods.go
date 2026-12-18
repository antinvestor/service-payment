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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
)

// Method describes one renderable payment method and its prompt route hint.
//
// Availability (Link-style) is driven by:
//   - Currencies: ISO 4217 codes this method accepts (empty = all)
//   - Prefixes: E.164 country/network prefixes for MSISDN locality (e.g. "254")
//   - Countries: ISO 3166-1 alpha-2 country codes (e.g. "KE") for geo headers
//   - Redirect: provider-hosted page (legacy); prefer Embed for cards
//   - Embed: collect instrument on our page (one-click style for cards)
type Method struct {
	Key        string   `json:"key"`
	Name       string   `json:"name"`
	Route      string   `json:"route"`
	Prefixes   []string `json:"prefixes"`
	Currencies []string `json:"currencies"`
	Countries  []string `json:"countries"`
	// Redirect marks a provider-hosted page that collects the instrument
	// itself. Only such methods are offered to payers known by email alone.
	Redirect bool `json:"redirect"`
	Embed    bool `json:"embed"` // card form on pay.stawi.org
	// WholeAmounts marks rails that can only charge whole currency units.
	// Routes whose provider descriptor says so are always treated this way.
	WholeAmounts bool `json:"whole_amounts"`
	// MethodType is the portable instrument class (card, mobile_money, …).
	// Empty means "derive from the provider descriptor or the key".
	MethodType string `json:"method_type,omitempty"`
	// RequiresProductID marks providers that charge a catalog product, so a
	// session must carry product_id metadata to offer them.
	RequiresProductID bool `json:"requires_product_id,omitempty"`
	// Subscriptions marks providers that manage recurring billing themselves.
	Subscriptions bool `json:"subscriptions,omitempty"`
	// CapabilityURL is the integration's live collection capability
	// (collection.Capability, e.g. http://service-payment-pawapay/capability).
	// When set, where the method is offered follows it: its Localities are
	// refreshed from the provider account, narrowed by Currencies and
	// Countries when those are configured too. Without a live answer (none
	// yet, or older than CapabilityMaxAge) the method is not offered.
	CapabilityURL string `json:"capability_url,omitempty"`
	// Localities pair a country and its phone prefix with the currencies the
	// method collects there (from CapabilityURL).
	Localities []collection.Locality `json:"localities,omitempty"`
}

// IsEmbedded reports whether this method collects payment details on our domain.
func (m Method) IsEmbedded() bool {
	return m.Embed || (!m.Redirect && strings.EqualFold(m.Key, "card"))
}

// IsCard reports whether the method charges a card (embedded or hosted).
func (m Method) IsCard() bool {
	if m.MethodType != "" {
		return strings.EqualFold(m.MethodType, collection.PaymentMethodTypeCard)
	}
	if p, ok := collection.ProviderByRoute(m.Route); ok {
		return p.MethodType == collection.PaymentMethodTypeCard
	}
	return m.IsEmbedded() || strings.EqualFold(m.Key, "card")
}

// ResolvedMethodType returns the portable instrument class for the method.
func (m Method) ResolvedMethodType() string {
	if m.MethodType != "" {
		return strings.ToLower(m.MethodType)
	}
	if p, ok := collection.ProviderByRoute(m.Route); ok {
		return p.MethodType
	}
	if strings.EqualFold(m.Key, "card") {
		return collection.PaymentMethodTypeCard
	}
	return collection.PaymentMethodTypeMobileMoney
}

// MethodRegistry is the configured catalog of payment methods for this service.
type MethodRegistry struct {
	Methods []Method

	mu   sync.RWMutex
	live map[string]liveCapability // method key -> its last capability answer
	now  func() time.Time
}

// liveCapability is a method's last capability answer and when it came.
type liveCapability struct {
	localities []collection.Locality
	at         time.Time
}

// CapabilityMaxAge is how long a capability answer is used. Past it (the
// integration has not answered for that long) the method is not offered:
// a provider's account may have closed a market meanwhile.
const CapabilityMaxAge = time.Hour

// SetClock sets the clock capability ages are measured with (tests).
func (r *MethodRegistry) SetClock(now func() time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = now
}

func (r *MethodRegistry) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// current is the catalog with each capability method's live localities.
// A capability method is offered only from a live answer: never answered,
// empty, or older than CapabilityMaxAge, it is left out (its static
// prefixes and countries never stand in), and the other methods remain.
func (r *MethodRegistry) current() []Method {
	r.mu.RLock()
	defer r.mu.RUnlock()
	now := r.clock()
	out := make([]Method, 0, len(r.Methods))
	for _, m := range r.Methods {
		if m.CapabilityURL != "" {
			live, ok := r.live[m.Key]
			if !ok || len(live.localities) == 0 || now.Sub(live.at) > CapabilityMaxAge {
				continue
			}
			m.Localities = live.localities
		}
		out = append(out, m)
	}
	return out
}

// HasCapabilities reports whether any method follows a live capability.
func (r *MethodRegistry) HasCapabilities() bool {
	for _, m := range r.Methods {
		if m.CapabilityURL != "" {
			return true
		}
	}
	return false
}

// CapabilityFetcher reads an integration's collection capability.
type CapabilityFetcher func(ctx context.Context, url string) (*collection.Capability, error)

// RefreshCapabilities reads every capability method's capability. A method
// whose capability cannot be read keeps its last answer until that is older
// than CapabilityMaxAge.
func (r *MethodRegistry) RefreshCapabilities(ctx context.Context, fetch CapabilityFetcher) {
	for _, m := range r.Methods {
		if m.CapabilityURL == "" {
			continue
		}
		capability, err := fetch(ctx, m.CapabilityURL)
		if err != nil {
			util.Log(ctx).WithError(err).WithField("method", m.Key).
				Warn("could not read the method's capability; keeping the last known")
			continue
		}
		locs := narrowLocalities(capability.Localities, m.Currencies, m.Countries)
		r.mu.Lock()
		if r.live == nil {
			r.live = map[string]liveCapability{}
		}
		r.live[m.Key] = liveCapability{localities: locs, at: r.clock()}
		r.mu.Unlock()
	}
}

// narrowLocalities keeps the localities (and their currencies) a method's
// configured currencies and countries allow; empty lists allow all.
func narrowLocalities(in []collection.Locality, currencies, countries []string) []collection.Locality {
	out := make([]collection.Locality, 0, len(in))
	for _, l := range in {
		if len(countries) > 0 && !containsFold(countries, l.Country) {
			continue
		}
		var curs []string
		for _, c := range l.Currencies {
			if len(currencies) == 0 || containsFold(currencies, c) {
				curs = append(curs, strings.ToUpper(c))
			}
		}
		if len(curs) == 0 || strings.TrimSpace(l.Prefix) == "" && strings.TrimSpace(l.Country) == "" {
			continue
		}
		out = append(out, collection.Locality{Country: strings.ToUpper(l.Country), Prefix: l.Prefix, Currencies: curs})
	}
	return out
}

// HTTPCapabilityFetcher reads capabilities with httpClient (its timeout
// bounds each read).
func HTTPCapabilityFetcher(httpClient *http.Client) CapabilityFetcher {
	return func(ctx context.Context, url string) (*collection.Capability, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, fmt.Errorf("capability request: %w", err)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("read capability: %w", err)
		}
		defer util.CloseAndLogOnError(ctx, resp.Body, "close capability body")
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("read capability: status %d", resp.StatusCode)
		}
		var capability collection.Capability
		if err = json.NewDecoder(io.LimitReader(resp.Body, maxCapabilityBody)).Decode(&capability); err != nil {
			return nil, fmt.Errorf("decode capability: %w", err)
		}
		return &capability, nil
	}
}

// maxCapabilityBody bounds a capability answer.
const maxCapabilityBody = 1 << 20

// methodFromProvider builds the default method entry for an integration.
func methodFromProvider(p collection.Provider) Method {
	return Method{
		Key:               p.MethodKey,
		Name:              p.Name,
		Route:             p.Route,
		Prefixes:          append([]string(nil), p.Prefixes...),
		Currencies:        append([]string(nil), p.Currencies...),
		Countries:         append([]string(nil), p.Countries...),
		Redirect:          p.Flow == collection.FlowRedirect,
		Embed:             p.Flow == collection.FlowEmbed,
		WholeAmounts:      p.WholeAmounts,
		MethodType:        p.MethodType,
		RequiresProductID: p.RequiresProductID,
		Subscriptions:     p.Subscriptions,
	}
}

// BuildMethodRegistry composes the method catalog from the enabled payment
// routes (CHECKOUT_ROUTES) and the optional CHECKOUT_METHODS override.
//
// Each enabled route contributes its provider descriptor's default method,
// in the order given. Entries in the override JSON replace the generated
// entry with the same key or add a new one (its route must be a known
// provider or one of the enabled routes). This keeps "what is deployed" a
// one-line list while the rails' currencies, countries and flows stay in
// code next to the integrations.
func BuildMethodRegistry(routesCSV, methodsJSON string) (*MethodRegistry, error) {
	var methods []Method
	seen := map[string]int{}
	derived := map[int]bool{} // positions still holding a route's derived method
	for _, raw := range strings.Split(routesCSV, ",") {
		route := strings.ToLower(strings.TrimSpace(raw))
		if route == "" {
			continue
		}
		p, ok := collection.ProviderByRoute(route)
		if !ok {
			return nil, fmt.Errorf("CHECKOUT_ROUTES: unknown payment route %q", route)
		}
		m := methodFromProvider(p)
		if _, dup := seen[m.Key]; dup {
			continue
		}
		seen[m.Key] = len(methods)
		derived[len(methods)] = true
		methods = append(methods, m)
	}
	if strings.TrimSpace(methodsJSON) != "" {
		var overrides []Method
		if err := json.Unmarshal([]byte(methodsJSON), &overrides); err != nil {
			return nil, fmt.Errorf("parse method registry: %w", err)
		}
		for _, o := range overrides {
			o.Key = strings.TrimSpace(o.Key)
			o.Route = strings.ToLower(strings.TrimSpace(o.Route))
			if o.Key == "" || o.Route == "" {
				return nil, errors.New("CHECKOUT_METHODS: every method needs a key and a route")
			}
			if p, ok := collection.ProviderByRoute(o.Route); ok {
				// Inherit what the override leaves unset. The descriptor's
				// name labels its own instrument class ("Card" for a card route),
				// so a method of another class on that route does not take it.
				if o.MethodType == "" {
					o.MethodType = p.MethodType
				}
				if o.Name == "" && strings.EqualFold(o.MethodType, p.MethodType) {
					o.Name = p.Name
				}
				o.WholeAmounts = o.WholeAmounts || p.WholeAmounts
				o.RequiresProductID = o.RequiresProductID || p.RequiresProductID
				o.Subscriptions = o.Subscriptions || p.Subscriptions
			}
			if idx, ok := seen[o.Key]; ok {
				methods[idx] = o
				delete(derived, idx)
				continue
			}
			// An entry for a listed route in the instrument class of that
			// route's derived method takes the derived method's place, so a
			// deployment naming the method its products ask for (e.g.
			// mobile_money on pawapay) does not also offer it as the route's key.
			if idx, ok := derivedFor(methods, seen, derived, o); ok {
				delete(seen, methods[idx].Key)
				delete(derived, idx)
				seen[o.Key] = idx
				methods[idx] = o
				continue
			}
			seen[o.Key] = len(methods)
			methods = append(methods, o)
		}
	}
	for i := range methods {
		if methods[i].Name == "" {
			methods[i].Name = defaultMethodName(methods[i])
		}
	}
	if len(methods) == 0 {
		return nil, errors.New("method registry is empty: set CHECKOUT_ROUTES or CHECKOUT_METHODS")
	}
	return &MethodRegistry{Methods: methods}, nil
}

// derivedFor finds the method CHECKOUT_ROUTES derived for override o's
// route and instrument class, while no override has replaced it yet.
func derivedFor(methods []Method, seen map[string]int, derived map[int]bool, o Method) (int, bool) {
	p, ok := collection.ProviderByRoute(o.Route)
	if !ok || !strings.EqualFold(o.MethodType, p.MethodType) {
		return 0, false
	}
	idx, ok := seen[p.MethodKey]
	if !ok || !derived[idx] || methods[idx].Route != p.Route {
		return 0, false
	}
	return idx, true
}

// defaultMethodName labels a method configured without a name by its
// instrument class, or by its key when the class has no common name.
func defaultMethodName(m Method) string {
	switch m.ResolvedMethodType() {
	case collection.PaymentMethodTypeCard:
		return "Card"
	case collection.PaymentMethodTypeMobileMoney:
		return "Mobile Money"
	case collection.PaymentMethodTypeBankTransfer:
		return "Bank transfer"
	default:
		return m.Key
	}
}

// MethodFilter is the Link-style context used to decide which methods appear
// and which one is preselected.
//
// Preselect priority (highest first):
//  1. Cached / previously used method (profile clue or guest cookie)
//  2. Phone MSISDN locality (prefix match)
//  3. Country / geo locality
//  4. First non-redirect method, else first available
//
// Availability is the intersection of:
//   - global registry
//   - partition allowlist (if configured)
//   - session restriction (merchant per-session methods[])
//   - currency
//   - locality when signals exist (universal methods without locality
//     constraints always remain, e.g. card)
//
// Phone contacts override session restriction for matching local phone rails:
// if Phones/Phone include an MSISDN that matches a method's prefix/country,
// that phone method is offered even when the merchant only listed e.g. "card".
// Partition allowlist and currency still apply.
type MethodFilter struct {
	Currency           string
	Amount             string   // decimal session amount; "" when not yet known (variable)
	Phone              string   // E.164 or national digits (primary / preferred)
	Phones             []string // all contact MSISDNs (preferred first when possible)
	Country            string   // ISO 3166-1 alpha-2
	SessionRestriction []string // CreateCheckoutSession methods[]
	PartitionAllowlist []string // partition-configured method keys
	ClueMethod         string   // profile lastProvider / lastMethod
	GuestMethod        string   // device cookie last method
	// HasProductID reports whether the session carries a provider product
	// reference; methods that require one are hidden otherwise.
	HasProductID bool
	// Avoid are the methods whose rail failed to take this payment (no
	// channel, operator closed; FailedRails): they rank below every method
	// not yet tried and are never preselected while one of those is
	// offered, so the next method in the chain leads.
	Avoid []string
}

// MethodResolution is the filtered, ordered method list plus the preselected key.
type MethodResolution struct {
	Available []Method
	Selected  Method
	// Reason documents why Selected was chosen (tests / observability).
	Reason string
}

// ParseMethodRegistry parses the CHECKOUT_METHODS config JSON.
func ParseMethodRegistry(raw string) (*MethodRegistry, error) {
	var methods []Method
	if err := json.Unmarshal([]byte(raw), &methods); err != nil {
		return nil, fmt.Errorf("parse method registry: %w", err)
	}
	if len(methods) == 0 {
		return nil, errors.New("method registry is empty")
	}
	return &MethodRegistry{Methods: methods}, nil
}

// PartitionAllowlists maps partition ID → allowed method keys.
// Special key "*" is the default allowlist when a partition has no entry.
type PartitionAllowlists map[string][]string

// ParsePartitionAllowlists parses CHECKOUT_PARTITION_METHODS JSON.
// Format: {"partition-id": ["mpesa","card"], "*": ["card"]}
// Empty string returns an empty map (no partition filtering).
func ParsePartitionAllowlists(raw string) (PartitionAllowlists, error) {
	if strings.TrimSpace(raw) == "" {
		return PartitionAllowlists{}, nil
	}
	var m map[string][]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, fmt.Errorf("parse partition method allowlists: %w", err)
	}
	out := make(PartitionAllowlists, len(m))
	for k, v := range m {
		out[strings.TrimSpace(k)] = v
	}
	return out, nil
}

// ForPartition returns the allowlist for a partition, falling back to "*".
// A nil return means "no partition restriction".
func (p PartitionAllowlists) ForPartition(partitionID string) []string {
	if len(p) == 0 {
		return nil
	}
	if partitionID != "" {
		if keys, ok := p[partitionID]; ok {
			return keys
		}
	}
	if keys, ok := p["*"]; ok {
		return keys
	}
	return nil
}

// Get returns the method for a key, or false.
func (r *MethodRegistry) Get(key string) (Method, bool) {
	for _, m := range r.current() {
		if m.Key == key {
			return m, true
		}
	}
	return Method{}, false
}

// IsCardMethod reports whether the method is card (embedded or hosted card).
func IsCardMethod(m Method) bool {
	return m.IsCard()
}

// FilterMethodsForContactKind enforces product rule:
//   - email contact → card, and provider-hosted pages (the provider asks for
//     the phone or bank details itself)
//   - phone contact → mobile money and/or card (whatever is already available)
//   - unknown → no change
func FilterMethodsForContactKind(methods []Method, kind contactKind) []Method {
	if kind == contactKindUnknown || len(methods) == 0 {
		return methods
	}
	if kind == contactKindEmail {
		var out []Method
		for _, m := range methods {
			if MethodAllowedForContact(m, kind) {
				out = append(out, m)
			}
		}
		return out
	}
	// phone: keep all resolved methods (card + local MoMo rails).
	return methods
}

// MethodAllowedForContact reports whether method may charge with the given contact kind.
func MethodAllowedForContact(m Method, kind contactKind) bool {
	if kind == contactKindEmail {
		return IsCardMethod(m) || m.Redirect
	}
	// phone or unknown: any method in the catalog resolution is fine.
	return true
}

// Available is a thin wrapper kept for backward-compatible call sites/tests.
// Prefer Resolve for full Link-style selection.
func (r *MethodRegistry) Available(restriction []string, currency ...string) []Method {
	cur := ""
	if len(currency) > 0 {
		cur = currency[0]
	}
	res := r.Resolve(MethodFilter{
		Currency:           cur,
		SessionRestriction: restriction,
	})
	return res.Available
}

// Resolve filters and ranks methods for a checkout session (one-click style).
func (r *MethodRegistry) Resolve(f MethodFilter) MethodResolution {
	phones := collectPhones(f.Phone, f.Phones)
	phone := ""
	if len(phones) > 0 {
		phone = phones[0]
	}
	country := strings.ToUpper(strings.TrimSpace(f.Country))
	if country == "" {
		// Prefer country inferred from any contact phone (first match wins).
		for _, p := range phones {
			if c := InferCountryFromPhone(p); c != "" {
				country = c
				break
			}
		}
	}
	currency := strings.ToUpper(strings.TrimSpace(f.Currency))

	// Session restriction is relaxed for phone-local methods when contacts
	// include matching MSISDNs — otherwise PreferCard-only sessions hide MoMo.
	sessionKeys := cleanKeys(f.SessionRestriction)
	partitionKeys := cleanKeys(f.PartitionAllowlist)
	// Only the payer's own profile contacts (Phones) relax the merchant's
	// restriction; a typed or cookie phone (Phone) ranks but never widens.
	catalog := r.current()
	phoneLocalKeys := phoneLocalMethodKeys(catalog, collectPhones("", f.Phones), "", currency, partitionKeys)
	effectiveSession := sessionKeys
	if len(phoneLocalKeys) > 0 && len(sessionKeys) > 0 {
		effectiveSession = unionKeys(sessionKeys, phoneLocalKeys)
	}
	allowed := func(m Method) bool {
		return methodInList(effectiveSession, m) && methodInList(partitionKeys, m)
	}
	if len(effectiveSession) > 0 && len(partitionKeys) > 0 && !anyMethod(catalog, allowed) {
		// The merchant's methods and the partition's allowlist share nothing:
		// offer nothing rather than everything.
		return MethodResolution{Reason: "allowlists_disjoint"}
	}
	hasLocality := len(phones) > 0 || country != ""

	var available []Method
	for _, m := range catalog {
		if !allowed(m) {
			continue
		}
		if !MethodAcceptsCurrency(m, currency) || !MethodAcceptsAmount(m, f.Amount) {
			continue
		}
		if m.RequiresProductID && !f.HasProductID {
			continue
		}
		// When locality is known, drop methods that declare a locality and do
		// not match — keep universal methods (no prefixes and no countries).
		// Match against any contact phone, not only the preferred one.
		if hasLocality && !methodMatchesAnyLocality(m, phones, country) && !methodIsUniversal(m) {
			continue
		}
		if !localityAccepts(m, phones, country, currency) {
			continue
		}
		available = append(available, m)
	}

	// Traveler fallback: if locality wiped the list, re-open currency/allowlist set.
	if len(available) == 0 && hasLocality {
		for _, m := range catalog {
			if !allowed(m) {
				continue
			}
			if !MethodAcceptsCurrency(m, currency) || !MethodAcceptsAmount(m, f.Amount) {
				continue
			}
			// Never a rail whose locality for this payer cannot take the
			// currency (a Ghanaian number in UGX): it would fail at the provider.
			if !localityAccepts(m, phones, country, currency) {
				continue
			}
			if m.RequiresProductID && !f.HasProductID {
				continue
			}
			available = append(available, m)
		}
	}

	if len(available) == 0 {
		return MethodResolution{}
	}

	available = rankMethods(available, f.ClueMethod, f.GuestMethod, phone, country)
	available = avoidLast(available, f.Avoid)
	if allAvoided(available, f.Avoid) {
		// Every method failed to take this payment: none is chosen for the
		// payer, who picks the one to try again (the page leads with its
		// other ways to pay).
		return MethodResolution{Available: available, Reason: "all_unavailable"}
	}
	selected, reason := preselect(available, f.ClueMethod, f.GuestMethod, phone, country)
	if containsFold(f.Avoid, selected.Key) && !containsFold(f.Avoid, available[0].Key) {
		selected, reason = available[0], "next_after_unavailable"
	}
	return MethodResolution{
		Available: available,
		Selected:  selected,
		Reason:    reason,
	}
}

// MethodForPay validates a submitted method key against the same resolution
// the pay page used, so a crafted POST cannot pick a rail the page would not
// have offered (partition allowlist, currency, amount, locality, product).
func (r *MethodRegistry) MethodForPay(f MethodFilter, key string) (Method, error) {
	key = strings.TrimSpace(key)
	if _, ok := r.Get(key); !ok {
		return Method{}, fmt.Errorf("%w: %s", ErrUnknownMethod, key)
	}
	res := r.Resolve(f)
	for _, m := range res.Available {
		if !strings.EqualFold(m.Key, key) {
			continue
		}
		// The page may offer a rail for any of the payer's numbers; the
		// number typed for this payment is the one charged.
		if !methodServesNumber(m, f.Phone, f.Currency) {
			return Method{}, fmt.Errorf("%w: %s cannot charge this number in %s", ErrMethodPhoneUnsupported, key, f.Currency)
		}
		return m, nil
	}
	method, _ := r.Get(key)
	switch {
	case !MethodAcceptsCurrency(method, f.Currency):
		return Method{}, fmt.Errorf("%w: %s cannot collect %s", ErrMethodCurrencyUnsupported, key, f.Currency)
	case !methodServesNumber(method, f.Phone, f.Currency):
		return Method{}, fmt.Errorf("%w: %s cannot charge this number in %s", ErrMethodPhoneUnsupported, key, f.Currency)
	case !MethodAcceptsAmount(method, f.Amount):
		return Method{}, fmt.Errorf("%w: %s cannot charge %s", ErrMethodAmountUnsupported, key, f.Amount)
	case method.RequiresProductID && !f.HasProductID:
		return Method{}, fmt.Errorf("%w: %s needs a product reference", ErrUnknownMethod, key)
	default:
		return Method{}, fmt.Errorf("%w: %s is not offered for this session", ErrUnknownMethod, key)
	}
}

// collectPhones normalizes primary + extra MSISDNs (deduped, preferred first).
func collectPhones(primary string, extra []string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		p := normalizePhone(raw)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	add(primary)
	for _, e := range extra {
		add(e)
	}
	return out
}

// phoneLocalMethodKeys returns registry method keys that are non-universal
// phone/MoMo rails matching any contact MSISDN (or inferred country), and that
// pass currency + partition filters. Used to auto-enable local phone methods
// when the payer has phone contacts.
func phoneLocalMethodKeys(
	methods []Method,
	phones []string,
	country, currency string,
	partitionAllow []string,
) []string {
	if len(phones) == 0 && country == "" {
		return nil
	}
	var keys []string
	for _, m := range methods {
		if methodIsUniversal(m) {
			continue // card etc. already available via session/default
		}
		if !methodMatchesAnyLocality(m, phones, country) {
			continue
		}
		if !MethodAcceptsCurrency(m, currency) || !localityAccepts(m, phones, country, currency) {
			continue
		}
		if !methodInList(partitionAllow, m) {
			continue
		}
		keys = append(keys, m.Key)
	}
	return keys
}

func methodMatchesAnyLocality(m Method, phones []string, country string) bool {
	if len(m.Localities) > 0 {
		served, _ := servingLocalities(m, phones, country)
		return len(served) > 0
	}
	for _, p := range phones {
		if methodMatchesPhone(m, p) {
			return true
		}
		// Infer country from each phone when explicit country missing.
		if country == "" {
			if methodMatchesCountry(m, InferCountryFromPhone(p)) {
				return true
			}
		}
	}
	if country != "" && methodMatchesCountry(m, country) {
		return true
	}
	return false
}

func unionKeys(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	var out []string
	for _, k := range a {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "" || seen[lk] {
			continue
		}
		seen[lk] = true
		out = append(out, strings.TrimSpace(k))
	}
	for _, k := range b {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "" || seen[lk] {
			continue
		}
		seen[lk] = true
		out = append(out, strings.TrimSpace(k))
	}
	return out
}

// Preselect is kept for tests; uses the same ranking rules as Resolve.
func Preselect(methods []Method, clueKey, phoneNumber string) Method {
	if len(methods) == 0 {
		return Method{}
	}
	phone := normalizePhone(phoneNumber)
	selected, _ := preselect(methods, clueKey, "", phone, InferCountryFromPhone(phone))
	return selected
}

func preselect(methods []Method, clueKey, guestKey, phone, country string) (Method, string) {
	if len(methods) == 0 {
		return Method{}, "empty"
	}
	// 1) The payer's phone: a push rail that serves the number comes first,
	//    with that number, ahead of anything used before on another rail
	//    (owner rule: mobile money on the payer's own number is the default
	//    where a rail serves its country). Among such rails the one used
	//    last wins.
	if phone != "" {
		var local []Method
		for _, m := range methods {
			if !m.Redirect && methodMatchesPhone(m, phone) {
				local = append(local, m)
			}
		}
		if len(local) > 0 {
			if m, ok := findMethod(local, clueKey); ok && clueKey != "" {
				return m, "cached_profile"
			}
			if m, ok := findMethod(local, guestKey); ok && guestKey != "" {
				return m, "cached_device"
			}
			return local[0], "location_phone"
		}
	}
	// 2) Cached profile clue ("last used")
	if clueKey != "" {
		if m, ok := findMethod(methods, clueKey); ok {
			return m, "cached_profile"
		}
	}
	// 3) Guest device cookie
	if guestKey != "" {
		if m, ok := findMethod(methods, guestKey); ok {
			return m, "cached_device"
		}
	}
	// 4) Country geo
	if country != "" {
		for _, m := range methods {
			if methodMatchesCountry(m, country) {
				return m, "location_country"
			}
		}
	}
	// 5) Prefer embedded card (universal), then non-redirect local rails, else first
	for _, m := range methods {
		if m.IsEmbedded() {
			return m, "default_embed_card"
		}
	}
	for _, m := range methods {
		if !m.Redirect {
			return m, "default_local"
		}
	}
	return methods[0], "default_first"
}

func rankMethods(methods []Method, clue, guest, phone, country string) []Method {
	score := func(m Method) int {
		s := 0
		if clue != "" && strings.EqualFold(m.Key, clue) {
			s += 100
		}
		if guest != "" && strings.EqualFold(m.Key, guest) {
			s += 80
		}
		// A push rail serving the payer's number outranks any cached
		// method on another rail (see preselect).
		if phone != "" && !m.Redirect && methodMatchesPhone(m, phone) {
			s += 200
		} else if phone != "" && methodMatchesPhone(m, phone) {
			s += 40
		}
		if country != "" && methodMatchesCountry(m, country) {
			s += 30
		}
		// Prefer embedded card over redirect/hosted when tied.
		if m.IsEmbedded() {
			s += 15
		}
		if m.Redirect {
			s--
		}
		return s
	}
	out := make([]Method, len(methods))
	copy(out, methods)
	for i := 1; i < len(out); i++ {
		j := i
		for j > 0 && score(out[j]) > score(out[j-1]) {
			out[j], out[j-1] = out[j-1], out[j]
			j--
		}
	}
	return out
}

// avoidLast moves the avoided methods to the end, keeping the order of the
// rest and of the avoided ones among themselves.
func avoidLast(methods []Method, avoid []string) []Method {
	if len(avoid) == 0 {
		return methods
	}
	out := make([]Method, 0, len(methods))
	var avoided []Method
	for _, m := range methods {
		if containsFold(avoid, m.Key) {
			avoided = append(avoided, m)
			continue
		}
		out = append(out, m)
	}
	return append(out, avoided...)
}

// allAvoided reports whether every method is one to avoid.
func allAvoided(methods []Method, avoid []string) bool {
	if len(avoid) == 0 {
		return false
	}
	for _, m := range methods {
		if !containsFold(avoid, m.Key) {
			return false
		}
	}
	return true
}

func findMethod(methods []Method, key string) (Method, bool) {
	for _, m := range methods {
		if strings.EqualFold(m.Key, key) {
			return m, true
		}
	}
	return Method{}, false
}

// MethodAcceptsCurrency is the currency rule shared by the pay page and Pay:
// a method with a currency list only accepts those currencies; a method with
// no list, or a session with no currency, is unrestricted.
func MethodAcceptsCurrency(m Method, currency string) bool {
	currency = strings.TrimSpace(currency)
	if currency == "" || (len(m.Currencies) == 0 && len(m.Localities) == 0) {
		return true
	}
	return methodSupportsCurrency(m, currency)
}

// RequiresWholeAmount reports whether the method can only charge whole units.
func (m Method) RequiresWholeAmount() bool {
	return m.WholeAmounts || collection.RouteRequiresWholeAmount(m.Route)
}

// MethodAcceptsAmount is the amount rule shared by the pay page and Pay: a
// whole-units rail cannot collect an amount with a fractional part. An empty
// or unparsable amount is not restricted here (Pay validates amounts).
func MethodAcceptsAmount(m Method, amount string) bool {
	if !m.RequiresWholeAmount() || strings.TrimSpace(amount) == "" {
		return true
	}
	_, nanos, err := ParseAmount(amount)
	if err != nil {
		return true
	}
	return nanos == 0
}

func methodSupportsCurrency(m Method, currency string) bool {
	if len(m.Localities) > 0 {
		for _, l := range m.Localities {
			if containsFold(l.Currencies, currency) {
				return true
			}
		}
		return false
	}
	for _, c := range m.Currencies {
		if strings.EqualFold(c, currency) {
			return true
		}
	}
	return false
}

func methodIsUniversal(m Method) bool {
	return len(m.Prefixes) == 0 && len(m.Countries) == 0 && len(m.Localities) == 0
}

// localityAccepts pairs currency with the payer's locality on a method with
// localities: some locality serving the payer (see servingLocalities) must
// collect the currency, so a Ghanaian number is not offered a rail in a
// currency it collects only in another country, and a US number is not
// offered pawaPay because DRC collects USD. Only a payer with no number and
// no country is matched against every locality.
func localityAccepts(m Method, phones []string, country, currency string) bool {
	if len(m.Localities) == 0 || strings.TrimSpace(currency) == "" {
		return true
	}
	served, known := servingLocalities(m, phones, country)
	if !known {
		served = m.Localities
	}
	for _, l := range served {
		if containsFold(l.Currencies, currency) {
			return true
		}
	}
	return false
}

// servingLocalities are the localities of m that serve the payer. Numbers
// take precedence: when any is known, only the localities serving one of
// them count (by calling prefix, or by the country the number infers for a
// locality without a prefix) and the country is ignored, since the rail
// charges a number. With no number, the localities of the payer's country
// count. known reports whether the payer gave a number or a country.
func servingLocalities(m Method, phones []string, country string) (served []collection.Locality, known bool) {
	country = strings.TrimSpace(country)
	if len(phones) == 0 && country == "" {
		return nil, false
	}
	for _, l := range m.Localities {
		if len(phones) > 0 {
			if localityServesAnyPhone(l, phones) {
				served = append(served, l)
			}
			continue
		}
		if strings.EqualFold(l.Country, country) {
			served = append(served, l)
		}
	}
	return served, true
}

func localityServesAnyPhone(l collection.Locality, phones []string) bool {
	for _, p := range phones {
		if prefixMatches(l.Prefix, p) {
			return true
		}
		if strings.TrimSpace(l.Prefix) == "" && l.Country != "" && strings.EqualFold(l.Country, InferCountryFromPhone(p)) {
			return true
		}
	}
	return false
}

// methodServesNumber reports whether a method with localities can charge
// phone in currency; a method without localities, or no phone, is not
// restricted here.
func methodServesNumber(m Method, phone, currency string) bool {
	phone = normalizePhone(phone)
	if phone == "" || len(m.Localities) == 0 {
		return true
	}
	return localityAccepts(m, []string{phone}, "", currency)
}

func prefixMatches(prefix, phone string) bool {
	prefix = strings.TrimPrefix(strings.TrimSpace(prefix), "+")
	return prefix != "" && phone != "" && strings.HasPrefix(phone, prefix)
}

func methodMatchesPhone(m Method, phone string) bool {
	for _, p := range m.Prefixes {
		if prefixMatches(p, phone) {
			return true
		}
	}
	for _, l := range m.Localities {
		if prefixMatches(l.Prefix, phone) {
			return true
		}
	}
	return false
}

func methodMatchesCountry(m Method, country string) bool {
	if country == "" {
		return false
	}
	for _, c := range m.Countries {
		if strings.EqualFold(c, country) {
			return true
		}
	}
	for _, l := range m.Localities {
		if strings.EqualFold(l.Country, country) {
			return true
		}
	}
	return false
}

func normalizePhone(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "+")
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeTypedPhone turns a number a payer typed into international
// digits for the rail that will collect it: "+254 712 345 678", "00254…"
// and the local "0712 345 678" all become "254712345678". A local number
// takes the rail's dialling prefix for the session currency (or its only
// prefix); without one it is left as typed digits.
func NormalizeTypedPhone(raw string, m Method, currency string) string {
	digits := normalizePhone(raw)
	if strings.HasPrefix(digits, "00") {
		return strings.TrimPrefix(digits, "00")
	}
	if strings.HasPrefix(strings.TrimSpace(raw), "+") || !strings.HasPrefix(digits, "0") {
		return digits
	}
	prefix := dialPrefixFor(m, currency)
	if prefix == "" {
		return digits
	}
	return prefix + strings.TrimLeft(digits, "0")
}

// dialPrefixFor is the dialling prefix a rail collects currency at: the
// locality for the currency, else the rail's only configured prefix.
func dialPrefixFor(m Method, currency string) string {
	for _, l := range m.Localities {
		if l.Prefix != "" && containsFold(l.Currencies, currency) {
			return normalizePhone(l.Prefix)
		}
	}
	if len(m.Prefixes) == 1 {
		return normalizePhone(m.Prefixes[0])
	}
	return ""
}

// InferCountryFromPhone maps common E.164 prefixes to ISO alpha-2.
func InferCountryFromPhone(phone string) string {
	phone = normalizePhone(phone)
	if phone == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(phone, "254"):
		return "KE"
	case strings.HasPrefix(phone, "255"):
		return "TZ"
	case strings.HasPrefix(phone, "256"):
		return "UG"
	case strings.HasPrefix(phone, "250"):
		return "RW"
	case strings.HasPrefix(phone, "260"):
		return "ZM"
	case strings.HasPrefix(phone, "233"):
		return "GH"
	case strings.HasPrefix(phone, "234"):
		return "NG"
	case strings.HasPrefix(phone, "267"):
		return "BW"
	case strings.HasPrefix(phone, "229"):
		return "BJ"
	case strings.HasPrefix(phone, "237"):
		return "CM"
	case strings.HasPrefix(phone, "225"):
		return "CI"
	case strings.HasPrefix(phone, "265"):
		return "MW"
	case strings.HasPrefix(phone, "228"):
		return "TG"
	case strings.HasPrefix(phone, "241"):
		return "GA"
	case strings.HasPrefix(phone, "242"):
		return "CG"
	case strings.HasPrefix(phone, "221"):
		return "SN"
	case strings.HasPrefix(phone, "223"):
		return "ML"
	case strings.HasPrefix(phone, "226"):
		return "BF"
	case strings.HasPrefix(phone, "27"):
		return "ZA"
	case strings.HasPrefix(phone, "1"):
		return "US"
	case strings.HasPrefix(phone, "44"):
		return "GB"
	default:
		return ""
	}
}

// DetectCountryFromHeaders reads common edge geo headers.
func DetectCountryFromHeaders(getHeader func(string) string) string {
	if getHeader == nil {
		return ""
	}
	for _, h := range []string{
		"CF-IPCountry",
		"CloudFront-Viewer-Country",
		"X-Country-Code",
		"X-Geo-Country",
		"X-Appengine-Country",
	} {
		v := strings.ToUpper(strings.TrimSpace(getHeader(h)))
		if v == "" || v == "XX" || v == "T1" {
			continue
		}
		if len(v) == 2 {
			return v
		}
	}
	return ""
}

// methodInList reports whether an allowlist (session methods[] or the
// partition's keys) admits m: an empty list admits every method; an entry
// names a method key or an instrument class (card, mobile_money), so a
// product asking for "mobile_money" is offered every mobile money method
// the deployment runs, whichever provider carries it.
func methodInList(list []string, m Method) bool {
	if len(list) == 0 {
		return true
	}
	return containsFold(list, m.Key) || containsFold(list, m.ResolvedMethodType())
}

func anyMethod(methods []Method, ok func(Method) bool) bool {
	for _, m := range methods {
		if ok(m) {
			return true
		}
	}
	return false
}

func cleanKeys(keys []string) []string {
	var out []string
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

func containsFold(keys []string, key string) bool {
	for _, k := range keys {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}
