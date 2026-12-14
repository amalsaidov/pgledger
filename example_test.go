package pgledger_test

import (
	"context"
	"fmt"

	"github.com/amalsaidov/pgledger"
)

// Example shows the core workflow against the in-memory store: create accounts,
// post a balanced transaction, and read a balance. The same code works with a
// PGStore — only the store constructor changes.
func Example() {
	ctx := context.Background()
	l := pgledger.New(pgledger.NewMemStore())

	l.CreateAccount(ctx, pgledger.Account{ID: "alice:cash", Currency: "USD", Kind: pgledger.Asset})
	l.CreateAccount(ctx, pgledger.Account{ID: "revenue", Currency: "USD", Kind: pgledger.Revenue})

	res, err := l.Transfer(ctx, pgledger.Transaction{
		IdempotencyKey: "invoice-1001",
		Postings: []pgledger.Posting{
			{AccountID: "alice:cash", Amount: 500, Direction: pgledger.Debit},
			{AccountID: "revenue", Amount: 500, Direction: pgledger.Credit},
		},
	})
	fmt.Printf("applied=%v err=%v\n", res.Applied, err)

	// Retrying the same idempotency key is a safe no-op.
	res, _ = l.Transfer(ctx, pgledger.Transaction{
		IdempotencyKey: "invoice-1001",
		Postings: []pgledger.Posting{
			{AccountID: "alice:cash", Amount: 500, Direction: pgledger.Debit},
			{AccountID: "revenue", Amount: 500, Direction: pgledger.Credit},
		},
	})
	fmt.Printf("replay applied=%v\n", res.Applied)

	bal, _ := l.Balance(ctx, "alice:cash")
	fmt.Printf("cash=%d %s\n", bal.Amount, bal.Currency)

	// Output:
	// applied=true err=<nil>
	// replay applied=false
	// cash=500 USD
}

// ExampleLedger_Transfer shows that an unbalanced transaction is rejected: the
// debits (100) do not equal the credits (90).
func ExampleLedger_Transfer() {
	ctx := context.Background()
	l := pgledger.New(pgledger.NewMemStore())
	l.CreateAccount(ctx, pgledger.Account{ID: "a", Currency: "USD", Kind: pgledger.Asset, AllowNegative: true})
	l.CreateAccount(ctx, pgledger.Account{ID: "b", Currency: "USD", Kind: pgledger.Asset, AllowNegative: true})

	_, err := l.Transfer(ctx, pgledger.Transaction{
		IdempotencyKey: "bad-1",
		Postings: []pgledger.Posting{
			{AccountID: "a", Amount: 100, Direction: pgledger.Debit},
			{AccountID: "b", Amount: 90, Direction: pgledger.Credit},
		},
	})
	fmt.Println(err)
	// Output:
	// pgledger: transaction debits do not equal credits
}
