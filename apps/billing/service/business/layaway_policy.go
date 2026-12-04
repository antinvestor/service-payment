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
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"buf.build/gen/go/antinvestor/tenancy/connectrpc/go/v2/tenancy/v1/tenancyv1connect"
	tenancyv1 "buf.build/gen/go/antinvestor/tenancy/protocolbuffers/go/tenancy/v1"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"
)

// Partition (tenancy) property keys of the layaway policy (docs/layaway.md §2).
const (
	PropLayawayEnabled                = "billing_layaway_enabled"
	PropLayawayMinDepositPercent      = "billing_layaway_min_deposit_percent"
	PropLayawayMaxTermDays            = "billing_layaway_max_term_days"
	PropLayawayFrequencies            = "billing_layaway_frequencies"
	PropLayawayMaxInstalments         = "billing_layaway_max_instalments"
	PropLayawayDepositWindowHours     = "billing_layaway_deposit_window_hours"
	PropLayawayFlexible               = "billing_layaway_flexible"
	PropLayawayMinPaymentPercent      = "billing_layaway_min_payment_percent"
	PropLayawayGraceDays              = "billing_layaway_grace_days"
	PropLayawayReminderDays           = "billing_layaway_reminder_days"
	PropLayawayCancellationFeePercent = "billing_layaway_cancellation_fee_percent"
	PropLayawayCustomerCancel         = "billing_layaway_customer_cancel"
)

// Layaway frequencies.
const (
	LayawayWeekly      = "weekly"
	LayawayFortnightly = "fortnightly"
	LayawayMonthly     = "monthly"
)

// LayawayMissedOutcomeRefund is the only outcome of a plan that ends early
// in the first build (D6): the money paid, less any fee, is refunded.
const LayawayMissedOutcomeRefund = "refund"

// Errors of the layaway policy.
var (
	// ErrLayawayPolicy: a policy value is outside its bounds.
	ErrLayawayPolicy = errors.New("invalid layaway policy")
	// ErrLayawayPolicyUnavailable: the partition's policy could not be read
	// or written (tenancy unreachable).
	ErrLayawayPolicyUnavailable = errors.New("layaway policy unavailable")
	// ErrLayawayPolicyReadOnly: policy edits are not available here (no
	// tenancy service configured to write partition properties).
	ErrLayawayPolicyReadOnly = errors.New("layaway policy edits are not available")
	// ErrLayawayUnauthenticated: the call carries no authenticated caller.
	ErrLayawayUnauthenticated = errors.New("no authenticated caller")
	// ErrLayawayNoPartition: the caller's claims name no partition, whose
	// policy is the one read or edited.
	ErrLayawayNoPartition = errors.New("the caller's claims name no partition")
)

// intBound is the allowed range of an integer policy value.
type intBound struct{ min, max int }

func (b intBound) contains(v int) bool { return v >= b.min && v <= b.max }

// Bounds of the policy values (docs/layaway.md §2, "Bounds for edits").
//
//nolint:gochecknoglobals // immutable bounds table.
var (
	boundMinDeposit    = intBound{0, 90}
	boundMaxTerm       = intBound{7, 365}
	boundInstalments   = intBound{2, 24}
	boundDepositWindow = intBound{1, 168}
	boundMinPayment    = intBound{1, 100}
	boundGrace         = intBound{0, 30}
	boundReminderDay   = intBound{-14, 14}
	boundFee           = intBound{0, 50}
)

// maxReminderDays is how many reminder offsets a policy may set.
const maxReminderDays = 5

// LayawayPolicy is a partition's layaway offer, resolved: every value is
// set, from the partition's properties or the platform default.
type LayawayPolicy struct {
	Enabled                bool
	MinDepositPercent      int
	MaxTermDays            int
	Frequencies            []string
	MaxInstalments         int
	DepositWindowHours     int
	Flexible               bool
	MinPaymentPercent      int
	GraceDays              int
	ReminderDays           []int
	CancellationFeePercent int
	CustomerCancel         bool
}

// DefaultLayawayPolicy is the platform default: layaway off.
func DefaultLayawayPolicy() LayawayPolicy {
	return LayawayPolicy{
		Enabled:                false,
		MinDepositPercent:      20,
		MaxTermDays:            90,
		Frequencies:            []string{LayawayWeekly, LayawayFortnightly, LayawayMonthly},
		MaxInstalments:         12,
		DepositWindowHours:     48,
		Flexible:               true,
		MinPaymentPercent:      10,
		GraceDays:              7,
		ReminderDays:           []int{-3, 0, 1},
		CancellationFeePercent: 0,
		CustomerCancel:         true,
	}
}

