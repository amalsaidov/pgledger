package pgledger

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

//go:embed schema.sql
var schemaSQL string

// Migrate creates pgledger's tables if they do not already exist. It is
// idempotent and safe to call on every startup. Use your own migration tool
// instead if you prefer; schema.sql is embedded and also shipped in the repo.
func Migrate(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, schemaSQL)
	return err
}

// PGStore is a Postgres-backed Store. It brings no driver of its own: construct
// it with any *sql.DB wired to a Postgres driver (lib/pq, pgx/stdlib, ...).
// PostTransaction locks the touched balance rows with SELECT ... FOR UPDATE in a
// deterministic (sorted) order within one database transaction. That pessimistic
// locking serializes conflicting transfers by making them wait rather than abort,
// so concurrent transfers are linearizable and cannot lose updates or breach the
// non-negative rule, without the retry churn of SERIALIZABLE isolation.
type PGStore struct {
	db *sql.DB
}

// NewPGStore returns a Store backed by db.
func NewPGStore(db *sql.DB) *PGStore {
	return &PGStore{db: db}
}

// CreateAccount implements Store.
func (s *PGStore) CreateAccount(ctx context.Context, a Account) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`INSERT INTO pgledger_accounts (id, currency, kind, allow_negative)
		 VALUES ($1, $2, $3, $4) ON CONFLICT (id) DO NOTHING`,
		a.ID, string(a.Currency), int(a.Kind), a.AllowNegative)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrDuplicateAccount
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO pgledger_balances (account_id, debits, credits)
		 VALUES ($1, 0, 0) ON CONFLICT (account_id) DO NOTHING`, a.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// PostTransaction implements Store.
func (s *PGStore) PostTransaction(ctx context.Context, t Transaction) (TxResult, error) {
	fp := fingerprint(t)

	// READ COMMITTED (the default) is sufficient: correctness comes from the
	// SELECT ... FOR UPDATE balance locks taken below, not from the isolation
	// level, and it avoids spurious serialization-failure aborts under contention.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TxResult{}, err
	}
	defer tx.Rollback()

	// Idempotency: has this key already been posted?
	var existingID int64
	var existingFP string
	err = tx.QueryRowContext(ctx,
		`SELECT id, fingerprint FROM pgledger_transactions WHERE idempotency_key = $1`,
		t.IdempotencyKey).Scan(&existingID, &existingFP)
	switch {
	case err == nil:
		if existingFP != fp {
			return TxResult{}, ErrKeyReused
		}
		return TxResult{ID: fmt.Sprintf("%d", existingID), Applied: false}, nil
	case errors.Is(err, sql.ErrNoRows):
		// not posted yet; continue
	default:
		return TxResult{}, err
	}

	// Lock the touched balance rows in a deterministic (sorted) order to avoid
	// deadlocks, and load account metadata.
	ids := distinctSortedAccounts(t.Postings)
	type acctState struct {
		currency      Currency
		kind          Kind
		allowNegative bool
		debits        Money
		credits       Money
	}
	state := make(map[string]*acctState, len(ids))
	for _, id := range ids {
		var currency string
		var kind int
		var allowNeg bool
		var debits, credits int64
		err := tx.QueryRowContext(ctx,
			`SELECT a.currency, a.kind, a.allow_negative, b.debits, b.credits
			 FROM pgledger_accounts a
			 JOIN pgledger_balances b ON b.account_id = a.id
			 WHERE a.id = $1 FOR UPDATE OF b`, id).Scan(&currency, &kind, &allowNeg, &debits, &credits)
		if errors.Is(err, sql.ErrNoRows) {
			return TxResult{}, fmt.Errorf("%w: %s", ErrAccountNotFound, id)
		}
		if err != nil {
			return TxResult{}, err
		}
		state[id] = &acctState{Currency(currency), Kind(kind), allowNeg, Money(debits), Money(credits)}
	}

	// Single consistent currency.
	var cur Currency
	for i, id := range ids {
		if i == 0 {
			cur = state[id].currency
		} else if state[id].currency != cur {
			return TxResult{}, ErrCurrencyMismatch
		}
	}

	// Deltas.
	deltaDebit := make(map[string]Money)
	deltaCredit := make(map[string]Money)
	for _, p := range t.Postings {
		switch p.Direction {
		case Debit:
			deltaDebit[p.AccountID] += p.Amount
		case Credit:
			deltaCredit[p.AccountID] += p.Amount
		}
	}

	// Enforce the projected state: cumulative totals must not overflow int64,
	// and non-negative accounts must not go below zero. The overflow guard runs
	// for every touched account so the behaviour matches MemStore and we reject
	// with ErrOverflow rather than relying on Postgres' bigint-range error at
	// UPDATE time.
	for _, id := range ids {
		st := state[id]
		newD, err := addChecked(st.debits, deltaDebit[id])
		if err != nil {
			return TxResult{}, fmt.Errorf("%w: %s", err, id)
		}
		newC, err := addChecked(st.credits, deltaCredit[id])
		if err != nil {
			return TxResult{}, fmt.Errorf("%w: %s", err, id)
		}
		if !st.allowNegative && normalBalance(st.kind, newD, newC) < 0 {
			return TxResult{}, fmt.Errorf("%w: %s", ErrInsufficientFunds, id)
		}
	}

	// Persist: transaction row, postings, balance updates. metadata is left as
	// a nil interface (SQL NULL) when absent; an empty []byte would be sent as
	// '' and rejected by the jsonb column.
	var meta interface{}
	if t.Metadata != nil {
		b, err := json.Marshal(t.Metadata)
		if err != nil {
			return TxResult{}, err
		}
		meta = b
	}
	var newID int64
	err = tx.QueryRowContext(ctx,
		`INSERT INTO pgledger_transactions (idempotency_key, fingerprint, metadata)
		 VALUES ($1, $2, $3) ON CONFLICT (idempotency_key) DO NOTHING RETURNING id`,
		t.IdempotencyKey, fp, meta).Scan(&newID)
	if errors.Is(err, sql.ErrNoRows) {
		// A concurrent transaction inserted this key first (ON CONFLICT DO
		// NOTHING blocks until it commits). Treat as an idempotent replay.
		var exID int64
		var exFP string
		if qerr := tx.QueryRowContext(ctx,
			`SELECT id, fingerprint FROM pgledger_transactions WHERE idempotency_key = $1`,
			t.IdempotencyKey).Scan(&exID, &exFP); qerr != nil {
			return TxResult{}, qerr
		}
		if exFP != fp {
			return TxResult{}, ErrKeyReused
		}
		return TxResult{ID: fmt.Sprintf("%d", exID), Applied: false}, nil
	}
	if err != nil {
		return TxResult{}, err
	}
	for _, p := range t.Postings {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO pgledger_postings (tx_id, account_id, amount, direction)
			 VALUES ($1, $2, $3, $4)`,
			newID, p.AccountID, int64(p.Amount), int(p.Direction)); err != nil {
			return TxResult{}, err
		}
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx,
			`UPDATE pgledger_balances SET debits = debits + $1, credits = credits + $2
			 WHERE account_id = $3`,
			int64(deltaDebit[id]), int64(deltaCredit[id]), id); err != nil {
			return TxResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return TxResult{}, err
	}
	return TxResult{ID: fmt.Sprintf("%d", newID), Applied: true}, nil
}

