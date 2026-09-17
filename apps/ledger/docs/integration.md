# Integration Patterns

How upstream services (billing, payment, webhooks) should call the
ledger service safely.

## 1. Idempotent webhook posting

The webhook may redeliver. Your queue may replay. Network errors may
cause retries. Without idempotency, every retry duplicates the books.

**Pattern**: every posting carries an `idempotency_key` derived from
the upstream system's natural id:

```go
key := fmt.Sprintf("webhook:%s:%s", provider, providerTxnID)

client.CreateTransaction(ctx, &ledgerv1.CreateTransactionRequest{
    Id: util.IDString(),  // any unique id; the dedup is via the key
    Currency: "UGX",
    Type: ledgerv1.TransactionType_NORMAL,
    Cleared: true,
    Data: structFromMap(map[string]string{
        "idempotency_key": key,
        "external_ref":    providerTxnID,
        "source":          provider,
    }),
    Entries: entries,
})
```

What happens under concurrent delivery of the same webhook:

- The first request wins. Inserts the transaction with `idempotency_key = K`.
- The second sees a UNIQUE-constraint violation on `idempotency_key`.
- The handler catches it, fetches the existing transaction by key, and
  returns it to the caller as if the second call had been the original.
- Both callers see the same Transaction.ID and entries.

If two requests with the **same idempotency_key but different entries**
arrive (caller bug), the second is rejected with `AlreadyExists` and an
"idempotency_key reused with different entries" message.

## 2. Two-phase settlement (pending → posted)

For asynchronous settlement (mobile money, bank transfer), do not commit
to balance until the provider confirms. Use `cleared=false` initially,
then transition via `UpdateTransaction` with `cleared_at`:

```go
// 1. User initiates a deposit. Provider returns "pending".
client.CreateTransaction(ctx, &ledgerv1.CreateTransactionRequest{
    Id: depositID,
    Currency: "UGX",
    Type: ledgerv1.TransactionType_NORMAL,
    Cleared: false,  // → status=PENDING; contributes to un_cleared_balance
    Data: idempotency(...),
    Entries: entries,
})

// 2. Provider confirms via webhook.
client.UpdateTransaction(ctx, &ledgerv1.UpdateTransactionRequest{
    Id: depositID,
    ClearedAt: time.Now().Format("2006-01-02T15:04:05.999999999"),
})
// → status=POSTED, contributes to balance.

// 2'. Or provider rejects via webhook.
client.MarkTransactionFailed(ctx, &ledgerv1.MarkTransactionFailedRequest{
    Id: depositID,
})
// → status=FAILED, no balance impact.
```

## 3. Reversal (correcting a posted transaction)

You cannot delete or edit a posted transaction — accounting truth must
preserve the audit trail. To correct, post a REVERSAL:

```go
client.ReverseTransaction(ctx, &ledgerv1.ReverseTransactionRequest{
    Id: "deposit-001",
})
// Creates "deposit-001_REVERSAL" with entries flipped (debit ↔ credit).
// Original transitions to status=REVERSED in the same DB transaction.
```

Net balance impact is zero (original +X is cancelled by REVERSAL -X)
but both rows stay visible in the journal for the audit trail.

## 4. Cross-book settlements

