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
	"testing"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordEvents records emitted events.
type recordEvents struct {
	mu   sync.Mutex
	paid []*business.InvoicePaid
}

func (r *recordEvents) Emit(_ context.Context, name string, payload any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := payload.(*business.InvoicePaid); ok && name == business.EventNameInvoicePaid {
		r.paid = append(r.paid, p)
	}
	return nil
}

func (r *recordEvents) all() []*business.InvoicePaid {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*business.InvoicePaid(nil), r.paid...)
}

// An invoice that becomes paid is published once for revenue recognition,
// with what it charged and its tax; a part payment or a later payment of a
// paid invoice publishes nothing.
func (ts *DocumentsSuite) TestRecordPayment_PublishesThePaidInvoice() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc, resources := ts.CreateService(t, dep)
		env := ts.envFor(t, ctx, svc, resources, business.Issuer{AllowPartPayments: true}, util.IDString())
		paidEvents := &recordEvents{}
		dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
		env.engine = business.NewInvoiceEngine(svc.WorkManager(), dbPool, resources.InvoiceRepo,
			repository.NewInvoiceLineRepository(ctx, dbPool, svc.WorkManager()),
			business.WithIssuerSource(business.StaticIssuerSource{Default: business.Issuer{AllowPartPayments: true}}),
			business.WithPaidEvents(paidEvents))

		// 2 x 100 + 16% VAT = 232, tax 32.
		created, _, err := env.engine.CreateInvoice(env.ctx, business.CreateInvoiceInput{
			SourceType: "stawicv.job_post", SourceRef: "chk_" + util.IDString(), ProfileID: util.IDString(),
			Currency: "KES", Issue: true, AllowPartPayment: true,
			Lines: []business.InvoiceLineInput{{Description: "Job post", Quantity: money(t, "2"),
				UnitPrice: money(t, "100"), TaxCode: "VAT", TaxRate: money(t, "16")}},
		})
		require.NoError(t, err)

		hundred := money(t, "100")
		_, _, err = env.engine.RecordPayment(env.ctx, created.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: "prompt-part-" + util.IDString(), Amount: &hundred,
		})
		require.NoError(t, err)
		assert.Empty(t, paidEvents.all(), "a part payment does not pay the invoice")

		_, _, err = env.engine.RecordPayment(env.ctx, created.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: "prompt-" + util.IDString(),
		})
		require.NoError(t, err)
		_, _, err = env.engine.RecordPayment(env.ctx, created.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: "prompt-dup-" + util.IDString(), Amount: &hundred,
		})
		require.NoError(t, err, "a second payment of a paid invoice is receipted")

		paid := paidEvents.all()
		require.Len(t, paid, 1, "published once, when the invoice became paid")
		p := paid[0]
		assert.Equal(t, created.GetID(), p.InvoiceID)
		assert.Equal(t, "stawicv.job_post", p.SourceType)
		assert.Equal(t, created.InvoiceNumber, p.InvoiceNumber)
		assert.Equal(t, "KES", p.Currency)
		assert.True(t, money(t, "232").Equal(p.Amount), "amount %s", p.Amount)
		assert.True(t, money(t, "32").Equal(p.Tax), "tax %s", p.Tax)
		assert.Equal(t, created.PartitionID, p.PartitionID)
		assert.Equal(t, created.TenantID, p.TenantID)
		assert.False(t, p.TransactedAt.IsZero())

		// The payment core reads it as its revenue posting.
		raw, err := json.Marshal(p)
		require.NoError(t, err)
		rev := &ledgerposting.Revenue{}
		require.NoError(t, json.Unmarshal(raw, rev))
		require.NoError(t, rev.Validate())
		assert.Equal(t, p.InvoiceID, rev.InvoiceID)
		assert.True(t, p.Amount.Equal(rev.Amount))
		assert.True(t, p.Tax.Equal(rev.Tax))
		assert.Equal(t, p.PartitionID, rev.PartitionID)
		assert.True(t, rev.Recognised())
	})
}

// An invoice credited in part before it is paid publishes what it still
// charged, its tax scaled to that charge.
func (ts *DocumentsSuite) TestRecordPayment_PublishesTheChargeAfterCredits() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc, resources := ts.CreateService(t, dep)
		env := ts.envFor(t, ctx, svc, resources, business.Issuer{}, util.IDString())
		paidEvents := &recordEvents{}
		dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
		env.engine = business.NewInvoiceEngine(svc.WorkManager(), dbPool, resources.InvoiceRepo,
			repository.NewInvoiceLineRepository(ctx, dbPool, svc.WorkManager()),
			business.WithPaidEvents(paidEvents))

		// 100 + 16% = 116, tax 16; 58 credited leaves 58 charged, tax 8.
		created, _, err := env.engine.CreateInvoice(env.ctx, business.CreateInvoiceInput{
			SourceType: "commerce.order", SourceRef: "ord-" + util.IDString(), ProfileID: util.IDString(),
			Currency: "KES", Issue: true,
			Lines: []business.InvoiceLineInput{{Description: "Maize", Quantity: money(t, "1"),
				UnitPrice: money(t, "100"), TaxCode: "VAT", TaxRate: money(t, "16")}},
		})
		require.NoError(t, err)
		_, _, err = env.engine.IssueCreditNote(env.ctx, created.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonAdjustment, Amount: money(t, "58"), Reference: "half",
		})
		require.NoError(t, err)
		_, _, err = env.engine.RecordPayment(env.ctx, created.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: "prompt-" + util.IDString(),
		})
		require.NoError(t, err)

		paid := paidEvents.all()
		require.Len(t, paid, 1)
		assert.True(t, money(t, "58").Equal(paid[0].Amount), "amount %s", paid[0].Amount)
		assert.True(t, money(t, "8").Equal(paid[0].Tax), "tax %s", paid[0].Tax)
		assert.Equal(t, "commerce.order", paid[0].SourceType, "published; the payment core skips commerce orders")
	})
}

