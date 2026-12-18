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

	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/pitabwire/util"
)

// Errors of the verified flow that saves a changed contact to the profile.
var (
	// ErrSaveUnavailable: nothing to save on this session (no case, the
	// payment is not complete, or the case is closed).
	ErrSaveUnavailable = errors.New("there is no contact change to save on this payment")
	// ErrSaveNeedsSupport: the change cannot be confirmed here (no verified
	// contact to prove the owner, or the new contact is unknown).
	ErrSaveNeedsSupport = errors.New("the contact change needs the support team")
	// ErrSaveConflict: the contact belongs to another profile.
	ErrSaveConflict = errors.New("the contact belongs to another account")
	// ErrSaveCodeWrong: the code does not match (or expired).
	ErrSaveCodeWrong = errors.New("the code is not right")
	// ErrSaveAttemptsUsed: too many wrong codes; the case is closed.
	ErrSaveAttemptsUsed = errors.New("too many wrong codes")
	// ErrSaveTooSoon: a code was sent moments ago; the payer waits before
	// asking for another.
	ErrSaveTooSoon = errors.New("a code was sent moments ago")
	// ErrSaveProfile: the profile service failed; the payer may retry.
	ErrSaveProfile = errors.New("the profile service could not be reached")
)

// Limits on the save flow, counted over the whole case (owner proof and
// new contact together) so asking for a new code never resets them: past
// either the case is closed as abandoned and left for support.
const (
	// maxSaveCodeChecks also matches the profile service's per-verification
	// attempt limit.
	maxSaveCodeChecks = 5
	maxSaveCodeSends  = 3
	// SaveResendWait is the wait between two codes on one case.
	SaveResendWait = time.Minute
)

// The save flow writes its case under the session's tenancy (as it was
// raised), while profile calls go out like every other profile call of the
// checkout: on the request context, so the contact a payment created is
// read back in the same scope.
type profileCtxKey struct{}

func saveFlowContext(ctx context.Context, session *models.CheckoutSession) context.Context {
	return context.WithValue(sessionTenancy(ctx, session), profileCtxKey{}, ctx)
}

func profileContext(ctx context.Context) context.Context {
	if pctx, ok := ctx.Value(profileCtxKey{}).(context.Context); ok {
		return pctx
	}
	return ctx
}

// maxUserAgent is the stored user agent length (column size).
const maxUserAgent = 255

// WithPayerChanges sets the payer change store (support cases). Without
// one, changes are only logged.
func (b *CheckoutBusiness) WithPayerChanges(repo repository.PayerChangeRepository) *CheckoutBusiness {
	b.payerChanges = repo
	return b
}

// raisePayerChange records the support case of a signed-in payer paying
// from a contact that is not a verified contact of their profile. Called
// once the prompt to it was really sent. Best effort: the payment never
// fails because the case could not be stored, but that is logged loudly.
func (b *CheckoutBusiness) raisePayerChange(
	ctx context.Context,
	session *models.CheckoutSession,
	method Method,
	newPhone, newContactID string,
	in PayInput,
) {
	previous := previousContact(session.Prefill)
	change := &models.PayerChange{
		SessionRef:        session.Ref,
		ProfileID:         session.PayerProfileID,
		Kind:              models.PayerChangeKindPhone,
		PreviousContactID: previous.ContactID,
		PreviousMasked:    MaskContact(previous),
		NewContactID:      newContactID,
		NewMasked:         MaskPhone(newPhone),
		MethodKey:         method.Key,
		Status:            models.PayerChangeOpen,
		ClientIP:          truncate(in.ClientIP, 64),
		UserAgent:         truncate(in.UserAgent, maxUserAgent),
	}
	change.TenantID, change.PartitionID = session.TenantID, session.PartitionID
	if newContactID == "" {
		// Without the profile service's id for the number nothing can be
		// linked later: support follows it up.
		change.Status = models.PayerChangeNeedsSupport
		change.Note = "the profile service gave no contact id for the number"
	}
	log := util.Log(ctx).WithFields(map[string]any{
		"session_ref":         session.Ref,
		"profile_id":          session.PayerProfileID,
		"previous_contact_id": change.PreviousContactID,
		"previous":            change.PreviousMasked,
		"new_contact_id":      newContactID,
		"new":                 change.NewMasked,
		"method":              method.Key,
	})
	if b.payerChanges == nil {
		log.Warn("audit: payer contact change (no case store configured)")
		return
	}
	stored, created, err := b.payerChanges.Raise(sessionTenancy(ctx, session), change)
	if err != nil {
		log.WithError(err).Error("audit: payer contact change could not be stored as a case")
		return
	}
	if created {
		b.obs.RecordPayerChange(ctx, stored.Status)
		log.WithField("case_id", stored.GetID()).Info("audit: payer contact change")
	}
}

