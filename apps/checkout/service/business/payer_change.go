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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/pitabwire/frame/v3/security"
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
	// ErrSaveNotReady: the code is not issued yet (codes are sent
	// asynchronously); the payer tries again, no attempt is used.
	ErrSaveNotReady = errors.New("the code is not ready yet")
	// ErrSaveProfile: the profile service failed; the payer may retry.
	ErrSaveProfile = errors.New("the profile service could not be reached")
)

// errContactNotReady: the profile service does not return the new contact
// yet; the case is left open and unsettled.
var errContactNotReady = errors.New("the new contact is not known to the profile service yet")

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
// from a number that is not on their profile. Called once the prompt to it
// was really sent. Best effort: the payment never fails because the case
// could not be stored, but that is logged loudly.
//
// A new open case is handed to the settle event (settleNewChange), which
// checks it against the profile off the payment's response path.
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
		NewNumberKey:      payerNumberKey(session.Ref, newPhone),
		NewMasked:         MaskPhone(newPhone),
		MethodKey:         method.Key,
		Status:            models.PayerChangeOpen,
		ClientIP:          truncate(in.ClientIP, 64),
		UserAgent:         truncate(in.UserAgent, maxUserAgent),
	}
	change.TenantID, change.PartitionID = session.TenantID, session.PartitionID
	if newContactID == "" {
		// Without the profile service's id for the number nothing can be
		// confirmed later: support follows it up.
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
	caseCtx := saveFlowContext(ctx, session)
	stored, created, err := b.payerChanges.Raise(caseCtx, change)
	if err != nil {
		log.WithError(err).Error("audit: payer contact change could not be stored as a case")
		return
	}
	if !created {
		return
	}
	b.obs.RecordPayerChange(ctx, stored.Status)
	log.WithField("case_id", stored.GetID()).Info("audit: payer contact change")
	if stored.Status == models.PayerChangeOpen {
		b.emitSettle(ctx, stored)
	}
}

// settleNewChange checks a just-raised open case against the profile once,
// and closes it where the page cannot confirm it:
//   - the number is now on the payer's own profile (added mid-session):
//     own_number, nothing to do;
//   - the number is registered to another profile: conflict;
//   - the profile has no proven contact for the owner proof: needs_support.
//
// Otherwise it stays open, marked settled (settled_at). It runs from the
// settle event emitted when the case is raised (SettlePayerChangeEvent),
// and as a fallback on the first read of the case (the receipt, a
// save-flow step, the support list), whichever comes first; settled_at
// makes the later ones a no-op. The case's own profile and tenancy are
// used, so it needs no session. It returns the case as it now stands,
// and an error when it could not settle it for now (a profile service or
// store failure): the case is then left open and unsettled for the next
// try. Callers on a page ignore the error; the event retries on it.
func (b *CheckoutBusiness) settleNewChange(ctx context.Context, change *models.PayerChange) (*models.PayerChange, error) {
	if change.Status != models.PayerChangeOpen || change.SettledAt != nil {
		return change, nil
	}
	log := util.Log(ctx).WithField("case_id", change.GetID())
	detail, err := b.contactDetail(ctx, change.NewContactID)
	if err != nil {
		return change, err
	}
	if detail == "" {
		if b.now().Sub(change.CreatedAt) < unknownContactGrace {
			// Possibly not stored yet: not settled, a later read decides.
			return change, errContactNotReady
		}
		// The profile service no longer knows the contact: nothing can be
		// confirmed, support follows it up.
		return b.settleAs(ctx, change, models.PayerChangeNeedsSupport,
			"the new contact is no longer known to the profile service")
	}
	profile, err := b.profileCli.GetById(profileContext(ctx), &profilev1.GetByIdRequest{Id: change.ProfileID})
	if err != nil {
		log.WithError(err).Warn("could not read the profile to settle a payer change")
		return change, ErrSaveProfile
	}
	contacts := profileHeadlineContacts(profile.GetData().GetContacts())
	if own, isOwn := phoneAmong(contacts, detail); isOwn {
		return b.settleAs(ctx, change, models.PayerChangeOwnNumber,
			"the number is on the payer's profile (contact "+own.ContactID+")")
	}
	owner, err := b.profileCli.GetByContact(profileContext(ctx), &profilev1.GetByContactRequest{Contact: detail})
	switch {
	case err == nil && owner.GetData().GetId() != "" && owner.GetData().GetId() != change.ProfileID:
		return b.settleAs(ctx, change, models.PayerChangeConflict, "the number belongs to another profile")
	case err != nil && connect.CodeOf(err) != connect.CodeNotFound:
		log.WithError(err).Warn("could not look up the owner of a changed contact")
		return change, ErrSaveProfile
	}
	if ownerProofContact(contacts).ContactID == "" {
		return b.settleAs(ctx, change, models.PayerChangeNeedsSupport, "no proven contact to confirm the account owner")
	}
	now := b.now()
	moved, err := b.payerChanges.Advance(ctx, change.GetID(), models.PayerChangeOpen, models.PayerChangeOpen,
		map[string]any{"settled_at": now})
	if err != nil {
		log.WithError(err).Error("could not mark a payer change settled")
		return change, err
	}
	if !moved {
		return b.rereadChange(ctx, change), nil
	}
	settled := *change
	settled.SettledAt = &now
	return &settled, nil
}