// AllowsFrequency reports whether the policy offers frequency f.
func (p LayawayPolicy) AllowsFrequency(f string) bool { return slices.Contains(p.Frequencies, f) }

// LayawayPolicyPatch is an edit of a policy: only the fields set change.
type LayawayPolicyPatch struct {
	Enabled                *bool
	MinDepositPercent      *int
	MaxTermDays            *int
	Frequencies            []string // empty: unchanged
	MaxInstalments         *int
	DepositWindowHours     *int
	Flexible               *bool
	MinPaymentPercent      *int
	GraceDays              *int
	ReminderDays           []int // empty: unchanged
	CancellationFeePercent *int
	CustomerCancel         *bool
}

// Properties validates the patch against the edit bounds and returns the
// partition properties it writes: only the billing_layaway_* keys present.
//
//nolint:gocognit,cyclop // one bound check per field
func (p LayawayPolicyPatch) Properties() (map[string]any, error) {
	out := map[string]any{}
	checkInt := func(key, name string, v *int, b intBound) error {
		if v == nil {
			return nil
		}
		if !b.contains(*v) {
			return fmt.Errorf("%w: %s must be between %d and %d", ErrLayawayPolicy, name, b.min, b.max)
		}
		out[key] = *v
		return nil
	}
	for _, c := range []struct {
		key, name string
		v         *int
		b         intBound
	}{
		{PropLayawayMinDepositPercent, "min_deposit_percent", p.MinDepositPercent, boundMinDeposit},
		{PropLayawayMaxTermDays, "max_term_days", p.MaxTermDays, boundMaxTerm},
		{PropLayawayMaxInstalments, "max_instalments", p.MaxInstalments, boundInstalments},
		{PropLayawayDepositWindowHours, "deposit_window_hours", p.DepositWindowHours, boundDepositWindow},
		{PropLayawayMinPaymentPercent, "min_payment_percent", p.MinPaymentPercent, boundMinPayment},
		{PropLayawayGraceDays, "grace_days", p.GraceDays, boundGrace},
		{PropLayawayCancellationFeePercent, "cancellation_fee_percent", p.CancellationFeePercent, boundFee},
	} {
		if err := checkInt(c.key, c.name, c.v, c.b); err != nil {
			return nil, err
		}
	}
	if p.Enabled != nil {
		out[PropLayawayEnabled] = *p.Enabled
	}
	if p.Flexible != nil {
		out[PropLayawayFlexible] = *p.Flexible
	}
	if p.CustomerCancel != nil {
		out[PropLayawayCustomerCancel] = *p.CustomerCancel
	}
	if len(p.Frequencies) > 0 {
		freqs, ok := cleanFrequencies(p.Frequencies)
		if !ok {
			return nil, fmt.Errorf("%w: frequencies must be distinct values of weekly, fortnightly, monthly",
				ErrLayawayPolicy)
		}
		out[PropLayawayFrequencies] = strings.Join(freqs, ",")
	}
	if len(p.ReminderDays) > 0 {
		days, ok := cleanReminderDays(p.ReminderDays)
		if !ok {
			return nil, fmt.Errorf("%w: reminder_days must be at most %d distinct days between %d and %d",
				ErrLayawayPolicy, maxReminderDays, boundReminderDay.min, boundReminderDay.max)
		}
		parts := make([]string, len(days))
		for i, d := range days {
			parts[i] = strconv.Itoa(d)
		}
		out[PropLayawayReminderDays] = strings.Join(parts, ",")
	}
	return out, nil
}

// cleanFrequencies returns the frequencies in canonical order, or false
// when one is unknown or repeated.
func cleanFrequencies(in []string) ([]string, bool) {
	seen := map[string]bool{}
	for _, f := range in {
		f = strings.ToLower(strings.TrimSpace(f))
		switch f {
		case LayawayWeekly, LayawayFortnightly, LayawayMonthly:
		default:
			return nil, false
		}
		if seen[f] {
			return nil, false
		}
		seen[f] = true
	}
	out := make([]string, 0, len(seen))
	for _, f := range []string{LayawayWeekly, LayawayFortnightly, LayawayMonthly} {
		if seen[f] {
			out = append(out, f)
		}
	}
	return out, len(out) > 0
}

// cleanReminderDays returns the days sorted, or false when one is out of
// bounds or repeated, or there are too many.
func cleanReminderDays(in []int) ([]int, bool) {
	if len(in) == 0 || len(in) > maxReminderDays {
		return nil, false
	}
	seen := map[int]bool{}
	for _, d := range in {
		if !boundReminderDay.contains(d) || seen[d] {
			return nil, false
		}
		seen[d] = true
	}
	out := slices.Clone(in)
	sort.Ints(out)
	return out, true
}