// previousContact is the verified contact the page led with: the
// last-used verified phone, else the first verified phone, else the first
// verified email.
func previousContact(prefill map[string]any) HeadlineContact {
	contacts := HeadlineContactsFromPrefill(prefill)
	if phones := verifiedPhones(contacts); len(phones) > 0 {
		return phones[0]
	}
	return firstVerified(contacts, contactKindEmail)
}

// verifiedProfilePhone returns the verified profile phone with the same
// number as phone, if any: typing one's own number is not a change.
func verifiedProfilePhone(prefill map[string]any, phone string) (HeadlineContact, bool) {
	n := normalizePhone(phone)
	if n == "" {
		return HeadlineContact{}, false
	}
	for _, c := range verifiedPhones(HeadlineContactsFromPrefill(prefill)) {
		if normalizePhone(c.Detail) == n {
			return c, true
		}
	}
	return HeadlineContact{}, false
}

// PayerChangeView is a case as the receipt and code pages show it.
type PayerChangeView struct {
	ID          string
	Status      string
	NewMasked   string
	OwnerMasked string
}

// PendingPayerChange returns the session's case the payer can still act
// on (save, or enter a code), or nil. Only a completed payment by a
// signed-in payer offers it: the number was proven by the PIN approval.
func (b *CheckoutBusiness) PendingPayerChange(ctx context.Context, session *models.CheckoutSession) *PayerChangeView {
	change := b.actionableChange(ctx, session)
	if change == nil {
		return nil
	}
	return &PayerChangeView{
		ID: change.GetID(), Status: change.Status,
		NewMasked: change.NewMasked, OwnerMasked: change.OwnerMasked,
	}
}

func (b *CheckoutBusiness) actionableChange(ctx context.Context, session *models.CheckoutSession) *models.PayerChange {
	if b.payerChanges == nil || session == nil || session.PayerProfileID == "" ||
		session.Status != models.SessionStatusCompleted {
		return nil
	}
	changes, err := b.payerChanges.ListForSession(ctx, session.Ref)
	if err != nil {
		util.Log(ctx).WithError(err).Warn("could not read the payer changes of a session")
		return nil
	}
	// The contact the payment was actually made from: a session can hold
	// cases for several typed numbers, only the paying one is saved.
	paid, _ := session.Metadata[metaOneOffContactID].(string)
	if paid == "" {
		// The payment was made from a verified contact or a card: a case
		// from an earlier attempt to another number is not offered.
		return nil
	}
	for i := len(changes) - 1; i >= 0; i-- {
		c := changes[i]
		if c.NewContactID != paid {
			continue
		}
		switch c.Status {
		case models.PayerChangeOpen, models.PayerChangeOwnerCodeSent, models.PayerChangeLinkedUnverified:
			return c
		}
		return nil
	}
	return nil
}

