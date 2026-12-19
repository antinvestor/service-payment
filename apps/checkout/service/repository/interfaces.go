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

package repository

import (
	"context"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/pitabwire/frame/v3/datastore"
)

// SessionRepository manages CheckoutSession persistence.
type SessionRepository interface {
	datastore.BaseRepository[*models.CheckoutSession]
	GetByRef(ctx context.Context, ref string) (*models.CheckoutSession, error)
	// GetByOrderRef returns the newest session for a product order_ref (e.g. chk_*).
	GetByOrderRef(ctx context.Context, orderRef string) (*models.CheckoutSession, error)
	ListByStatus(ctx context.Context, status string, limit int) ([]*models.CheckoutSession, error)
	// ListSettlePending returns completed sessions whose purchase claim is
	// still to be recorded (SettlePending), least recently modified first.
	ListSettlePending(ctx context.Context, limit int) ([]*models.CheckoutSession, error)
	// ListUnexpiredWithPrompt returns sessions in status that have a prompt
	// and expire after now, least recently modified first.
	ListUnexpiredWithPrompt(
		ctx context.Context, status string, now time.Time, limit int,
	) ([]*models.CheckoutSession, error)
	// ListExpiredBefore returns sessions in the given statuses whose
	// expires_at is before now, oldest expiry first.
	ListExpiredBefore(
		ctx context.Context, statuses []string, now time.Time, limit int,
	) ([]*models.CheckoutSession, error)
	// ClaimAttempt records a new payment attempt on the session at time at,
	// only while it still has the attempt count the caller read. It reports
	// false when another request claimed an attempt first, so two
	// concurrent attempts never both send a prompt.
	ClaimAttempt(ctx context.Context, ref string, readAttempts int, at time.Time) (bool, error)
	// ReleaseAttempt undoes the attempt ClaimAttempt recorded (claimed is
	// the count it set) when nothing was sent: the count and the last
	// attempt time go back to prevAttempts and prevAt. It reports false
	// when another attempt has been claimed since, which it leaves as is.
	ReleaseAttempt(ctx context.Context, ref string, claimed, prevAttempts int, prevAt *time.Time) (bool, error)
	// ExpireUnattempted closes the session (status expired) only while it
	// is still open and has the attempt count the caller read, so it never
	// closes a session under an attempt that claimed it meanwhile. It
	// reports whether it closed it.
	ExpireUnattempted(ctx context.Context, ref string, readAttempts int) (bool, error)
}

// LinkRepository manages CheckoutLink persistence.
type LinkRepository interface {
	datastore.BaseRepository[*models.CheckoutLink]
	GetByRef(ctx context.Context, ref string) (*models.CheckoutLink, error)
}

// PayerChangeFilter narrows the payer change list (empty fields match all).
type PayerChangeFilter struct {
	Status      string
	ProfileID   string
	PartitionID string
	Limit       int
	// After continues a list from the last case of the previous page (its
	// created_at and id); newest first.
	After *PayerChangeCursor
}

// PayerChangeCursor is a position in the payer change list.
type PayerChangeCursor struct {
	CreatedAt time.Time
	ID        string
}

// PayerChangeRepository manages the payer change support cases.
type PayerChangeRepository interface {
	datastore.BaseRepository[*models.PayerChange]
	// Raise stores a new case; a case for the same session and contact
	// already stored is returned instead (created false), so raising is
	// idempotent across retries and double taps.
	Raise(ctx context.Context, change *models.PayerChange) (*models.PayerChange, bool, error)
	// ListForSession returns the session's cases, oldest first.
	ListForSession(ctx context.Context, sessionRef string) ([]*models.PayerChange, error)
	// List returns cases, newest first.
	List(ctx context.Context, filter PayerChangeFilter) ([]*models.PayerChange, error)
	// Advance moves a case from status from to status to and sets fields,
	// only while it is still in from (compare-and-set). It reports whether
	// it moved the case.
	Advance(ctx context.Context, id, from, to string, fields map[string]any) (bool, error)
	// ClaimCodeSend counts a code send at now on a case in status, only
	// while it has sent fewer than maxSends codes and none within wait of
	// now (conditional update). It reports whether the send may go ahead.
	ClaimCodeSend(ctx context.Context, id, status string, maxSends int, now time.Time, wait time.Duration) (bool, error)
	// ClaimCodeCheck counts a code check on a case in status, only while it
	// has checked fewer than maxChecks codes. It reports whether the check
	// may go ahead.
	ClaimCodeCheck(ctx context.Context, id, status string, maxChecks int) (bool, error)
	// ReleaseCodeCheck gives back a claimed code check the profile service
	// did not answer, on a case still in status (never below zero).
	ReleaseCodeCheck(ctx context.Context, id, status string) (bool, error)
}
