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
	"strconv"
	"strings"
	"time"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/freshlogin"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/security/authorizer"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
)

// A partition's refund window is one service setting, scoped by the
// partition's tenancy: payment / refund_window_days / default, module
// payment. Its value is a whole number of days ("14", or {"days":14}).
// Absent, blank or not positive, the partition has no window.
const (
	refundWindowSettingName   = "payment"
	refundWindowSettingObject = "refund_window_days"
	refundWindowSettingID     = "default"
	refundWindowSettingModule = "payment"
)

// Extras recorded on a refund made after its partition's window closed.
const (
	ExtraRefundWindowOverrideBy     = "refund_window_override_by"
	ExtraRefundWindowOverrideAt     = "refund_window_override_at"
	ExtraRefundWindowOverrideReason = "refund_window_override_reason"
	ExtraRefundWindowDays           = "refund_window_days"
	ExtraRefundWindowPaidAt         = "refund_window_paid_at"
)

// RefundWindow limits the refunds people request to payments made within
// their partition's window. Refunds no person asks for (a service account
// calling Refund, such as billing retrying a queued refund; refunds and
// chargebacks providers report) are never limited: they do not pass here.
type RefundWindow struct {
	// Policy reads a partition's window. Nil: no partition has one.
	Policy RefundPolicy
	// Override authorizes a refund outside the window. Nil: none is allowed.
	Override OverrideAuthorizer
	// Now is the clock (nil: time.Now).
	Now func() time.Time
}

// RefundPolicy reads a partition's refund window.
type RefundPolicy interface {
	// WindowDays is the partition's window in days; set is false when the
	// partition has none.
	WindowDays(ctx context.Context, owner settingsclient.Partition) (days int, set bool, err error)
}

// OverrideAuthorizer decides whether the caller may refund a payment its
// partition's window no longer covers.
type OverrideAuthorizer interface {
	AuthorizeOverride(ctx context.Context) error
}

// refundWindowOverrideKey carries a caller's request to refund outside the
// window, with its reason.
type refundWindowOverrideKey struct{}

// WithRefundWindowOverride marks a Refund call as an explicit request to
// refund outside the partition's window, for reason.
func WithRefundWindowOverride(ctx context.Context, reason string) context.Context {
	return context.WithValue(ctx, refundWindowOverrideKey{}, strings.TrimSpace(reason))
}

func refundWindowOverride(ctx context.Context) (string, bool) {
	reason, ok := ctx.Value(refundWindowOverrideKey{}).(string)
	return reason, ok
}

// WithRefundWindow implements PaymentBusiness.
func (pb *paymentBusiness) WithRefundWindow(window RefundWindow) PaymentBusiness {
	pb.refundWindow = window
	return pb
}

// windowOverride is a refund allowed outside the window: who allowed it,
// when and why.
type windowOverride struct {
	by, reason string
	at, paidAt time.Time
	days       int
}

// checkRefundWindow decides whether a new refund of held may be made now.
// It returns the override to record when the window has closed and the
// caller may override it, and an error when the refund is refused.
func (pb *paymentBusiness) checkRefundWindow(ctx context.Context, held *refundable) (*windowOverride, error) {
	w := pb.refundWindow
	if w.Policy == nil || isAutomaticCaller(ctx) {
		return nil, nil //nolint:nilnil // no window applies
	}
	owner := settingsclient.Partition{TenantID: held.prompt.TenantID, PartitionID: held.prompt.PartitionID}
	days, set, err := w.Policy.WindowDays(ctx, owner)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("partition_id", owner.PartitionID).
			Error("refund window unreadable; refund refused until it can be read")
		return nil, connect.NewError(connect.CodeUnavailable,
			"the partition's refund policy cannot be read right now; retry shortly")
	}
	if !set {
		return nil, nil //nolint:nilnil // the partition has no window
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	at := now().UTC()
	paidAt := held.success.CreatedAt.UTC()
	if !at.After(paidAt.Add(time.Duration(days) * 24 * time.Hour)) {
		return nil, nil //nolint:nilnil // within the window
	}
	reason, asked := refundWindowOverride(ctx)
	if !asked {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Sprintf(
			"refund window closed: prompt %s was paid on %s, more than %d days ago. A partition owner or admin "+
				"can still refund it by overriding the window with a reason, after signing in again",
			held.prompt.ID, paidAt.Format("2006-01-02"), days))
	}
	if reason == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			"overriding the refund window needs a reason")
	}
	if w.Override == nil {
		return nil, connect.NewError(connect.CodePermissionDenied, "the refund window cannot be overridden here")
	}
	if err = w.Override.AuthorizeOverride(ctx); err != nil {
		return nil, err
	}
	by := ""
	if claims := security.ClaimsFromContext(ctx); claims != nil {
		by = claims.GetProfileID()
	}
	return &windowOverride{by: by, reason: reason, at: at, paidAt: paidAt, days: days}, nil
}

