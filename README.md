# pgledger

An embeddable, in-process **double-entry ledger** for Go that persists to the
Postgres you already run. It's a library, not a service and not a separate
datastore: bring your own `*sql.DB`, and pgledger gives you correct, idempotent,
auditable money movement with the accounting rules enforced for you.

> TigerBeetle-style guarantees, SQLite-style deployment.

[![CI](https://github.com/amalsaidov/pgledger/actions/workflows/ci.yml/badge.svg)](https://github.com/amalsaidov/pgledger/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/amalsaidov/pgledger.svg)](https://pkg.go.dev/github.com/amalsaidov/pgledger)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

## Why

Every ledger-grade accounting system in the Go ecosystem makes you run another
thing: TigerBeetle is a separate database, Formance/Blnk/Midaz are services you
deploy and call over HTTP. If you already have a Postgres-backed Go service and
just need correct double-entry accounting *inside* it, that's a lot of moving
parts for a problem that is fundamentally a few tables and some invariants.

pgledger is those tables and those invariants, as a dependency-free library:

- **Double entry, enforced.** Every transaction's debits must equal its credits
  or the whole transaction is rejected — atomically.
- **Idempotent by key.** Each transaction carries a client idempotency key.
  Replays return the original result and never post twice, so retries and
  at-least-once delivery are safe.
- **Append-only and auditable.** Postings are immutable; balances are derived
  from them, never edited in place.
- **Concurrency-correct.** Transfers run in one serialized database transaction
  with balance rows locked in a deterministic order — no lost updates, no
  negative-balance races.
- **No floats, ever.** Money is an integer count of minor units.
- **Zero dependencies** in the core module.

## Install

```sh
go get github.com/amalsaidov/pgledger
```

## Quickstart

```go
package main

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/amalsaidov/pgledger"
	_ "github.com/lib/pq" // or any Postgres driver
)

func main() {
	db, _ := sql.Open("postgres", "postgres://localhost/mydb?sslmode=disable")
	ctx := context.Background()

	// Create the tables (idempotent; or run schema.sql with your own tool).
	if err := pgledger.Migrate(ctx, db); err != nil {
		panic(err)
	}

	l := pgledger.New(pgledger.NewPGStore(db))

	l.CreateAccount(ctx, pgledger.Account{ID: "alice:cash", Currency: "USD", Kind: pgledger.Asset})
	l.CreateAccount(ctx, pgledger.Account{ID: "revenue", Currency: "USD", Kind: pgledger.Revenue})

	// Record $5.00 of revenue. Debits must equal credits.
	res, err := l.Transfer(ctx, pgledger.Transaction{
		IdempotencyKey: "invoice-1001",
		Postings: []pgledger.Posting{
			{AccountID: "alice:cash", Amount: 500, Direction: pgledger.Debit},
			{AccountID: "revenue", Amount: 500, Direction: pgledger.Credit},
		},
	})
	fmt.Println(res.Applied, err) // true <nil>

	// Retrying the same key is a no-op.
	res, _ = l.Transfer(ctx, pgledger.Transaction{
		IdempotencyKey: "invoice-1001",
		Postings: []pgledger.Posting{
			{AccountID: "alice:cash", Amount: 500, Direction: pgledger.Debit},
			{AccountID: "revenue", Amount: 500, Direction: pgledger.Credit},
		},
	})
	fmt.Println(res.Applied) // false

	bal, _ := l.Balance(ctx, "alice:cash")
	fmt.Println(bal.Amount) // 500
}
```

Prefer an in-memory ledger for tests or for a non-durable embedding? Swap the
store — the behaviour is identical:

```go
l := pgledger.New(pgledger.NewMemStore())
```

## Account kinds

`Kind` fixes which side increases an account's balance, following standard
accounting:

| Kind                         | Increases on |
| ---------------------------- | ------------ |
| `Asset`, `Expense`           | Debit        |
| `Liability`, `Equity`, `Revenue` | Credit   |

`Balance` is reported on the account's normal side. Set `AllowNegative: true`
on an account to permit its normal-side balance to go below zero; otherwise a
transaction that would overdraw it is rejected with `ErrInsufficientFunds`.

## Correctness

The invariants are the product, so they're tested as such:

- **Property tests** apply thousands of random balanced transfers and assert
  global conservation (the sum of all balances stays exactly zero) and that
  non-negative accounts never go negative.
- **Concurrency tests** hammer shared accounts from many goroutines under
  `-race` and assert conservation and exactly-once idempotency.
- The same suite runs against real Postgres in CI (see `integration/`).

Run them:

```sh
go test -race ./...
```

## Performance

The ledger's own overhead is small; in practice your throughput ceiling is
Postgres, not pgledger. Measured on an Apple M-series laptop against the
in-memory store (`go test -bench`):

| Benchmark             | Time       | Throughput              |
| --------------------- | ---------- | ----------------------- |
| `Transfer` (MemStore) | ~1.2 µs/op | ~800k transfers/sec     |
| `ValidatePostings`    | ~6 ns/op   | the invariant is free   |

The MemStore figure is the library's intrinsic cost per transfer; with a
`PGStore` the limiting factor is your database's transaction throughput and
round-trip latency. Reproduce with `go test -bench=Transfer -benchmem`.

## Status

v0.1 — the core is stable and tested. On the roadmap: holds/authorizations,
multi-currency conversion, snapshotting, and an optional thin HTTP layer. API
may still change before v1.0.

## License

MIT — see [LICENSE](LICENSE).