// Balance implements Store.
func (s *PGStore) Balance(ctx context.Context, accountID string) (Balance, error) {
	var currency string
	var kind int
	var debits, credits int64
	err := s.db.QueryRowContext(ctx,
		`SELECT a.currency, a.kind, b.debits, b.credits
		 FROM pgledger_accounts a
		 JOIN pgledger_balances b ON b.account_id = a.id
		 WHERE a.id = $1`, accountID).Scan(&currency, &kind, &debits, &credits)
	if errors.Is(err, sql.ErrNoRows) {
		return Balance{}, fmt.Errorf("%w: %s", ErrAccountNotFound, accountID)
	}
	if err != nil {
		return Balance{}, err
	}
	return Balance{
		AccountID: accountID,
		Currency:  Currency(currency),
		Amount:    normalBalance(Kind(kind), Money(debits), Money(credits)),
	}, nil
}

// History implements Store.
func (s *PGStore) History(ctx context.Context, accountID string, limit, offset int) ([]Posting, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM pgledger_accounts WHERE id = $1)`, accountID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%w: %s", ErrAccountNotFound, accountID)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT amount, direction FROM pgledger_postings
		 WHERE account_id = $1 ORDER BY id DESC LIMIT $2 OFFSET $3`,
		accountID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Posting
	for rows.Next() {
		var amount int64
		var dir int
		if err := rows.Scan(&amount, &dir); err != nil {
			return nil, err
		}
		out = append(out, Posting{AccountID: accountID, Amount: Money(amount), Direction: Direction(dir)})
	}
	return out, rows.Err()
}

func distinctSortedAccounts(ps []Posting) []string {
	seen := make(map[string]struct{}, len(ps))
	for _, p := range ps {
		seen[p.AccountID] = struct{}{}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
