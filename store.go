package pgledger

import "context"

// Store is the persistence backend for a Ledger. Implementations must make
// PostTransaction atomic (all postings apply or none do) and idempotent (a
// repeated IdempotencyKey never posts twice). pgledger ships two Stores: an
// in-memory one (MemStore) for tests and embedding, and a Postgres one
// (PGStore) for production.
//
// The stateless accounting invariant (debits == credits, positive amounts) is
// enforced by the Ledger before a Store is ever called; a Store is responsible
// for the stateful checks that require account data: existence, a single
// consistent currency, non-negative balances, and idempotency.
type Store interface {
	// CreateAccount persists a new account, returning ErrDuplicateAccount if
	// one with the same ID already exists.
	CreateAccount(ctx context.Context, a Account) error

	// PostTransaction applies a balanced transaction atomically and
	// idempotently. On an idempotent replay it returns the original id with
	// Applied set to false. Reusing a key with a different body returns
	// ErrKeyReused.
	PostTransaction(ctx context.Context, tx Transaction) (TxResult, error)

	// Balance returns the account's normal-side balance.
	Balance(ctx context.Context, accountID string) (Balance, error)

	// History returns up to limit postings for the account, newest first,
	// after skipping offset of them.
	History(ctx context.Context, accountID string, limit, offset int) ([]Posting, error)
}