// record writes the override on the refund record it allows.
func (o *windowOverride) record(record *models.Status) {
	if o == nil {
		return
	}
	if record.Extra == nil {
		record.Extra = data.JSONMap{}
	}
	record.Extra[ExtraRefundWindowOverrideBy] = o.by
	record.Extra[ExtraRefundWindowOverrideAt] = o.at.Format(time.RFC3339)
	record.Extra[ExtraRefundWindowOverrideReason] = o.reason
	record.Extra[ExtraRefundWindowDays] = strconv.Itoa(o.days)
	record.Extra[ExtraRefundWindowPaidAt] = o.paidAt.Format(time.RFC3339)
}

// audit logs a refund the override allowed, once it is recorded: who, when,
// why, which payment and how much.
func (o *windowOverride) audit(ctx context.Context, promptID string, record *models.Status, currency string) {
	if o == nil {
		return
	}
	util.Log(ctx).WithFields(map[string]any{
		"prompt_id":       promptID,
		"refund_id":       record.EntityID,
		"override_by":     o.by,
		"override_at":     o.at.Format(time.RFC3339),
		"override_reason": o.reason,
		"amount":          record.Extra.GetString(collection.ExtraRefundAmount),
		"currency":        currency,
		"window_days":     o.days,
		"paid_at":         o.paidAt.Format(time.RFC3339),
	}).Warn("refund window overridden")
}

// isAutomaticCaller reports a caller that is not a person: an internal
// system or a service account. Their refunds follow events (billing's
// retries of queued refunds and the like), not a person's request.
func isAutomaticCaller(ctx context.Context) bool {
	if claims := security.ClaimsFromContext(ctx); claims != nil && claims.IsInternalSystem() {
		return true
	}
	verified := security.VerifiedTokenClaimsFromContext(ctx)
	if verified == nil {
		return false
	}
	id, _ := verified.Ext["service_account_id"].(string)
	return strings.TrimSpace(id) != "" || verified.IsInternalSystem()
}

// SettingsRefundPolicy reads each partition's window from its service
// setting (see refundWindowSettingName).
type SettingsRefundPolicy struct {
	Settings settingsv1connect.SettingsServiceClient
}

// WindowDays implements RefundPolicy.
func (p SettingsRefundPolicy) WindowDays(ctx context.Context, owner settingsclient.Partition) (int, bool, error) {
	if p.Settings == nil || !owner.Valid() {
		return 0, false, nil
	}
	sctx, err := owner.Context(ctx)
	if err != nil {
		return 0, false, err
	}
	resp, err := p.Settings.Get(sctx, &settingsv1.GetRequest{Key: &settingsv1.Setting{
		Name:     refundWindowSettingName,
		Object:   refundWindowSettingObject,
		ObjectId: refundWindowSettingID,
		Module:   refundWindowSettingModule,
	}})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("refund window setting: %w", err)
	}
	days, ok := parseRefundWindow(resp.GetData().GetValue())
	return days, ok, nil
}

// parseRefundWindow accepts "14" or {"days":14}; anything else, or a
// window that is not positive, is no window.
func parseRefundWindow(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if days, err := strconv.Atoi(value); err == nil {
		return days, days > 0
	}
	var object struct {
		Days int `json:"days"`
	}
	if err := json.Unmarshal([]byte(value), &object); err == nil {
		return object.Days, object.Days > 0
	}
	return 0, false
}

// RefundOverridePermission is what a window override needs on the
// partition: payment_refund, which only owners and admins (and service
// accounts, which the window does not apply to) hold.
const RefundOverridePermission = "payment_refund"

// PermissionOverrider authorizes a window override for a caller holding
// permission on the partition (payment_refund, held by owners and admins)
// who signed in within the last five minutes.
type PermissionOverrider struct {
	Checker    *authorizer.FunctionChecker
	Permission string
}

// AuthorizeOverride implements OverrideAuthorizer.
func (o PermissionOverrider) AuthorizeOverride(ctx context.Context) error {
	if o.Checker == nil {
		return connect.NewError(connect.CodePermissionDenied, "the refund window cannot be overridden here")
	}
	if err := o.Checker.Check(ctx, o.Permission); err != nil {
		if errors.Is(err, authorizer.ErrPermissionDenied) || errors.Is(err, authorizer.ErrInvalidSubject) ||
			errors.Is(err, authorizer.ErrInvalidObject) {
			return connect.NewError(connect.CodePermissionDenied,
				"only a partition owner or admin can override the refund window")
		}
		return connect.NewError(connect.CodeUnavailable, "the override permission cannot be checked right now")
	}
	return freshlogin.Require(ctx, freshlogin.DefaultMaxAge)
}