// StartPayerChangeSave sends the owner proof code to a verified contact of
// the profile (docs/checkout-one-tap.md §4 step 1). Calling it again sends
// a new code.
func (b *CheckoutBusiness) StartPayerChangeSave(ctx context.Context, ref string) (*PayerChangeView, error) {
	session, err := b.GetSessionByRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	change := b.actionableChange(ctx, session)
	if change == nil {
		return nil, ErrSaveUnavailable
	}
	ctx = saveFlowContext(ctx, session)
	if change.Status == models.PayerChangeLinkedUnverified {
		return b.resendNewContactCode(ctx, change)
	}
	owner := ownerProofContact(session.Prefill)
	if owner.ContactID == "" {
		b.closeChange(ctx, change, models.PayerChangeNeedsSupport, "no verified contact to confirm the account owner")
		return nil, ErrSaveNeedsSupport
	}
	if claimErr := b.claimCodeSend(ctx, change); claimErr != nil {
		return nil, claimErr
	}
	resp, err := b.profileCli.CreateContactVerification(profileContext(ctx), &profilev1.CreateContactVerificationRequest{
		ContactId: owner.ContactID,
	})
	if err != nil || resp.GetId() == "" {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not send the owner proof code")
		return nil, ErrSaveProfile
	}
	moved, err := b.payerChanges.Advance(ctx, change.GetID(), change.Status, models.PayerChangeOwnerCodeSent, map[string]any{
		"owner_contact_id":      owner.ContactID,
		"owner_masked":          MaskContact(owner),
		"owner_verification_id": resp.GetId(),
		"note":                  "owner proof code sent",
	})
	if err != nil {
		return nil, fmt.Errorf("record the owner proof code: %w", err)
	}
	if !moved {
		return nil, ErrSaveUnavailable
	}
	b.obs.RecordPayerChange(ctx, models.PayerChangeOwnerCodeSent)
	return &PayerChangeView{
		ID: change.GetID(), Status: models.PayerChangeOwnerCodeSent,
		NewMasked: change.NewMasked, OwnerMasked: MaskContact(owner),
	}, nil
}

// resendNewContactCode sends the linked number a new code, under the same
// case limits as the owner proof.
func (b *CheckoutBusiness) resendNewContactCode(ctx context.Context, change *models.PayerChange) (*PayerChangeView, error) {
	if claimErr := b.claimCodeSend(ctx, change); claimErr != nil {
		return nil, claimErr
	}
	resp, err := b.profileCli.CreateContactVerification(profileContext(ctx), &profilev1.CreateContactVerificationRequest{
		ContactId: change.NewContactID,
	})
	if err != nil || resp.GetId() == "" {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not resend the new contact's code")
		return nil, ErrSaveProfile
	}
	moved, err := b.payerChanges.Advance(ctx, change.GetID(), change.Status, change.Status, map[string]any{
		"new_verification_id": resp.GetId(),
		"note":                "new contact code sent again",
	})
	if err != nil {
		return nil, fmt.Errorf("record the new contact code: %w", err)
	}
	if !moved {
		return nil, ErrSaveUnavailable
	}
	return &PayerChangeView{ID: change.GetID(), Status: change.Status, NewMasked: change.NewMasked}, nil
}

// ConfirmPayerChangeSave checks the code the payer entered: the owner
// proof code (then the contact is linked and its own code sent), or the
// new contact's code (then it is verified).
func (b *CheckoutBusiness) ConfirmPayerChangeSave(ctx context.Context, ref, code string) (*PayerChangeView, error) {
	session, err := b.GetSessionByRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	change := b.actionableChange(ctx, session)
	if change == nil {
		return nil, ErrSaveUnavailable
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, ErrSaveCodeWrong
	}
	ctx = saveFlowContext(ctx, session)
	switch change.Status {
	case models.PayerChangeOwnerCodeSent:
		if checkErr := b.checkCode(ctx, change, change.OwnerVerificationID, code); checkErr != nil {
			return nil, checkErr
		}
		return b.linkChangedContact(ctx, session, change)
	case models.PayerChangeLinkedUnverified:
		if checkErr := b.checkCode(ctx, change, change.NewVerificationID, code); checkErr != nil {
			return nil, checkErr
		}
		if _, advErr := b.payerChanges.Advance(ctx, change.GetID(), change.Status, models.PayerChangeLinked,
			map[string]any{"note": "contact added to the profile and verified"}); advErr != nil {
			return nil, fmt.Errorf("record the verified contact: %w", advErr)
		}
		b.obs.RecordPayerChange(ctx, models.PayerChangeLinked)
		util.Log(ctx).WithField("case_id", change.GetID()).Info("audit: changed payer contact verified on the profile")
		return &PayerChangeView{ID: change.GetID(), Status: models.PayerChangeLinked, NewMasked: change.NewMasked}, nil
	default:
		return nil, ErrSaveUnavailable
	}
}