// LayawayPolicyFromProperties resolves a partition's policy from its
// properties. A value that is missing keeps its default; one that is
// malformed or out of bounds keeps its default and is logged.
//
//nolint:gocognit,cyclop,funlen // one parse per property
func LayawayPolicyFromProperties(ctx context.Context, partitionID string, props map[string]any) LayawayPolicy {
	p := DefaultLayawayPolicy()
	warn := func(key string, raw any) {
		util.Log(ctx).WithField("partition_id", partitionID).WithField("property", key).
			WithField("value", fmt.Sprint(raw)).
			Warn("layaway policy: invalid partition property; using the default")
	}
	readBool := func(key string, dst *bool) {
		raw, ok := props[key]
		if !ok || raw == nil {
			return
		}
		if b, valid := propBool(raw); valid {
			*dst = b
			return
		}
		warn(key, raw)
	}
	readInt := func(key string, dst *int, b intBound) {
		raw, ok := props[key]
		if !ok || raw == nil {
			return
		}
		if v, valid := propInt(raw); valid && b.contains(v) {
			*dst = v
			return
		}
		warn(key, raw)
	}
	readBool(PropLayawayEnabled, &p.Enabled)
	readBool(PropLayawayFlexible, &p.Flexible)
	readBool(PropLayawayCustomerCancel, &p.CustomerCancel)
	readInt(PropLayawayMinDepositPercent, &p.MinDepositPercent, boundMinDeposit)
	readInt(PropLayawayMaxTermDays, &p.MaxTermDays, boundMaxTerm)
	readInt(PropLayawayMaxInstalments, &p.MaxInstalments, boundInstalments)
	readInt(PropLayawayDepositWindowHours, &p.DepositWindowHours, boundDepositWindow)
	readInt(PropLayawayMinPaymentPercent, &p.MinPaymentPercent, boundMinPayment)
	readInt(PropLayawayGraceDays, &p.GraceDays, boundGrace)
	readInt(PropLayawayCancellationFeePercent, &p.CancellationFeePercent, boundFee)

	if raw, ok := props[PropLayawayFrequencies]; ok && raw != nil {
		if freqs, valid := cleanFrequencies(propList(raw)); valid {
			p.Frequencies = freqs
		} else {
			warn(PropLayawayFrequencies, raw)
		}
	}
	if raw, ok := props[PropLayawayReminderDays]; ok && raw != nil {
		items := propList(raw)
		days := make([]int, 0, len(items))
		valid := len(items) > 0
		for _, it := range items {
			d, err := strconv.Atoi(strings.TrimSpace(it))
			if err != nil {
				valid = false
				break
			}
			days = append(days, d)
		}
		if cleaned, ok := cleanReminderDays(days); valid && ok {
			p.ReminderDays = cleaned
		} else {
			warn(PropLayawayReminderDays, raw)
		}
	}
	return p
}

// propBool reads a bool property (a bool, or "true"/"false").
func propBool(raw any) (bool, bool) {
	switch v := raw.(type) {
	case bool:
		return v, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		return b, err == nil
	default:
		return false, false
	}
}

// propInt reads a whole-number property (a number, or its decimal string).
func propInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case float64:
		if v != math.Trunc(v) || math.Abs(v) > math.MaxInt32 {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	case int64:
		return int(v), true
	case json.Number:
		n, err := strconv.Atoi(v.String())
		return n, err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	default:
		return 0, false
	}
}

// propList reads a list property: a comma-separated string or a list.
func propList(raw any) []string {
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		parts := strings.Split(v, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return parts
	case []any:
		out := make([]string, 0, len(v))
		for _, it := range v {
			switch iv := it.(type) {
			case string:
				out = append(out, strings.TrimSpace(iv))
			case float64:
				out = append(out, strconv.FormatFloat(iv, 'f', -1, 64))
			case json.Number:
				out = append(out, iv.String())
			default:
				out = append(out, fmt.Sprint(iv))
			}
		}
		return out
	default:
		return []string{fmt.Sprint(v)}
	}
}

// LayawayPolicySource reads and writes partitions' layaway policies.
type LayawayPolicySource interface {
	// LayawayPolicy resolves the partition's policy. An error means the
	// partition could not be read (ErrLayawayPolicyUnavailable).
	LayawayPolicy(ctx context.Context, partitionID string) (LayawayPolicy, error)
	// UpdateLayawayPolicy writes only the properties in props (the
	// billing_layaway_* keys) and returns the resolved policy after.
	UpdateLayawayPolicy(ctx context.Context, partitionID string, props map[string]any) (LayawayPolicy, error)
}

