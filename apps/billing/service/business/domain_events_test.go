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
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	workflowv1 "buf.build/gen/go/antinvestor/workflow/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestPublishPending_HonoursCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pub := business.NewDomainEventPublisher(nil, &recordQueue{}, business.EventRoutes{
		InvoicePaid: []string{business.InvoicePaidPublisherRef},
	})
	_, err := pub.PublishPending(ctx, 10)
	require.ErrorIs(t, err, context.Canceled)
}

func TestDomainEventSchedule_RegistersOnce(t *testing.T) {
	t.Parallel()
	client := &fakeTrustage{}
	require.NoError(t, business.SyncDomainEventSchedule(context.Background(), nil, "http://billing"))
	require.NoError(t, business.SyncDomainEventSchedule(context.Background(), client, " "))
	require.Empty(t, client.workflows)

	require.NoError(t, business.SyncDomainEventSchedule(context.Background(), client, "http://billing/"))
	require.NoError(t, business.SyncDomainEventSchedule(context.Background(), client, "http://billing"))

	active := 0
	for _, workflow := range client.workflows {
		if workflow.GetName() == business.DomainEventWorkflowName &&
			workflow.GetStatus() == workflowv1.WorkflowStatus_WORKFLOW_STATUS_ACTIVE {
			active++
		}
	}
	assert.Equal(t, 1, active, "a second setup does not open another schedule")
	assert.Len(t, client.workflows, 1)
}

// A paid subscription invoice keeps the payer, the plan and the payment,
// and a failed publish leaves the fact to be delivered once.
func (ts *DocumentsSuite) TestPaidInvoice_AttributesSubscriptionAndRetriesPublish() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc, resources := ts.CreateService(t, dep)
		env := ts.envFor(t, ctx, svc, resources, business.Issuer{}, util.IDString())
		profile := util.IDString()
		sub := &models.Subscription{
			ProfileID:        profile,
			PlanID:           "plan-affiliate",
			CatalogVersionID: "cv-1",
			State:            models.SubscriptionStateActive,
			Currency:         "KES",
			StartAt:          time.Now().UTC(),
			BillingAnchor:    time.Now().UTC(),
		}
		require.NoError(t, env.dbPool.DB(env.ctx, false).Create(sub).Error)

		created, _, err := env.engine.CreateInvoice(env.ctx, business.CreateInvoiceInput{
			SourceType: "stawicv.job_post", SourceRef: "job-" + util.IDString(), ProfileID: profile,
			Currency: "KES", Issue: false,
			Lines: []business.InvoiceLineInput{{Description: "Job post", Quantity: money(t, "1"),
				UnitPrice: money(t, "100"), TaxCode: "VAT", TaxRate: money(t, "16")}},
		})
		require.NoError(t, err)
		require.NoError(t, env.exec("UPDATE invoices SET subscription_id = ? WHERE id = ? AND state = 'DRAFT'",
			sub.GetID(), created.GetID()))
		_, err = env.engine.IssueInvoice(env.ctx, created.GetID())
		require.NoError(t, err)

		const prompt = "prompt-affiliate-1"
		_, _, err = env.engine.RecordPayment(env.ctx, created.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: prompt,
		})
		require.NoError(t, err)

		key := business.InvoicePaidEventID(created.GetID(), business.PaidOutcomePaid)
		stored := loadEvent(t, env, key)
		assert.Nil(t, stored.PublishedAt)
		var paid business.InvoicePaid
		require.NoError(t, json.Unmarshal([]byte(stored.Payload), &paid))
		assert.Equal(t, key, paid.EventID)
		assert.Equal(t, profile, paid.ProfileID)
		assert.Equal(t, sub.GetID(), paid.SubscriptionID)
		assert.Equal(t, "plan-affiliate", paid.PlanID)
		assert.Equal(t, created.PartitionID, paid.PartitionID)
		assert.Equal(t, created.TenantID, paid.TenantID)
		assert.Equal(t, prompt, paid.PaymentReference)
		assert.Equal(t, "KES", paid.Currency)
		assert.True(t, money(t, "116").Equal(paid.Gross), "gross %s", paid.Gross)
		assert.True(t, money(t, "16").Equal(paid.Tax), "tax %s", paid.Tax)
		assert.True(t, money(t, "100").Equal(paid.Net), "net %s", paid.Net)
		assert.True(t, paid.Amount.Equal(paid.Gross), "amount stays the payment core's gross")
		assert.False(t, paid.PaidAt.IsZero())

		q := &recordQueue{err: errors.New("nats down")}
		pub := business.NewDomainEventPublisher(repository.NewDomainEventRepository(env.dbPool), q, business.EventRoutes{
			InvoicePaid: []string{business.InvoicePaidPublisherRef, business.InvoicePaidFanoutRef},
		})
		_, err = pub.PublishPending(env.ctx, 20)
		require.Error(t, err)
		assert.Nil(t, loadEvent(t, env, key).PublishedAt, "a failed publish leaves the fact")
		assert.Empty(t, q.refs)

		q.err = nil
		result, err := pub.PublishPending(env.ctx, 20)
		require.NoError(t, err)
		assert.Equal(t, 1, result.Published)
		assert.Equal(t, []string{business.InvoicePaidPublisherRef, business.InvoicePaidFanoutRef}, q.refs)
		require.Len(t, q.headers, 2)
		assert.Equal(t, key, q.headers[0]["Nats-Msg-Id"])
		assert.Equal(t, key, q.headers[1]["event_id"])
		assert.NotNil(t, loadEvent(t, env, key).PublishedAt)

		again, err := pub.PublishPending(env.ctx, 20)
		require.NoError(t, err)
		assert.Equal(t, 0, again.Published)
		assert.Len(t, q.refs, 2, "a second pass does not publish the fact again")
	})
}