// checkCode checks a code against a profile verification; a wrong code
// past the attempt limit closes the case.
func (b *CheckoutBusiness) checkCode(ctx context.Context, change *models.PayerChange, verificationID, code string) error {
	claimed, err := b.payerChanges.ClaimCodeCheck(ctx, change.GetID(), change.Status, maxSaveCodeChecks)
	if err != nil {
		return fmt.Errorf("count a contact change code check: %w", err)
	}
	if !claimed {
		if change.CodeChecks >= maxSaveCodeChecks {
			b.closeChange(ctx, change, models.PayerChangeAbandoned, "wrong codes: attempts used up, review the change")
			return ErrSaveAttemptsUsed
		}
		return ErrSaveUnavailable // moved on meanwhile (another tab)
	}
	resp, err := b.profileCli.CheckVerification(profileContext(ctx), &profilev1.CheckVerificationRequest{Id: verificationID, Code: code})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not check a contact change code")
		return ErrSaveProfile
	}
	if resp.GetSuccess() {
		return nil
	}
	if int(resp.GetCheckAttempts()) >= maxSaveCodeChecks || change.CodeChecks+1 >= maxSaveCodeChecks {
		b.closeChange(ctx, change, models.PayerChangeAbandoned, "wrong codes: attempts used up, review the change")
		return ErrSaveAttemptsUsed
	}
	return ErrSaveCodeWrong
}

// claimCodeSend counts a code about to be sent on the case: refused within
// SaveResendWait of the last one, and past maxSaveCodeSends the case is
// closed for support.
func (b *CheckoutBusiness) claimCodeSend(ctx context.Context, change *models.PayerChange) error {
	claimed, err := b.payerChanges.ClaimCodeSend(ctx, change.GetID(), change.Status, maxSaveCodeSends, b.now(), SaveResendWait)
	if err != nil {
		return fmt.Errorf("count a contact change code send: %w", err)
	}
	if claimed {
		return nil
	}
	if change.CodeSends >= maxSaveCodeSends {
		b.closeChange(ctx, change, models.PayerChangeAbandoned, "too many codes asked for, review the change")
		return ErrSaveAttemptsUsed
	}
	return ErrSaveTooSoon
}