A transaction lives in exactly one book. To move money from one book to
another (e.g. a member's customer book pays a fee to the platform book),
post **two separate transactions** linked by `external_ref`:

```go
settlementRef := "settlement-2026-05-11-batch-42"

// 1. Customer book: debit Customer Wallet, credit Settlement Out.
client.CreateTransaction(ctx, txnIn(customerBookID, settlementRef))

// 2. Platform book: debit Settlement In, credit Fee Income.
client.CreateTransaction(ctx, txnOut(platformBookID, settlementRef))
```

`SearchTransactions` on `external_ref` returns the linked pair.

## 5. Handling concurrent same-account postings

The ledger is designed for concurrent writes. Atomicity is enforced at
the DB layer:

- Parent transaction + child entries commit or roll back together.
- Status transitions (pending → posted, posted → reversed, etc.) use
  CAS-style WHERE clauses so racing updates lose cleanly without
  producing half-applied state.
- Balance reads are computed live from entries via a LATERAL subquery,
  so they reflect the latest committed state of every concurrent
  posting.

You do **not** need application-level locking for ledger operations.

## 6. Audit trail

Every row carries:

- `created_at` / `created_by` — when and by whom (from auth claims)
- `modified_at` / `modified_by` — last update
- `version` — optimistic-lock counter incremented on every save
- Status timestamps: `posted_at` / `voided_at` mark the lifecycle moves
- `data` JSONB — caller-supplied metadata (reconciliation tags, refs)

Combined with the always-on tenancy columns (`tenant_id` /
`partition_id` / `access_id`), this gives a complete audit trail of who
posted what when from where.

## 7. Backpressure and rate

The ledger is built on a worker-pool pattern for searches and a
connection-pooled GORM stack for writes. Realistic throughput on a
modest Postgres:

- Single-node writes: ~500–1,500 atomic postings/sec (each = 1 parent + N
  entries) depending on entry count and DB latency.
- Reads: trivially scaled via read replicas — `pool.DB(ctx, true)` routes
  to replicas when configured.

For higher write throughput, batch transactions on the caller side
where possible (one Transaction with many entries beats many one-entry
transactions).

## 8. Reconciliation

Three patterns:

### a) External-ref reconciliation

Provider sends a daily settlement file with their transaction ids.
For each row:

```go
existing, _ := client.SearchTransactions(ctx, &commonv1.SearchRequest{
    Query: fmt.Sprintf(`{"must":{"fields":[{"external_ref":{"eq":"%s"}}]}}`, providerRef),
})
// If absent, investigate the gap.
// If present, confirm the amount matches.
```

### b) Trial-balance integrity check

Run `GetTrialBalance(currency=...)` on a schedule. Every currency's
`IsBalanced` must be `true`. If it isn't, the books are corrupt — page
oncall.

### c) Balance-from-source check

For each cash/bank/mobile-money account, compare the ledger's computed
balance against the provider's reported balance. The diff is your
unposted activity (which should be small and matched against the
provider's pending queue).

## 9. Reservations

For pending authorisations (e.g. card holds), use `transaction_type =
RESERVATION`. These are single-entry transactions that contribute to
`reserved_balance` only — they don't affect `balance` or
`un_cleared_balance`. When the authorisation completes, post a normal
transaction and (optionally) reverse the reservation.

## 10. Domain services that use this ledger as their only journal

A domain service that keeps no journal of its own — a group-finance
service recognising contributions, loans, penalties and distributions —
needs four things from here: a book and chart it can open on first use,
postings keyed by the fact they recognise, dimensions that travel with
the posting, and reversals that name what they undo.

### a) First use of an entity: the bootstrap sequence

Run this on first use of a group (and again whenever you are unsure —
every call is safe to repeat and returns what already exists):

1. `CreateBook{id: <group id>, name, type: "group", currency}` — one
   book per group. Passing your own id makes the book addressable by the
   identifier you already have, and makes the call replayable.
2. `CreateLedger{id: "<group id>-<type>", type, data: {"book_id": <group id>}}`
   for each `LedgerType` your chart uses (ASSET, LIABILITY, CAPITAL,
   INCOME, EXPENSE). Accounts inherit `book_id` from their ledger, so
   the ledgers must carry it or postings cannot be scoped to the book.
3. `CreateAccount{id: "<group id>-<code>", ledger_id, currency, data: {dimensions}}`
   for each chart code (1000-series cash by bucket, 1100 receivables,
   1200 loan principal, 2000 member savings liabilities, 4000 interest
   income, 5000-series expenses, …). Member sub-accounts get one account
   each, carrying `member_id` in `data`.

Account and ledger ids are `[0-9a-z_-]{3,40}`, so derive them from short
identifiers; where a group id plus a member id would exceed the limit,
use a stable digest of the member id and keep the readable `member_id`
in the account's `data`.

Repeating any of these three returns the existing book, ledger or
account. Reusing an id for something materially different — another book
type, another ledger type, another account currency — is rejected.

### b) Posting a recognition

```go
client.CreateTransaction(ctx, &ledgerv1.CreateTransactionRequest{
    Id:           util.IDString(),        // any unique id; dedup is by the key
    Currency:     "UGX",
    Type:         ledgerv1.TransactionType_NORMAL,
    Cleared:      true,                   // SETTLED recognition; false for PROVISIONAL
    TransactedAt: fact.OccurredAt.Format(time.RFC3339),

    IdempotencyKey: fact.EventID,          // the fact being recognised
    ExternalRef:    fact.SettlementRef,
    Source:         "gfos",
    BookId:         fact.GroupID,

    Data:    dimensions(fact),             // see (c)
    Entries: entries,                      // debits = credits, per currency
})
```

`idempotency_key`, `external_ref`, `source` and `book_id` are fields 8-11
on the request. Until they reach the generated stubs, send the same four
values in `data` under the identical key names — the server reads either,
and a populated typed field wins.

**Idempotency semantics.** A create whose key already exists returns the
stored transaction, with the same id and entries, and posts nothing new.
The response is a `CreateTransactionResponse` like any other, so a caller
cannot tell a first post from a replay — which is the point. Enforcement
is the partial unique index `idx_transactions_idempotency_key` on
`transactions (idempotency_key) WHERE idempotency_key IS NOT NULL AND
idempotency_key <> ''`: the service inserts first and resolves the unique
violation, so concurrent callers converge on one row rather than racing a
read-then-write. Reusing a key with materially different entries is
rejected as a conflict rather than silently returning the earlier posting.

### c) Dimensions

Dimensions ride in `data` under a fixed key vocabulary
(`models/refs.go` is the contract): `group_id`, `member_id`, `asset_id`,
`bucket_id`, `intent_id`, `settlement_ref`, `accounting_period`,
`event_id`, `event_name`, `entry_state`, `valuation_date`,
`constitution_hash`, `jurisdiction`, `value_location`.

`group_id` + `accounting_period` and `intent_id` carry btree expression
indexes for period reporting and for tracing a value movement; the rest
are served by the GIN index on `data`. `settlement_ref` is also sent as
`external_ref` and `event_id` as `idempotency_key`, so both are covered
by their own indexed columns.

Dimensions that differ per line — the member a savings liability belongs
to, the bucket a cash line sits in — belong on the account, because an
entry has no `data` of its own. Give each such account its own row in the
chart and carry the dimension in the account's `data`.

### d) Reversals

`ReverseTransaction` posts the contra entries as a new transaction whose
`reversed_transaction_id` is the original, and flips the original to
REVERSED in the same database transaction. The reversal keeps the
original's dimensions but not its `event_id` / `idempotency_key`: the
contra posting is caused by its own fact and must not claim to recognise
the movement it undoes.

Unlike a create, a reversal is **not** idempotent: a second
`ReverseTransaction` on an already-reversed transaction is rejected, by
design, so a double correction cannot slip through. A consumer that must
tolerate redelivery treats that rejection as "already reversed" and reads
the reversal back at `<original id>_REVERSAL`, which is where it always
is.
