package pgledger

import (
	"context"
	"fmt"
	"math/rand"
	"testing"
)

// sumNormalBalances returns the sum of every account's normal-side balance.
// For a set of debit-normal accounts, a correct double-entry ledger keeps this
// sum at exactly zero no matter what balanced transactions are applied: every
// debit that raises one account is matched by a credit that lowers another.
func sumNormalBalances(t *testing.T, l *Ledger, ids []string) Money {
	t.Helper()
	var total Money
	for _, id := range ids {
		b, err := l.Balance(context.Background(), id)
		if err != nil {
			t.Fatalf("Balance(%s): %v", id, err)
		}
		total += b.Amount
	}
	return total
}

// TestPropertyConservation applies thousands of random balanced transfers
// between debit-normal accounts and asserts the global invariant (sum of
// balances == 0) holds throughout.
func TestPropertyConservation(t *testing.T) {
	const nAccounts = 8
	ids := make([]string, nAccounts)
	l := New(NewMemStore())
	ctx := context.Background()
	for i := range ids {
		ids[i] = fmt.Sprintf("acct%d", i)
		// Asset (debit-normal), negative allowed so random transfers are not rejected.
		mustCreate(t, l, Account{ID: ids[i], Currency: "USD", Kind: Asset, AllowNegative: true})
	}

	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 5000; i++ {
		a := rng.Intn(nAccounts)
		b := rng.Intn(nAccounts)
		if a == b {
			continue
		}
		amt := Money(rng.Int63n(1_000_000) + 1)
		tx := Transaction{
			IdempotencyKey: fmt.Sprintf("p%d", i),
			Postings: []Posting{
				{AccountID: ids[a], Amount: amt, Direction: Debit},
				{AccountID: ids[b], Amount: amt, Direction: Credit},
			},
		}
		if _, err := l.Transfer(ctx, tx); err != nil {
			t.Fatalf("iter %d transfer: %v", i, err)
		}
		if got := sumNormalBalances(t, l, ids); got != 0 {
			t.Fatalf("iter %d: conservation violated, sum=%d", i, got)
		}
	}
}

// TestPropertyIdempotency asserts that replaying any already-applied transaction
// an arbitrary number of times never changes balances.
func TestPropertyIdempotency(t *testing.T) {
	l := New(NewMemStore())
	ctx := context.Background()
	mustCreate(t, l, Account{ID: "src", Currency: "USD", Kind: Asset, AllowNegative: true})
	mustCreate(t, l, Account{ID: "dst", Currency: "USD", Kind: Asset, AllowNegative: true})

	rng := rand.New(rand.NewSource(2))
	for i := 0; i < 500; i++ {
		amt := Money(rng.Int63n(10_000) + 1)
		tx := balanced(fmt.Sprintf("idem%d", i), "src", "dst", amt)
		if _, err := l.Transfer(ctx, tx); err != nil {
			t.Fatalf("apply: %v", err)
		}
		before, _ := l.Balance(ctx, "dst")
		replays := rng.Intn(4)
		for r := 0; r < replays; r++ {
			res, err := l.Transfer(ctx, tx)
			if err != nil {
				t.Fatalf("replay: %v", err)
			}
			if res.Applied {
				t.Fatalf("replay reported Applied=true")
			}
		}
		after, _ := l.Balance(ctx, "dst")
		if before.Amount != after.Amount {
			t.Fatalf("balance changed on replay: %d -> %d", before.Amount, after.Amount)
		}
	}
}