// linkChangedContact links the new contact to the profile once the owner
// proved the change (step 2 and 3): never a contact of another profile.
func (b *CheckoutBusiness) linkChangedContact(
	ctx context.Context, session *models.CheckoutSession, change *models.PayerChange,
) (*PayerChangeView, error) {
	detail, err := b.contactDetail(ctx, change.NewContactID)
	if err != nil {
		return nil, err
	}
	if detail == "" {
		b.closeChange(ctx, change, models.PayerChangeNeedsSupport, "the new contact is no longer known to the profile service")
		return nil, ErrSaveNeedsSupport
	}
	owner, err := b.profileCli.GetByContact(profileContext(ctx), &profilev1.GetByContactRequest{Contact: detail})
	switch {
	case err == nil && owner.GetData().GetId() != "" && owner.GetData().GetId() != session.PayerProfileID:
		b.closeChange(ctx, change, models.PayerChangeConflict, "the number belongs to another profile")
		util.Log(ctx).WithField("case_id", change.GetID()).Warn("audit: changed payer contact belongs to another profile")
		return nil, ErrSaveConflict
	case err != nil && connect.CodeOf(err) != connect.CodeNotFound:
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not look up the owner of a changed contact")
		return nil, ErrSaveProfile
	}

	added, err := b.profileCli.AddContact(profileContext(ctx), &profilev1.AddContactRequest{Id: session.PayerProfileID, Contact: detail})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeAlreadyExists {
			b.closeChange(ctx, change, models.PayerChangeConflict, "the profile service refused the number: already registered")
			return nil, ErrSaveConflict
		}
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not add a changed contact to the profile")
		return nil, ErrSaveProfile
	}
	verificationID := added.GetVerificationId()
	if verificationID == "" {
		// Already on the profile (unverified): send it a code.
		resp, verifyErr := b.profileCli.CreateContactVerification(profileContext(ctx), &profilev1.CreateContactVerificationRequest{
			ContactId: change.NewContactID,
		})
		if verifyErr != nil || resp.GetId() == "" {
			util.Log(ctx).WithError(verifyErr).WithField("case_id", change.GetID()).Warn("could not send a code to the changed contact")
			return nil, ErrSaveProfile
		}
		verificationID = resp.GetId()
	}
	moved, err := b.payerChanges.Advance(ctx, change.GetID(), models.PayerChangeOwnerCodeSent, models.PayerChangeLinkedUnverified,
		map[string]any{
			"new_verification_id": verificationID, "note": "owner confirmed; contact added, code sent to it",
			"last_code_sent_at": b.now(), // a resend waits for this code too
		})
	if err != nil {
		return nil, fmt.Errorf("record the linked contact: %w", err)
	}
	if !moved {
		return nil, ErrSaveUnavailable
	}
	b.obs.RecordPayerChange(ctx, models.PayerChangeLinkedUnverified)
	util.Log(ctx).WithField("case_id", change.GetID()).Info("audit: changed payer contact added to the profile by the owner")
	return &PayerChangeView{ID: change.GetID(), Status: models.PayerChangeLinkedUnverified, NewMasked: change.NewMasked}, nil
}

func (b *CheckoutBusiness) contactDetail(ctx context.Context, contactID string) (string, error) {
	resp, err := b.profileCli.GetContacts(profileContext(ctx), &profilev1.GetContactsRequest{Ids: []string{contactID}})
	if err != nil {
		util.Log(ctx).WithError(err).Warn("could not read a changed contact")
		return "", ErrSaveProfile
	}
	for _, c := range resp.GetData() {
		if c.GetId() == contactID {
			return strings.TrimSpace(c.GetDetail()), nil
		}
	}
	return "", nil
}

func (b *CheckoutBusiness) closeChange(ctx context.Context, change *models.PayerChange, status, note string) {
	if _, err := b.payerChanges.Advance(ctx, change.GetID(), change.Status, status, map[string]any{"note": note}); err != nil {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Error("could not close a payer change case")
		return
	}
	b.obs.RecordPayerChange(ctx, status)
	util.Log(ctx).WithFields(map[string]any{"case_id": change.GetID(), "status": status}).
		Info("audit: payer contact change " + status)
}

// ListPayerChanges lists the support cases (internal API).
func (b *CheckoutBusiness) ListPayerChanges(
	ctx context.Context, filter repository.PayerChangeFilter,
) ([]*models.PayerChange, error) {
	if b.payerChanges == nil {
		return nil, nil
	}
	return b.payerChanges.List(ctx, filter)
}

// ownerProofContact is the verified profile contact the owner proof code
// goes to: an email first (another channel than the phone being changed),
// else a verified phone.
func ownerProofContact(prefill map[string]any) HeadlineContact {
	contacts := HeadlineContactsFromPrefill(prefill)
	if e := firstVerified(contacts, contactKindEmail); e.ContactID != "" {
		return e
	}
	if phones := verifiedPhones(contacts); len(phones) > 0 {
		return phones[0]
	}
	return HeadlineContact{}
}

// MaskContact masks a contact for pages and cases (never the raw value).
func MaskContact(c HeadlineContact) string {
	switch {
	case c.Detail == "":
		return ""
	case c.IsEmail():
		return MaskEmail(c.Detail)
	default:
		return MaskPhone(c.Detail)
	}
}

// MaskEmail keeps the first letter of the local part and the domain.
func MaskEmail(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at <= 0 {
		return "•••"
	}
	return string([]rune(email[:at])[:1]) + "•••" + email[at:]
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
