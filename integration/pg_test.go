// Package integration exercises the Postgres-backed PGStore against a real
// database. It is a separate module so the root pgledger module stays
// dependency-free. Set PGLEDGER_TEST_DSN (e.g. in CI) to run it; without it the
// tests skip.
package integration

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/amalsaidov/pgledger"
	_ "github.com/lib/pq"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("PGLEDGER_TEST_DSN")
	if dsn == "" {
		t.Skip("PGLEDGER_TEST_DSN not set; skipping Postgres integration tests")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ctx := context.Background()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if err := pgledger.Migrate(ctx, db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Clean slate.
	for _, tbl := range []string{"pgledger_postings", "pgledger_transactions", "pgledger_balances", "pgledger_accounts"} {
		if _, err := db.ExecContext(ctx, "TRUNCATE "+tbl+" CASCADE"); err != nil {
			t.Fatalf("truncate %s: %v", tbl, err)
		}
	}
	return db
}

func TestPGTransferAndIdempotency(t *testing.T) {
	db := openDB(t)
	defer db.Close()
	l := pgledger.New(pgledger.NewPGStore(db))
	ctx := context.Background()

	must := func(err error) {
		if err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	must(l.CreateAccount(ctx, pgledger.Account{ID: "cash", Currency: "USD", Kind: pgledger.Asset, AllowNegative: true}))
	must(l.CreateAccount(ctx, pgledger.Account{ID: "rev", Currency: "USD", Kind: pgledger.Revenue}))

	tx := pgledger.Transaction{
		IdempotencyKey: "pg-1",
		Postings: []pgledger.Posting{
			{AccountID: "cash", Amount: 500, Direction: pgledger.Debit},
			{AccountID: "rev", Amount: 500, Direction: pgledger.Credit},
		},
	}
	r1, err := l.Transfer(ctx, tx)
	if err != nil || !r1.Applied {
		t.Fatalf("first transfer: res=%+v err=%v", r1, err)
	}
	r2, err := l.Transfer(ctx, tx)
	if err != nil || r2.Applied {
		t.Fatalf("replay should be idempotent: res=%+v err=%v", r2, err)
	}

	cash, _ := l.Balance(ctx, "cash")
	if cash.Amount != 500 {
		t.Fatalf("cash = %d, want 500 (no double post)", cash.Amount)
	}
}

// TestPGConcurrentConservation runs concurrent transfers against Postgres and
// asserts the global conservation invariant, mirroring the MemStore test.
func TestPGConcurrentConservation(t *testing.T) {
	db := openDB(t)
	defer db.Close()
	l := pgledger.New(pgledger.NewPGStore(db))
	ctx := context.Background()

	const nAccounts = 5
	ids := make([]string, nAccounts)
	for i := range ids {
		ids[i] = fmt.Sprintf("c%d", i)
		if err := l.CreateAccount(ctx, pgledger.Account{ID: ids[i], Currency: "USD", Kind: pgledger.Asset, AllowNegative: true}); err != nil {
			t.Fatalf("create: %v", err)
		}
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				a := (g + i) % nAccounts
				b := (g + i + 1) % nAccounts
				tx := pgledger.Transaction{
					IdempotencyKey: fmt.Sprintf("g%d-%d", g, i),
					Postings: []pgledger.Posting{
						{AccountID: ids[a], Amount: 100, Direction: pgledger.Debit},
						{AccountID: ids[b], Amount: 100, Direction: pgledger.Credit},
					},
				}
				// Serialization failures are legitimate under SERIALIZABLE; retry
				// a bounded number of times. The idempotency key makes retries
				// safe: a committed transaction is never applied twice.
				var lastErr error
				for attempt := 0; attempt < 50; attempt++ {
					if _, lastErr = l.Transfer(ctx, tx); lastErr == nil {
						break
					}
				}
				if lastErr != nil {
					t.Errorf("g%d i%d exhausted retries: %v", g, i, lastErr)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	var total pgledger.Money
	for _, id := range ids {
		b, err := l.Balance(ctx, id)
		if err != nil {
			t.Fatalf("balance: %v", err)
		}
		total += b.Amount
	}
	if total != 0 {
		t.Fatalf("conservation violated on Postgres: sum=%d", total)
	}
}
