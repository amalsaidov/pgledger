package pgledger

import (
	"context"
	"fmt"
	"testing"
)

// BenchmarkTransfer measures single-threaded transfer throughput against the
// in-memory store, which isolates the ledger's own overhead from any database
// round-trip. Run: go test -bench=Transfer -benchmem
func BenchmarkTransfer(b *testing.B) {
	l := New(NewMemStore())
	ctx := context.Background()
	if err := l.CreateAccount(ctx, Account{ID: "a", Currency: "USD", Kind: Asset, AllowNegative: true}); err != nil {
		b.Fatal(err)
	}
	if err := l.CreateAccount(ctx, Account{ID: "b", Currency: "USD", Kind: Asset, AllowNegative: true}); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := l.Transfer(ctx, Transaction{
			IdempotencyKey: fmt.Sprintf("b%d", i),
			Postings: []Posting{
				{AccountID: "a", Amount: 1, Direction: Debit},
				{AccountID: "b", Amount: 1, Direction: Credit},
			},
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkValidatePostings measures the pure invariant check in isolation.
func BenchmarkValidatePostings(b *testing.B) {
	ps := []Posting{
		{AccountID: "a", Amount: 70, Direction: Debit},
		{AccountID: "b", Amount: 30, Direction: Debit},
		{AccountID: "c", Amount: 100, Direction: Credit},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ValidatePostings(ps); err != nil {
			b.Fatal(err)
		}
	}
}