// Revenue is recognised on money the platform received: an invoice paid
// off-platform (a recorded payment) publishes nothing, and one completed
// by a credit note publishes what the platform received.
func (ts *DocumentsSuite) TestPaidInvoice_RecognisesOnlyMoneyThePlatformReceived() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc, resources := ts.CreateService(t, dep)
		env := ts.envFor(t, ctx, svc, resources, business.Issuer{}, util.IDString())
		paidEvents := &recordEvents{}
		dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
		env.engine = business.NewInvoiceEngine(svc.WorkManager(), dbPool, resources.InvoiceRepo,
			repository.NewInvoiceLineRepository(ctx, dbPool, svc.WorkManager()),
			business.WithPaidEvents(paidEvents))
		sale := func() *models.Invoice {
			// 100 + 16% = 116, tax 16.
			inv, _, err := env.engine.CreateInvoice(env.ctx, business.CreateInvoiceInput{
				SourceType: "stawicv.pass", SourceRef: "chk_" + util.IDString(), ProfileID: util.IDString(),
				Currency: "KES", Issue: true,
				Lines: []business.InvoiceLineInput{{Description: "Pass", Quantity: money(t, "1"),
					UnitPrice: money(t, "100"), TaxCode: "VAT", TaxRate: money(t, "16")}},
			})
			require.NoError(t, err)
			return inv
		}

		cash := sale()
		_, _, err := env.engine.RecordPayment(env.ctx, cash.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindRecorded, Reference: "cash",
		})
		require.NoError(t, err)
		assert.Empty(t, paidEvents.all(), "off-platform cash never reached suspense")

		credited := sale()
		fifty := money(t, "50")
		_, _, err = env.engine.RecordPayment(env.ctx, credited.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: "prompt-" + util.IDString(), Amount: &fifty,
		})
		require.NoError(t, err)
		assert.Empty(t, paidEvents.all(), "paid in part")
		_, after, err := env.engine.IssueCreditNote(env.ctx, credited.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonAdjustment, Amount: money(t, "66"), Reference: "goodwill",
		})
		require.NoError(t, err)
		require.Equal(t, models.InvoiceStatePaid, after.State, "the credit leaves nothing owed")
		paid := paidEvents.all()
		require.Len(t, paid, 1, "a credit note that completes the payment publishes it")
		assert.True(t, money(t, "50").Equal(paid[0].Amount), "amount %s", paid[0].Amount)
		assert.True(t, money(t, "6.90").Equal(paid[0].Tax), "tax %s", paid[0].Tax)
	})
}

// The publisher event hands the paid invoice to the payment core's queue
// and returns a queue failure so the event is retried.
func TestPublishInvoicePaidEvent(t *testing.T) {
	t.Parallel()
	q := &recordQueue{}
	ev := business.NewPublishInvoicePaidEvent(q)
	p := &business.InvoicePaid{InvoiceID: "inv-1", TenantID: "ten-1", PartitionID: "part-1", Currency: "KES",
		Amount: decimalx.NewFromInt64(10), Tax: decimalx.Zero()}
	require.NoError(t, ev.Validate(context.Background(), p))
	require.Error(t, ev.Validate(context.Background(), &business.InvoicePaid{InvoiceID: "inv-1", TenantID: "t"}),
		"a paid invoice names its partition")
	require.Error(t, ev.Validate(context.Background(), &business.InvoicePaid{InvoiceID: "inv-1", PartitionID: "p"}),
		"a paid invoice names its tenant")
	require.NoError(t, ev.Execute(context.Background(), p))
	assert.Equal(t, []string{business.InvoicePaidPublisherRef}, q.refs)

	q.err = errors.New("queue down")
	require.Error(t, ev.Execute(context.Background(), p))
}

type recordQueue struct {
	refs []string
	err  error
}

func (q *recordQueue) Publish(_ context.Context, ref string, _ any, _ ...map[string]string) error {
	if q.err != nil {
		return q.err
	}
	q.refs = append(q.refs, ref)
	return nil
}
