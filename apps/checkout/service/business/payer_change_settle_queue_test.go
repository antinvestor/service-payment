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

package business_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

// lockedChanges guards the in-memory store: the queue's consumer runs on
// the service's worker pool while the test reads it.
type lockedChanges struct {
	*fakePayerChanges
	mu sync.Mutex
}

func (l *lockedChanges) GetByID(ctx context.Context, id string) (*models.PayerChange, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fakePayerChanges.GetByID(ctx, id)
}

func (l *lockedChanges) Advance(ctx context.Context, id, from, to string, fields map[string]any) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fakePayerChanges.Advance(ctx, id, from, to, fields)
}

func (l *lockedChanges) status(id string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byID[id].Status
}

// The settle event goes through frame's events queue (the in-memory one
// checkout runs on): emitted when the case is raised, decoded and settled
// by the registered consumer.
func TestSettleEvent_ThroughTheEventsQueue(t *testing.T) {
	profile := newVerifyingProfile()
	profile.owners["254799000111"] = "someone-else"
	profile.profileContacts = signedInContacts()
	b, sessions, _, raw := payerChangeBusiness(profile)
	changes := &lockedChanges{fakePayerChanges: raw}
	b.WithPayerChanges(changes)

	cfg, err := config.FromEnv[config.ConfigurationDefault]()
	require.NoError(t, err)
	cfg.EventsQueueName = "checkout_settle_test"
	cfg.EventsQueueURL = "mem://checkout_settle_test"
	ctx, svc := frame.NewService(frame.WithName("checkout settle test"), frame.WithConfig(&cfg),
		frame.WithRegisterEvents(business.NewSettlePayerChangeEvent(b)), frametests.WithNoopDriver())
	require.NoError(t, svc.Run(ctx, ""))
	defer svc.Stop(ctx)
	b.WithEvents(svc.EventsManager())

	s := pendingSignedIn("sess-queue", signedInContacts())
	sessions.sessions[s.Ref] = s
	changes.mu.Lock()
	_, err = b.Pay(ctx, s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111"})
	id := raw.order[0]
	changes.mu.Unlock()
	require.NoError(t, err)

	require.Eventually(t, func() bool { return changes.status(id) == models.PayerChangeConflict },
		10*time.Second, 20*time.Millisecond, "settled by the consumer, with nobody reading the case")
}
