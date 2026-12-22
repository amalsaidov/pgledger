// Package pgledger is an embeddable, in-process double-entry ledger that
// persists to a Postgres database you already run. It is a library, not a
// service or a separate datastore: you bring your own *sql.DB (or any Store),
// and pgledger gives you correct, idempotent, auditable money movement with
// the accounting invariants enforced for you.
//
// The three guarantees pgledger exists to provide:
//
//   - Double entry: every transaction's debits must equal its credits, or the
//     whole transaction is rejected atomically.
//   - Idempotency: each transaction carries a client-supplied key; replaying it
//     returns the original result and never posts twice.
//   - Auditability: postings are append-only; balances are derived from them
//     and are never mutated in place.
package pgledger

import (
	"context"
	"errors"
	"math"
)

// Sentinel errors returned by the ledger. Callers should test with errors.Is.
var (
	ErrEmptyTransaction  = errors.New("pgledger: transaction needs at least one debit and one credit")
	ErrNonPositiveAmount = errors.New("pgledger: posting amount must be positive")
	ErrUnbalanced        = errors.New("pgledger: transaction debits do not equal credits")
	ErrBadDirection      = errors.New("pgledger: posting has an invalid direction")
	ErrOverflow          = errors.New("pgledger: amount sum overflows int64")
	ErrMissingKey        = errors.New("pgledger: transaction is missing an idempotency key")
	ErrCurrencyMismatch  = errors.New("pgledger: posting currency does not match its account")
	ErrAccountNotFound   = errors.New("pgledger: account not found")
	ErrDuplicateAccount  = errors.New("pgledger: account already exists")
	ErrInsufficientFunds = errors.New("pgledger: posting would drive a non-negative account below zero")
	ErrKeyReused         = errors.New("pgledger: idempotency key reused with a different transaction body")
	ErrSelfReference     = errors.New("pgledger: an account may not be both debited and credited in one transaction")
)

// Account is a ledger account. ID is caller-defined and unique. A Kind fixes
// which side increases the balance. When AllowNegative is false (the default),
// a transaction that would drive the account's normal-side balance below zero
// is rejected.
type Account struct {
	ID            string
	Currency      Currency
	Kind          Kind
	AllowNegative bool
}

// Posting is one leg of a transaction: a positive Amount applied to an account
// on one side of the ledger.
type Posting struct {
	AccountID string
	Amount    Money
	Direction Direction
}

// Transaction is an atomic, balanced group of postings. IdempotencyKey must be
// set and unique per logical operation; Metadata is stored opaquely.
type Transaction struct {
	IdempotencyKey string
	Postings       []Posting
	Metadata       map[string]string
}

// TxResult reports the outcome of a Transfer. ID is the stored transaction id.
// Applied is true when the transaction was posted by this call, and false when
// the call was an idempotent replay of a previously posted transaction.
type TxResult struct {
	ID      string
	Applied bool
}

// Balance is an account's balance on its normal side: debits minus credits for
// debit-normal accounts (Asset, Expense) and credits minus debits otherwise.
type Balance struct {
	AccountID string
	Currency  Currency
	Amount    Money
}

// Ledger is the facade over a Store. It performs the stateless accounting
// invariant checks and delegates the stateful, atomic work to the Store.
type Ledger struct {
	store Store
}

// New returns a Ledger backed by store.
func New(store Store) *Ledger {
	return &Ledger{store: store}
}

// CreateAccount registers a new account.
func (l *Ledger) CreateAccount(ctx context.Context, a Account) error {
	if a.ID == "" {
		return errors.New("pgledger: account ID must not be empty")
	}
	if a.Currency == "" {
		return errors.New("pgledger: account currency must not be empty")
	}
	return l.store.CreateAccount(ctx, a)
}

// Transfer validates the transaction's accounting invariants and then posts it
// atomically and idempotently through the Store.
func (l *Ledger) Transfer(ctx context.Context, tx Transaction) (TxResult, error) {
	if tx.IdempotencyKey == "" {
		return TxResult{}, ErrMissingKey
	}
	if err := ValidatePostings(tx.Postings); err != nil {
		return TxResult{}, err
	}
	return l.store.PostTransaction(ctx, tx)
}

// Balance returns the account's current balance.
func (l *Ledger) Balance(ctx context.Context, accountID string) (Balance, error) {
	return l.store.Balance(ctx, accountID)
}

// History returns up to limit of the account's postings, newest first, skipping
// offset of them.
func (l *Ledger) History(ctx context.Context, accountID string, limit, offset int) ([]Posting, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	return l.store.History(ctx, accountID, limit, offset)
}

// ValidatePostings enforces the stateless double-entry invariant: at least one
// debit and one credit, every amount strictly positive, no int64 overflow, and
// total debits exactly equal to total credits. It does not touch any account
// state, which makes it cheap to unit- and property-test in isolation.
func ValidatePostings(ps []Posting) error {
	if len(ps) < 2 {
		return ErrEmptyTransaction
	}
	var debits, credits Money
	var sawDebit, sawCredit bool
	// sides tracks which directions each account appears on, so an account that
	// is both debited and credited in the same transaction can be rejected.
	const (
		sideDebit  uint8 = 1 << iota // 1
		sideCredit                   // 2
	)
	sides := make(map[string]uint8, len(ps))
	for _, p := range ps {
		if p.Amount <= 0 {
			return ErrNonPositiveAmount
		}
		switch p.Direction {
		case Debit:
			sum, err := addChecked(debits, p.Amount)
			if err != nil {
				return err
			}
			debits = sum
			sawDebit = true
			sides[p.AccountID] |= sideDebit
		case Credit:
			sum, err := addChecked(credits, p.Amount)
			if err != nil {
				return err
			}
			credits = sum
			sawCredit = true
			sides[p.AccountID] |= sideCredit
		default:
			return ErrBadDirection
		}
		if sides[p.AccountID] == sideDebit|sideCredit {
			return ErrSelfReference
		}
	}
	if !sawDebit || !sawCredit {
		return ErrEmptyTransaction
	}
	if debits != credits {
		return ErrUnbalanced
	}
	return nil
}

// addChecked adds two non-negative Money values, reporting overflow.
func addChecked(a, b Money) (Money, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}

// normalBalance converts raw debit/credit totals into the account's normal-side
// balance given its kind.
func normalBalance(k Kind, debits, credits Money) Money {
	if k.debitNormal() {
		return debits - credits
	}
	return credits - debits
}