// settleAs closes a case while settling it and returns it as it now
// stands.
func (b *CheckoutBusiness) settleAs(
	ctx context.Context, change *models.PayerChange, status, note string,
) (*models.PayerChange, error) {
	now := b.now()
	moved, err := b.payerChanges.Advance(ctx, change.GetID(), change.Status, status,
		map[string]any{"note": note, "settled_at": now})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Error("could not settle a payer change case")
		return change, err
	}
	if !moved {
		// Someone else moved it first (another settle, or the save flow):
		// show what they left, never this request's stale copy.
		return b.rereadChange(ctx, change), nil
	}
	b.obs.RecordPayerChange(ctx, status)
	util.Log(ctx).WithFields(map[string]any{"case_id": change.GetID(), "status": status}).
		Info("audit: payer contact change " + status)
	closed := *change
	closed.Status, closed.Note, closed.SettledAt = status, note, &now
	return &closed, nil
}

// rereadChange returns the stored case after a compare-and-set lost to
// another writer. If it cannot be read, the case is reported as needing
// support so no stale offer is shown; the stored row is untouched.
func (b *CheckoutBusiness) rereadChange(ctx context.Context, change *models.PayerChange) *models.PayerChange {
	fresh, err := b.payerChanges.GetByID(ctx, change.GetID())
	if err != nil || fresh == nil {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not re-read a payer change case")
		stale := *change
		stale.Status = models.PayerChangeNeedsSupport
		return &stale
	}
	return fresh
}

// changeContext is the context a case is read and settled under: the
// case's own tenancy for the store, ctx itself for the profile service.
func changeContext(ctx context.Context, change *models.PayerChange) context.Context {
	return changeTenancyContext(ctx, change.TenantID, change.PartitionID, change.AccessID)
}

func changeTenancyContext(ctx context.Context, tenantID, partitionID, accessID string) context.Context {
	if tenantID == "" || partitionID == "" {
		return context.WithValue(ctx, profileCtxKey{}, ctx)
	}
	tctx := util.SetTenancy(ctx, &security.AuthenticationClaims{
		TenantID: tenantID, PartitionID: partitionID, AccessID: accessID,
	})
	return context.WithValue(tctx, profileCtxKey{}, ctx)
}

// phoneAmong returns the profile phone with the same number as detail.
func phoneAmong(contacts []HeadlineContact, detail string) (HeadlineContact, bool) {
	n := normalizePhone(detail)
	if n == "" {
		return HeadlineContact{}, false
	}
	for _, c := range profilePhones(contacts) {
		if normalizePhone(c.Detail) == n {
			return c, true
		}
	}
	return HeadlineContact{}, false
}

