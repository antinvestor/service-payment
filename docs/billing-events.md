# Billing events

Billing writes a fact in the same database transaction as the invoice or
credit note, then publishes it. A failed publish leaves the row unpublished.
Trustage calls `POST /_internal/billing/events/publish` every minute
(workflow `billing.domain-events.publish`, registered by the setup job) and
that call publishes one batch. The row's `published_at` is set only after
every configured queue accepts the message, and only when it is still empty,
so two passes cannot both believe they own it. Consumers still dedupe: the
payload `event_id` does not change when the fact is published again, and the
queue header `Nats-Msg-Id` is that same id (JetStream drops a duplicate
inside its deduplication window).

Amounts are decimals encoded as JSON strings, the same way the payment core
already reads `amount` and `tax`. Times are UTC RFC3339.

## `billing.invoice.paid`

Published when an invoice becomes paid on money the platform received, and
when a layaway plan ends and only its cancellation fee is earned. A part
payment does not publish. A recorded (off-platform) payment does not publish.

Two queues, one payload. The payload field `event` is `billing.invoice.paid`.
The NATS subject is whatever the queue URI names.

| Queue | Publisher reference | Config | NATS subject in this deployment |
| --- | --- | --- | --- |
| Payment core relay (existing) | `billing-invoice-paid` | `INVOICE_PAID_QUEUE_URI` | `svc.billing.invoice.paid` on the work-queue stream `svc_billing`. Payment core subscription `billing-invoice-paid`. Extra JSON fields are ignored. |
| Fan-out | `billing.invoice.paid` | `BILLING_INVOICE_PAID_FANOUT_URI` | `svc.billingevents.invoice.paid` on the limits stream `svc_billing_events` (subjects `svc.billingevents.>`). Each service adds its own durable consumer. |

The relay is unchanged. The fan-out stream uses **limits** retention, not
work-queue retention, and its subjects do not overlap `svc.billing.>`.
Example publisher URI:

```
nats://USER:PASS@queue:4222?subject=svc.billingevents.invoice.paid&jetstream=true&stream_name=svc_billing_events&stream_subjects=svc.billingevents.%3E&stream_retention=limits&stream_storage=file
```

```json
{
  "event_id": "billing.invoice.paid:<invoice_id>:paid",
  "event": "billing.invoice.paid",
  "invoice_id": "string",
  "invoice_number": "string",
  "source_type": "string",
  "source_ref": "string",
  "currency": "KES",
  "amount": "116",
  "tax": "16",
  "gross": "116",
  "net": "100",
  "transacted_at": "2026-12-15T06:00:00Z",
  "paid_at": "2026-12-15T06:00:00Z",
  "tenant_id": "string",
  "partition_id": "string",
  "access_id": "string",
  "profile_id": "string",
  "subscription_id": "string",
  "plan_id": "string",
  "payment_reference": "string",
  "outcome": "paid",
  "plan_kind": ""
}
```

| Field | Meaning |
| --- | --- |
| `event_id` | `billing.invoice.paid:<invoice_id>:<outcome>`. Stable. |
| `amount` | Recognised revenue, tax included. The payment core debits suspense this amount. Unchanged. |
| `gross` | Same number as `amount`. |
| `tax` | Tax included in `gross`. Unchanged. The payment core credits VAT payable this amount. |
| `net` | `gross - tax`. The payment core credits revenue this amount. |
| `paid_at` | When the invoice became paid. Equal to `transacted_at`. |
| `profile_id` | Paying profile. Empty only when the invoice has none. |
| `subscription_id` | Subscription billed, or empty for a product invoice. |
| `plan_id` | That subscription's plan, or empty. |
| `payment_reference` | Prompt id of the platform payment that completed the invoice, otherwise its checkout session, otherwise the receipt reference. |
| `outcome` | `paid`, or `layaway_fee` when only a layaway cancellation fee is earned. |
| `plan_kind` | `layaway` when the invoice is a payment plan, otherwise empty. |
| `tenant_id`, `partition_id` | The invoice's partition. |

A layaway fee uses outcome `layaway_fee` and so a different `event_id`. It is not a signal to fulfil the order.

## `billing.credit_note.issued`

Published when a credit note is written, including refunds, chargebacks,
adjustments and layaway cancellations. The payload field `event` is
`billing.credit_note.issued`. Fan-out only.

| Queue | Publisher reference | Config | NATS subject in this deployment |
| --- | --- | --- | --- |
| Fan-out | `billing.credit_note.issued` | `BILLING_CREDIT_NOTE_ISSUED_FANOUT_URI` | `svc.billingevents.credit_note.issued` on `svc_billing_events` (same limits stream as the paid-invoice fan-out). |

```json
{
  "event_id": "billing.credit_note.issued:<credit_note_id>",
  "event": "billing.credit_note.issued",
  "credit_note_id": "string",
  "credit_note_number": "CRN-2026-000007",
  "invoice_id": "string",
  "subscription_id": "string",
  "profile_id": "string",
  "plan_id": "string",
  "partition_id": "string",
  "tenant_id": "string",
  "access_id": "string",
  "reason": "refund",
  "reason_code": "REFUND",
  "amount": "10",
  "gross": "10",
  "tax": "2",
  "net": "8",
  "overpayment_amount": "0",
  "currency": "KES",
  "issued_at": "2026-12-15T06:00:00Z"
}
```

| Field | Meaning |
| --- | --- |
| `event_id` | `billing.credit_note.issued:<credit_note_id>`. One credit note, one id. Replaying the credit note's reference does not emit another. |
| `invoice_id` | The invoice the credit note reduces. |
| `reason` | `refund`, `chargeback`, or `other`. |
| `reason_code` | The stored reason: `REFUND`, `CHARGEBACK`, `ADJUSTMENT`, `CANCELLATION`. Adjustment and cancellation are `other`. |
| `amount`, `gross` | Credit note total. |
| `tax` | Tax on the credit note, or `0`. |
| `net` | `gross - tax`. |
| `overpayment_amount` | The part that returns money received beyond the invoice charge. It does not reduce the charge. A commission reversal uses `amount - overpayment_amount`. |
| `profile_id`, `subscription_id`, `plan_id` | Copied from the invoice. `plan_id` is empty when the invoice has no subscription. |
| `issued_at` | When the credit note was written. |

## `subscription.lifecycle`

Unchanged subject: publisher reference `subscription.lifecycle`
(`BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_NAME`, default `subscription.lifecycle`;
URI `BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_URI`). Partition integration routes
are additional publishers, as before.

The payload already carries `profile_id`, `plan_id` and `subscription_id`.
It now also carries `event_id`:

```
subscription.lifecycle:<event>:<subscription_id>:<invoice_id>:<version>
```

`event` is the lifecycle name (`subscription.activated`, `subscription.billed`,
`subscription.refunded`, …). `invoice_id` is empty when the transition has
no invoice. `version` is the subscription row version after the write.
The same transition republished from the same row is the same id. The queue
headers `event_id` and `Nats-Msg-Id` repeat it, next to the existing
`event`, `subscription_id`, `profile_id`, `plan_id` and `partition_id` headers.

```json
{
  "event_id": "subscription.lifecycle:subscription.activated:sub_1::4",
  "event": "subscription.activated",
  "subscription_id": "sub_1",
  "profile_id": "prof_1",
  "plan_id": "plan_1",
  "catalog_version_id": "cv_1",
  "state": "ACTIVE",
  "currency": "KES",
  "invoice_id": "",
  "partition_id": "part_1",
  "tenant_id": "ten_1",
  "occurred_at": "2026-12-15T06:00:00Z"
}
```