// Every credit note is staged once, with refund, chargeback or other.
func (ts *DocumentsSuite) TestCreditNote_StagesIssuedEvent() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc, resources := ts.CreateService(t, dep)
		env := ts.envFor(t, ctx, svc, resources, business.Issuer{}, util.IDString())
		profile := util.IDString()
		sale := func() *models.Invoice {
			inv, _, err := env.engine.CreateInvoice(env.ctx, business.CreateInvoiceInput{
				SourceType: "stawicv.pass", SourceRef: "pass-" + util.IDString(), ProfileID: profile,
				Currency: "KES", Issue: true,
				Lines: []business.InvoiceLineInput{{Description: "Pass", Quantity: money(t, "1"),
					UnitPrice: money(t, "100"), TaxCode: "VAT", TaxRate: money(t, "16")}},
			})
			require.NoError(t, err)
			_, _, err = env.engine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{
				Kind: models.ReceiptKindPayment, PromptID: "prompt-" + util.IDString(),
			})
			require.NoError(t, err)
			return inv
		}

		cases := []struct {
			reason string
			want   string
		}{
			{models.CreditNoteReasonRefund, business.CreditNoteEventReasonRefund},
			{models.CreditNoteReasonChargeback, business.CreditNoteEventReasonChargeback},
			{models.CreditNoteReasonAdjustment, business.CreditNoteEventReasonOther},
		}
		for _, tc := range cases {
			inv := sale()
			tax := money(t, "2")
			cn, _, err := env.engine.IssueCreditNote(env.ctx, inv.GetID(), business.CreditNoteInput{
				Reason: tc.reason, Amount: money(t, "10"), TaxAmount: &tax, Reference: "cn-" + tc.reason,
			})
			require.NoError(t, err)
			_, _, err = env.engine.IssueCreditNote(env.ctx, inv.GetID(), business.CreditNoteInput{
				Reason: tc.reason, Amount: money(t, "10"), TaxAmount: &tax, Reference: "cn-" + tc.reason,
			})
			require.NoError(t, err, "the same reference is the same credit note")

			stored := loadEvent(t, env, business.CreditNoteEventID(cn.GetID()))
			var issued business.CreditNoteIssued
			require.NoError(t, json.Unmarshal([]byte(stored.Payload), &issued))
			assert.Equal(t, tc.want, issued.Reason, tc.reason)
			assert.Equal(t, tc.reason, issued.ReasonCode)
			assert.Equal(t, cn.GetID(), issued.CreditNoteID)
			assert.Equal(t, inv.GetID(), issued.InvoiceID)
			assert.Equal(t, profile, issued.ProfileID)
			assert.Equal(t, "KES", issued.Currency)
			assert.True(t, money(t, "10").Equal(issued.Amount), "amount %s", issued.Amount)
			assert.True(t, money(t, "10").Equal(issued.Gross))
			assert.True(t, money(t, "2").Equal(issued.Tax))
			assert.True(t, money(t, "8").Equal(issued.Net))
			assert.False(t, issued.IssuedAt.IsZero())
			assert.Equal(t, issued.EventID, business.CreditNoteEventID(cn.GetID()))

			var n int64
			require.NoError(t, env.dbPool.DB(env.ctx, false).Model(&models.DomainEvent{}).
				Where("event_key = ?", issued.EventID).Count(&n).Error)
			assert.Equal(t, int64(1), n, "a replay does not store a second fact")
		}
	})
}

// Two publishers racing to mark one fact: exactly one conditional update wins.
func (ts *DocumentsSuite) TestDomainEvent_MarkPublishedOnce() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc, resources := ts.CreateService(t, dep)
		env := ts.envFor(t, ctx, svc, resources, business.Issuer{}, util.IDString())
		repo := repository.NewDomainEventRepository(env.dbPool)
		key := "billing.invoice.paid:race-" + util.IDString() + ":paid"
		err := env.dbPool.DB(env.ctx, false).Transaction(func(tx *gorm.DB) error {
			row := &models.DomainEvent{
				EventKey: key, EventName: business.EventNameInvoicePaid, Payload: `{}`,
			}
			return repo.Insert(env.ctx, tx, row)
		})
		require.NoError(t, err)

		var wins atomic.Int32
		var wg sync.WaitGroup
		errCh := make(chan error, 8)
		start := make(chan struct{})
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				ok, markErr := repo.MarkPublished(env.ctx, key, time.Now().UTC())
				if markErr != nil {
					errCh <- markErr
					return
				}
				if ok {
					wins.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errCh)
		for markErr := range errCh {
			require.NoError(t, markErr)
		}
		assert.Equal(t, int32(1), wins.Load(), "one conditional update marks the fact")
	})
}

func loadEvent(t *testing.T, env *docEnv, key string) models.DomainEvent {
	t.Helper()
	var stored models.DomainEvent
	require.NoError(t, env.dbPool.DB(env.ctx, false).Where("event_key = ?", key).First(&stored).Error, key)
	return stored
}
