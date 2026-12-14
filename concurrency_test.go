package pgledger

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
)

// TestConcurrentTransfersConserve hammers a fixed set of accounts from many
// goroutines and asserts the global conservation invariant still holds. Run
// with -race to catch data races in the Store. Because every transfer is
// balanced, the sum of all normal-side balances must be exactly zero at the end.
func TestConcurrentTransfersConserve(t *testing.T) {
	const (
		nAccounts    = 6
		nGoroutines  = 16
		perGoroutine = 400
	)
	l := New(NewMemStore())
	ctx := context.Background()
	ids := make([]string, nAccounts)
	for i := range ids {
		ids[i] = fmt.Sprintf("c%d", i)
		mustCreate(t, l, Account{ID: ids[i], Currency: "USD", Kind: Asset, AllowNegative: true})
	}

	var wg sync.WaitGroup
	for g := 0; g < nGoroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(g) + 100))
			for i := 0; i < perGoroutine; i++ {
				a := rng.Intn(nAccounts)
				b := rng.Intn(nAccounts)
				if a == b {
					continue
				}
				amt := Money(rng.Int63n(1000) + 1)
				tx := Transaction{
					IdempotencyKey: fmt.Sprintf("g%d-i%d", g, i),
					Postings: []Posting{
						{AccountID: ids[a], Amount: amt, Direction: Debit},
						{AccountID: ids[b], Amount: amt, Direction: Credit},
					},
				}
				if _, err := l.Transfer(ctx, tx); err != nil {
					t.Errorf("g%d i%d: %v", g, i, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	if got := sumNormalBalances(t, l, ids); got != 0 {
		t.Fatalf("conservation violated after concurrent load: sum=%d", got)
	}
}

// TestConcurrentIdempotency fires the same transaction from many goroutines at
// once and asserts it is applied exactly once.
func TestConcurrentIdempotency(t *testing.T) {
	l := New(NewMemStore())
	ctx := context.Background()
	mustCreate(t, l, Account{ID: "src", Currency: "USD", Kind: Asset, AllowNegative: true})
	mustCreate(t, l, Account{ID: "dst", Currency: "USD", Kind: Asset, AllowNegative: true})

	tx := balanced("once", "src", "dst", 1000)
	var applied int64
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := l.Transfer(ctx, tx)
			if err != nil {
				t.Errorf("transfer: %v", err)
				return
			}
			if res.Applied {
				atomic.AddInt64(&applied, 1)
			}
		}()
	}
	wg.Wait()

	if applied != 1 {
		t.Fatalf("transaction applied %d times, want exactly 1", applied)
	}
	// src is debited (debit-normal asset), so it reads +1000 exactly once.
	src, _ := l.Balance(ctx, "src")
	if src.Amount != 1000 {
		t.Fatalf("src balance = %d, want 1000 (applied once)", src.Amount)
	}
}
