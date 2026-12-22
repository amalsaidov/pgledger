package pgledger

import (
	"context"
	"errors"
	"testing"
)

func newTestLedger(t *testing.T) *Ledger {
	t.Helper()
	l := New(NewMemStore())
	mustCreate(t, l, Account{ID: "cash", Currency: "USD", Kind: Asset})
	mustCreate(t, l, Account{ID: "revenue", Currency: "USD", Kind: Revenue})
	mustCreate(t, l, Account{ID: "wallet", Currency: "USD", Kind: Asset, AllowNegative: true})
	return l
}

func mustCreate(t *testing.T, l *Ledger, a Account) {
	t.Helper()
	if err := l.CreateAccount(context.Background(), a); err != nil {
		t.Fatalf("CreateAccount(%s): %v", a.ID, err)
	}
}

func balanced(key string, debitAcc, creditAcc string, amt Money) Transaction {
	return Transaction{
		IdempotencyKey: key,
		Postings: []Posting{
			{AccountID: debitAcc, Amount: amt, Direction: Debit},
			{AccountID: creditAcc, Amount: amt, Direction: Credit},
		},
	}
}

func TestValidatePostings(t *testing.T) {
	tests := []struct {
		name    string
		ps      []Posting
		wantErr error
	}{
		{
			name: "balanced",
			ps: []Posting{
				{AccountID: "a", Amount: 100, Direction: Debit},
				{AccountID: "b", Amount: 100, Direction: Credit},
			},
			wantErr: nil,
		},
		{
			name: "unbalanced",
			ps: []Posting{
				{AccountID: "a", Amount: 100, Direction: Debit},
				{AccountID: "b", Amount: 99, Direction: Credit},
			},
			wantErr: ErrUnbalanced,
		},
		{
			name:    "single posting",
			ps:      []Posting{{AccountID: "a", Amount: 100, Direction: Debit}},
			wantErr: ErrEmptyTransaction,
		},
		{
			name: "no credit side",
			ps: []Posting{
				{AccountID: "a", Amount: 50, Direction: Debit},
				{AccountID: "b", Amount: 50, Direction: Debit},
			},
			wantErr: ErrEmptyTransaction,
		},
		{
			name: "non-positive amount",
			ps: []Posting{
				{AccountID: "a", Amount: 0, Direction: Debit},
				{AccountID: "b", Amount: 0, Direction: Credit},
			},
			wantErr: ErrNonPositiveAmount,
		},
		{
			name: "negative amount",
			ps: []Posting{
				{AccountID: "a", Amount: -5, Direction: Debit},
				{AccountID: "b", Amount: -5, Direction: Credit},
			},
			wantErr: ErrNonPositiveAmount,
		},
		{
			name: "multi-leg balanced",
			ps: []Posting{
				{AccountID: "a", Amount: 70, Direction: Debit},
				{AccountID: "b", Amount: 30, Direction: Debit},
				{AccountID: "c", Amount: 100, Direction: Credit},
			},
			wantErr: nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePostings(tc.ps)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidatePostings = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestTransferRejectsMissingKey(t *testing.T) {
	l := newTestLedger(t)
	tx := balanced("", "cash", "revenue", 100)
	if _, err := l.Transfer(context.Background(), tx); !errors.Is(err, ErrMissingKey) {
		t.Fatalf("want ErrMissingKey, got %v", err)
	}
}

func TestTransferAppliesAndComputesBalances(t *testing.T) {
	l := newTestLedger(t)
	ctx := context.Background()

	res, err := l.Transfer(ctx, balanced("t1", "cash", "revenue", 500))
	if err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	if !res.Applied {
		t.Fatal("first transfer should be Applied")
	}

	cash, _ := l.Balance(ctx, "cash")
	rev, _ := l.Balance(ctx, "revenue")
	if cash.Amount != 500 { // asset, debit-normal
		t.Errorf("cash balance = %d, want 500", cash.Amount)
	}
	if rev.Amount != 500 { // revenue, credit-normal
		t.Errorf("revenue balance = %d, want 500", rev.Amount)
	}
}

func TestIdempotentReplay(t *testing.T) {
	l := newTestLedger(t)
	ctx := context.Background()
	tx := balanced("dup", "cash", "revenue", 250)

	r1, err := l.Transfer(ctx, tx)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	r2, err := l.Transfer(ctx, tx)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !r1.Applied || r2.Applied {
		t.Fatalf("Applied flags = %v,%v; want true,false", r1.Applied, r2.Applied)
	}
	if r1.ID != r2.ID {
		t.Fatalf("replay returned different id: %s vs %s", r1.ID, r2.ID)
	}
	cash, _ := l.Balance(ctx, "cash")
	if cash.Amount != 250 {
		t.Fatalf("balance after replay = %d, want 250 (no double post)", cash.Amount)
	}
}

func TestKeyReuseWithDifferentBody(t *testing.T) {
	l := newTestLedger(t)
	ctx := context.Background()
	if _, err := l.Transfer(ctx, balanced("k", "cash", "revenue", 100)); err != nil {
		t.Fatalf("first: %v", err)
	}
	_, err := l.Transfer(ctx, balanced("k", "cash", "revenue", 200))
	if !errors.Is(err, ErrKeyReused) {
		t.Fatalf("want ErrKeyReused, got %v", err)
	}
}

func TestInsufficientFunds(t *testing.T) {
	l := newTestLedger(t)
	ctx := context.Background()
	// cash is a non-negative asset with a zero balance. Crediting it (moving
	// money out of it) would drive its normal debit balance negative, which
	// must be rejected.
	reject := balanced("of", "wallet", "cash", 10) // debit wallet, credit cash
	if _, err := l.Transfer(ctx, reject); !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
	// wallet allows negative, so crediting it below zero succeeds.
	ok := balanced("neg", "cash", "wallet", 10) // debit cash, credit wallet
	if _, err := l.Transfer(ctx, ok); err != nil {
		t.Fatalf("wallet allows negative but got: %v", err)
	}
	w, _ := l.Balance(ctx, "wallet")
	if w.Amount != -10 {
		t.Fatalf("wallet balance = %d, want -10", w.Amount)
	}
}

func TestCurrencyMismatch(t *testing.T) {
	l := New(NewMemStore())
	ctx := context.Background()
	mustCreate(t, l, Account{ID: "usd", Currency: "USD", Kind: Asset, AllowNegative: true})
	mustCreate(t, l, Account{ID: "eur", Currency: "EUR", Kind: Asset, AllowNegative: true})
	tx := balanced("fx", "usd", "eur", 100)
	if _, err := l.Transfer(ctx, tx); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("want ErrCurrencyMismatch, got %v", err)
	}
}

func TestAccountNotFound(t *testing.T) {
	l := newTestLedger(t)
	tx := balanced("x", "cash", "ghost", 100)
	if _, err := l.Transfer(context.Background(), tx); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("want ErrAccountNotFound, got %v", err)
	}
}

func TestDuplicateAccount(t *testing.T) {
	l := New(NewMemStore())
	mustCreate(t, l, Account{ID: "a", Currency: "USD", Kind: Asset})
	if err := l.CreateAccount(context.Background(), Account{ID: "a", Currency: "USD", Kind: Asset}); !errors.Is(err, ErrDuplicateAccount) {
		t.Fatalf("want ErrDuplicateAccount, got %v", err)
	}
}

func TestCreateAccountRejectsUnknownKind(t *testing.T) {
	l := New(NewMemStore())
	ctx := context.Background()
	// Kind is a small enum (Asset..Expense). An out-of-range value is a caller
	// bug, not a valid account: it must be rejected, not silently stored and
	// then treated as credit-normal.
	err := l.CreateAccount(ctx, Account{ID: "x", Currency: "USD", Kind: Kind(99)})
	if !errors.Is(err, ErrInvalidKind) {
		t.Fatalf("want ErrInvalidKind for out-of-range kind, got %v", err)
	}
	// The account must not have been created.
	if _, err := l.Balance(ctx, "x"); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("account should not exist after rejected create, got balance err %v", err)
	}
	// Every valid kind is still accepted.
	for _, k := range []Kind{Asset, Liability, Equity, Revenue, Expense} {
		if err := l.CreateAccount(ctx, Account{ID: "ok-" + k.String(), Currency: "USD", Kind: k}); err != nil {
			t.Fatalf("valid kind %v rejected: %v", k, err)
		}
	}
}

func TestHistoryNewestFirst(t *testing.T) {
	l := newTestLedger(t)
	ctx := context.Background()
	for i, amt := range []Money{10, 20, 30} {
		if _, err := l.Transfer(ctx, balanced("h"+string(rune('0'+i)), "cash", "revenue", amt)); err != nil {
			t.Fatalf("transfer %d: %v", i, err)
		}
	}
	hist, err := l.History(ctx, "cash", 10, 0)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(hist) != 3 {
		t.Fatalf("history len = %d, want 3", len(hist))
	}
	if hist[0].Amount != 30 || hist[2].Amount != 10 {
		t.Fatalf("history not newest-first: %v", hist)
	}
}