// payerNumberKey identifies a typed number within a session without
// storing it: a hash of the session ref and the normalised number.
func payerNumberKey(ref, phone string) string {
	sum := sha256.Sum256([]byte(ref + "|" + normalizePhone(phone)))
	return hex.EncodeToString(sum[:])
}

// previousContact is the verified contact the page led with: the
// last-used verified phone, else the first verified phone, else the first
// verified email.
func previousContact(prefill map[string]any) HeadlineContact {
	contacts := HeadlineContactsFromPrefill(prefill)
	if phones := profilePhones(contacts); len(phones) > 0 {
		return phones[0]
	}
	return firstOfKind(contacts, contactKindEmail)
}

// profilePhone returns the profile phone with the same number as phone,
// if any (any link source): typing one's own number is not a change.
func profilePhone(prefill map[string]any, phone string) (HeadlineContact, bool) {
	n := normalizePhone(phone)
	if n == "" {
		return HeadlineContact{}, false
	}
	for _, c := range profilePhones(HeadlineContactsFromPrefill(prefill)) {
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

// SettledPayerChange returns the session's case for the number the payment
// was made from, in whatever status (the code page shows a final outcome
// from it, never from the address).
func (b *CheckoutBusiness) SettledPayerChange(ctx context.Context, session *models.CheckoutSession) *PayerChangeView {
	change := b.paidChange(ctx, session)
	if change == nil {
		return nil
	}
	return &PayerChangeView{
		ID: change.GetID(), Status: change.Status,
		NewMasked: change.NewMasked, OwnerMasked: change.OwnerMasked,
	}
}

// paidChange is the latest case for the number a completed payment by a
// signed-in payer was made from.
func (b *CheckoutBusiness) paidChange(ctx context.Context, session *models.CheckoutSession) *models.PayerChange {
	if b.payerChanges == nil || session == nil || session.PayerProfileID == "" ||
		session.Status != models.SessionStatusCompleted {
		return nil
	}
	// The contact the payment was actually made from: a session can hold
	// cases for several typed numbers, only the paying one is saved. A
	// payment from a profile contact or a card has none.
	paid, _ := session.Metadata[metaOneOffContactID].(string)
	if paid == "" {
		return nil
	}
	changes, err := b.payerChanges.ListForSession(ctx, session.Ref)
	if err != nil {
		util.Log(ctx).WithError(err).Warn("could not read the payer changes of a session")
		return nil
	}
	for i := len(changes) - 1; i >= 0; i-- {
		if changes[i].NewContactID == paid {
			return changes[i]
		}
	}
	return nil
}

func (b *CheckoutBusiness) actionableChange(ctx context.Context, session *models.CheckoutSession) *models.PayerChange {
	c := b.paidChange(ctx, session)
	if c == nil {
		return nil
	}
	c, err := b.settleNewChange(saveFlowContext(ctx, session), c) // soft: the next read retries
	if errors.Is(err, errContactNotReady) {
		return nil // nothing to confirm until the profile service knows the number
	}
	switch c.Status {
	case models.PayerChangeOpen, models.PayerChangeOwnerCodeSent, models.PayerChangeNewCodeSent:
		return c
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
	if change.Status == models.PayerChangeNewCodeSent {
		return b.resendNewContactCode(ctx, change)
	}
	owner, err := b.freshOwnerProof(ctx, session)
	if err != nil {
		return nil, err
	}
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

// resendNewContactCode sends the new number a new code, under the same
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
// proof code (then a code goes to the new contact itself), or the new
// contact's code (then the case is confirmed). Nothing is linked to the
// profile here: see confirmChangedContact.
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
		return b.sendNewContactCode(ctx, session, change)
	case models.PayerChangeNewCodeSent:
		if checkErr := b.checkCode(ctx, change, change.NewVerificationID, code); checkErr != nil {
			return nil, checkErr
		}
		return b.confirmChangedContact(ctx, session, change)
	default:
		return nil, ErrSaveUnavailable
	}
}

// checkCode checks a code against a profile verification; a wrong code
// past the attempt limit closes the case. The check is counted on the case
// before the profile service sees the code, and given back when the
// profile service gave no answer (the code is not issued yet, or it could
// not be reached): only a real comparison uses up an attempt.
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
		b.releaseCodeCheck(ctx, change)
		if connect.CodeOf(err) == connect.CodeNotFound {
			// Codes are issued asynchronously: the verification is not
			// stored yet.
			return ErrSaveNotReady
		}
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

// releaseCodeCheck gives back a check the profile service did not answer.
func (b *CheckoutBusiness) releaseCodeCheck(ctx context.Context, change *models.PayerChange) {
	if _, err := b.payerChanges.ReleaseCodeCheck(ctx, change.GetID(), change.Status); err != nil {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not give back an unanswered code check")
	}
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

// ownedElsewhere reports the new contact belongs to another profile (the
// case is then closed as a conflict), or that it cannot be told.
func (b *CheckoutBusiness) ownedElsewhere(
	ctx context.Context, session *models.CheckoutSession, change *models.PayerChange,
) error {
	detail, err := b.contactDetail(ctx, change.NewContactID)
	if err != nil {
		return err
	}
	if detail == "" {
		b.closeChange(ctx, change, models.PayerChangeNeedsSupport, "the new contact is no longer known to the profile service")
		return ErrSaveNeedsSupport
	}
	owner, err := b.profileCli.GetByContact(profileContext(ctx), &profilev1.GetByContactRequest{Contact: detail})
	switch {
	case err == nil && owner.GetData().GetId() != "" && owner.GetData().GetId() != session.PayerProfileID:
		b.closeChange(ctx, change, models.PayerChangeConflict, "the number belongs to another profile")
		util.Log(ctx).WithField("case_id", change.GetID()).Warn("audit: changed payer contact belongs to another profile")
		return ErrSaveConflict
	case err != nil && connect.CodeOf(err) != connect.CodeNotFound:
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not look up the owner of a changed contact")
		return ErrSaveProfile
	}
	return nil
}

// sendNewContactCode sends the new contact its own code once the owner
// proved the change (step 2). The contact stays a standalone contact: a
// code a platform service issues carries no profile, so checking it
// proves who holds the number and can never link it (or move it from
// another profile). Never a contact of another profile.
func (b *CheckoutBusiness) sendNewContactCode(
	ctx context.Context, session *models.CheckoutSession, change *models.PayerChange,
) (*PayerChangeView, error) {
	if err := b.ownedElsewhere(ctx, session, change); err != nil {
		return nil, err
	}
	resp, err := b.profileCli.CreateContactVerification(profileContext(ctx), &profilev1.CreateContactVerificationRequest{
		ContactId: change.NewContactID,
	})
	if err != nil || resp.GetId() == "" {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).Warn("could not send a code to the changed contact")
		return nil, ErrSaveProfile
	}
	moved, err := b.payerChanges.Advance(ctx, change.GetID(), models.PayerChangeOwnerCodeSent, models.PayerChangeNewCodeSent,
		map[string]any{
			"new_verification_id": resp.GetId(), "note": "owner confirmed; code sent to the new contact",
			"last_code_sent_at": b.now(), // a resend waits for this code too
		})
	if err != nil {
		return nil, fmt.Errorf("record the new contact code: %w", err)
	}
	if !moved {
		return nil, ErrSaveUnavailable
	}
	b.obs.RecordPayerChange(ctx, models.PayerChangeNewCodeSent)
	util.Log(ctx).WithField("case_id", change.GetID()).Info("audit: owner confirmed a payer contact change; code sent to the new contact")
	return &PayerChangeView{ID: change.GetID(), Status: models.PayerChangeNewCodeSent, NewMasked: change.NewMasked}, nil
}

// confirmChangedContact closes the flow once the holder of the new contact
// checked its code (step 3). The contact is NOT linked: linking a number
// to a profile before that number's own code is checked for that profile
// would let an account owner plant someone else's number on their account
// (that person's sign-in would then land in it). The profile service links
// a contact only through its pending-claim flow, which a platform service
// (this checkout) cannot start for a profile; until it can, the confirmed
// case waits for the profile-side link (or support).
func (b *CheckoutBusiness) confirmChangedContact(
	ctx context.Context, session *models.CheckoutSession, change *models.PayerChange,
) (*PayerChangeView, error) {
	if err := b.ownedElsewhere(ctx, session, change); err != nil {
		return nil, err
	}
	moved, err := b.payerChanges.Advance(ctx, change.GetID(), change.Status, models.PayerChangeConfirmed,
		map[string]any{"note": "owner and new contact both confirmed by code; waiting to be linked to the profile"})
	if err != nil {
		return nil, fmt.Errorf("record the confirmed contact: %w", err)
	}
	if !moved {
		return nil, ErrSaveUnavailable
	}
	b.obs.RecordPayerChange(ctx, models.PayerChangeConfirmed)
	util.Log(ctx).WithField("case_id", change.GetID()).Info("audit: payer contact change confirmed by both codes; not linked")
	return &PayerChangeView{ID: change.GetID(), Status: models.PayerChangeConfirmed, NewMasked: change.NewMasked}, nil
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
	changes, err := b.payerChanges.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	// Fallback for a case whose settle event was lost (in-memory queue,
	// restart): settle the page's unsettled open cases now, at most
	// maxSettlePerList of them so the list stays quick; the rest settle on
	// a later page load. Failures stay soft: the row is shown as stored.
	budget := maxSettlePerList
	for i, c := range changes {
		if budget == 0 {
			break
		}
		if c.Status != models.PayerChangeOpen || c.SettledAt != nil {
			continue
		}
		budget--
		// Shown as it now stands, even when that no longer matches a
		// status filter: support sees the truth, not the read.
		settled, err := b.settleNewChange(changeContext(ctx, c), c)
		changes[i] = settled
		if err != nil && !errors.Is(err, errContactNotReady) {
			// The profile service or the store is failing: the rest of
			// the page would only wait on it too.
			break
		}
	}
	return changes, nil
}

// maxSettlePerList bounds the cases the support list settles per request.
const maxSettlePerList = 10

// ownerProofContact is the proven profile contact the owner proof code
// goes to: an email first (another channel than the phone being changed),
// else a proven phone. Only link source verified or service proves the
// owner; a legacy link may pay but never confirms a change.
func ownerProofContact(contacts []HeadlineContact) HeadlineContact {
	if e := firstTrusted(contacts, contactKindEmail); e.ContactID != "" {
		return e
	}
	if phones := trustedPhones(contacts); len(phones) > 0 {
		return phones[0]
	}
	return HeadlineContact{}
}

// freshOwnerProof reads the profile now (not the session's prefill, which
// may be stale) and picks the owner proof contact.
func (b *CheckoutBusiness) freshOwnerProof(ctx context.Context, session *models.CheckoutSession) (HeadlineContact, error) {
	resp, err := b.profileCli.GetById(profileContext(ctx), &profilev1.GetByIdRequest{Id: session.PayerProfileID})
	if err != nil {
		util.Log(ctx).WithError(err).Warn("could not read the profile for the owner proof")
		return HeadlineContact{}, ErrSaveProfile
	}
	return ownerProofContact(profileHeadlineContacts(resp.GetData().GetContacts())), nil
}

// profileHeadlineContacts reads profile contacts as the headline sees them.
func profileHeadlineContacts(contacts []*profilev1.ContactObject) []HeadlineContact {
	maps := unifiedProfileContacts(contacts, "", "", "")
	list := make([]any, 0, len(maps))
	for _, m := range maps {
		list = append(list, m)
	}
	return HeadlineContactsFromPrefill(map[string]any{"contacts": list})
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