// StaticLayawayPolicySource gives every partition the same policy (no
// tenancy configured, and tests). Updates are refused.
type StaticLayawayPolicySource struct{ Policy LayawayPolicy }

// LayawayPolicy implements LayawayPolicySource.
func (s StaticLayawayPolicySource) LayawayPolicy(context.Context, string) (LayawayPolicy, error) {
	return s.Policy, nil
}

// UpdateLayawayPolicy implements LayawayPolicySource: not supported.
func (s StaticLayawayPolicySource) UpdateLayawayPolicy(context.Context, string, map[string]any) (LayawayPolicy, error) {
	return LayawayPolicy{}, fmt.Errorf("%w: no tenancy service configured", ErrLayawayPolicyReadOnly)
}

// PartitionUpdater writes partition properties through tenancy's
// UpdatePartition, which merges the given keys into the stored ones.
type PartitionUpdater interface {
	UpdatePartitionProperties(ctx context.Context, partitionID string, props map[string]any) (*tenancyv1.PartitionObject, error)
}

// TenancyPartitionUpdater is PartitionUpdater over the tenancy client.
type TenancyPartitionUpdater struct {
	Client tenancyv1connect.TenancyServiceClient
}

// UpdatePartitionProperties implements PartitionUpdater.
func (t TenancyPartitionUpdater) UpdatePartitionProperties(
	ctx context.Context, partitionID string, props map[string]any,
) (*tenancyv1.PartitionObject, error) {
	if t.Client == nil {
		return nil, errors.New("tenancy client not configured")
	}
	st, err := structpb.NewStruct(props)
	if err != nil {
		return nil, fmt.Errorf("partition properties: %w", err)
	}
	resp, err := t.Client.UpdatePartition(ctx, &tenancyv1.UpdatePartitionRequest{Id: partitionID, Properties: st})
	if err != nil {
		return nil, err
	}
	return resp.GetData(), nil
}

// TenancyLayawayPolicySource reads and writes the policy as tenancy
// partition properties. Unlike issuer details, a failed read is an error:
// a plan is never quoted or issued on defaults.
type TenancyLayawayPolicySource struct {
	Getter  PartitionGetter
	Updater PartitionUpdater
}

// LayawayPolicy implements LayawayPolicySource.
func (s TenancyLayawayPolicySource) LayawayPolicy(ctx context.Context, partitionID string) (LayawayPolicy, error) {
	if s.Getter == nil || strings.TrimSpace(partitionID) == "" {
		return LayawayPolicy{}, fmt.Errorf("%w: no partition", ErrLayawayPolicyUnavailable)
	}
	partition, err := s.Getter.GetPartition(ctx, partitionID)
	if err != nil {
		return LayawayPolicy{}, fmt.Errorf("%w: partition %s: %w", ErrLayawayPolicyUnavailable, partitionID, err)
	}
	if partition == nil {
		return LayawayPolicy{}, fmt.Errorf("%w: partition %s: tenancy returned no partition",
			ErrLayawayPolicyUnavailable, partitionID)
	}
	return LayawayPolicyFromProperties(ctx, partitionID, partition.GetProperties().AsMap()), nil
}

// UpdateLayawayPolicy implements LayawayPolicySource.
func (s TenancyLayawayPolicySource) UpdateLayawayPolicy(
	ctx context.Context, partitionID string, props map[string]any,
) (LayawayPolicy, error) {
	if s.Updater == nil {
		return LayawayPolicy{}, fmt.Errorf("%w: policy updates are not configured", ErrLayawayPolicyReadOnly)
	}
	if strings.TrimSpace(partitionID) == "" {
		return LayawayPolicy{}, fmt.Errorf("%w: no partition", ErrLayawayNoPartition)
	}
	for key := range props {
		if !strings.HasPrefix(key, "billing_layaway_") {
			return LayawayPolicy{}, fmt.Errorf("%w: %s is not a layaway property", ErrLayawayPolicy, key)
		}
	}
	partition, err := s.Updater.UpdatePartitionProperties(ctx, partitionID, props)
	if err != nil {
		return LayawayPolicy{}, fmt.Errorf("%w: update partition %s: %w", ErrLayawayPolicyUnavailable, partitionID, err)
	}
	if partition == nil {
		return LayawayPolicy{}, fmt.Errorf("%w: update partition %s: tenancy returned no partition",
			ErrLayawayPolicyUnavailable, partitionID)
	}
	return LayawayPolicyFromProperties(ctx, partitionID, partition.GetProperties().AsMap()), nil
}
