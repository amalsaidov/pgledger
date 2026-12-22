package pgledger

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"
)

// MemStore is an in-memory, goroutine-safe Store. It is the reference
// implementation: PGStore must match its observable behaviour exactly, which is
// why the property and concurrency tests run against MemStore with no database.
// A MemStore is also useful on its own for tests and for embedding where
// durability is not required.
type MemStore struct {
	mu       sync.Mutex
	accounts map[string]Account
	debits   map[string]Money // total debits per account
	credits  map[string]Money // total credits per account
	postings map[string][]storedPosting
	idemp    map[string]idempRecord
	seq      int64
}

type storedPosting struct {
	seq     int64
	posting Posting
}

type idempRecord struct {
	id          string
	fingerprint string
}

// NewMemStore returns an empty in-memory store.
func NewMemStore() *MemStore {
	return &MemStore{
		accounts: make(map[string]Account),
		debits:   make(map[string]Money),
		credits:  make(map[string]Money),
		postings: make(map[string][]storedPosting),
		idemp:    make(map[string]idempRecord),
	}
}

// CreateAccount implements Store.
func (m *MemStore) CreateAccount(ctx context.Context, a Account) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.accounts[a.ID]; ok {
		return ErrDuplicateAccount
	}
	m.accounts[a.ID] = a
	return nil
}

// PostTransaction implements Store. It validates, checks, and only then mutates,
// so a rejected transaction leaves no trace.
func (m *MemStore) PostTransaction(ctx context.Context, tx Transaction) (TxResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	fp := fingerprint(tx)
	if rec, ok := m.idemp[tx.IdempotencyKey]; ok {
		if rec.fingerprint != fp {
			return TxResult{}, ErrKeyReused
		}
		return TxResult{ID: rec.id, Applied: false}, nil
	}

	// All accounts must exist and share one currency.
	var cur Currency
	for i, p := range tx.Postings {
		acc, ok := m.accounts[p.AccountID]
		if !ok {
			return TxResult{}, fmt.Errorf("%w: %s", ErrAccountNotFound, p.AccountID)
		}
		if i == 0 {
			cur = acc.Currency
		} else if acc.Currency != cur {
			return TxResult{}, ErrCurrencyMismatch
		}
	}

	// Compute per-account deltas without mutating anything yet.
	deltaDebit := make(map[string]Money)
	deltaCredit := make(map[string]Money)
	for _, p := range tx.Postings {
		switch p.Direction {
		case Debit:
			deltaDebit[p.AccountID] += p.Amount
		case Credit:
			deltaCredit[p.AccountID] += p.Amount
		}
	}

	// Enforce non-negative balances on the projected new state.
	for id := range union(deltaDebit, deltaCredit) {
		acc := m.accounts[id]
		if acc.AllowNegative {
			continue
		}
		newD := m.debits[id] + deltaDebit[id]
		newC := m.credits[id] + deltaCredit[id]
		if normalBalance(acc.Kind, newD, newC) < 0 {
			return TxResult{}, fmt.Errorf("%w: %s", ErrInsufficientFunds, id)
		}
	}

	// Commit.
	m.seq++
	txID := strconv.FormatInt(m.seq, 10)
	for id, d := range deltaDebit {
		m.debits[id] += d
	}
	for id, c := range deltaCredit {
		m.credits[id] += c
	}
	for _, p := range tx.Postings {
		m.seq++
		m.postings[p.AccountID] = append(m.postings[p.AccountID], storedPosting{seq: m.seq, posting: p})
	}
	m.idemp[tx.IdempotencyKey] = idempRecord{id: txID, fingerprint: fp}
	return TxResult{ID: txID, Applied: true}, nil
}

// Balance implements Store.
func (m *MemStore) Balance(ctx context.Context, accountID string) (Balance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, ok := m.accounts[accountID]
	if !ok {
		return Balance{}, fmt.Errorf("%w: %s", ErrAccountNotFound, accountID)
	}
	return Balance{
		AccountID: accountID,
		Currency:  acc.Currency,
		Amount:    normalBalance(acc.Kind, m.debits[accountID], m.credits[accountID]),
	}, nil
}

// History implements Store.
func (m *MemStore) History(ctx context.Context, accountID string, limit, offset int) ([]Posting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.accounts[accountID]; !ok {
		return nil, fmt.Errorf("%w: %s", ErrAccountNotFound, accountID)
	}
	all := m.postings[accountID]
	// Newest first.
	idx := make([]storedPosting, len(all))
	copy(idx, all)
	sort.Slice(idx, func(i, j int) bool { return idx[i].seq > idx[j].seq })

	start := offset
	if start < 0 {
		start = 0
	}
	// Preallocate at most what can actually be returned, never the raw limit:
	// limit is often an untrusted pagination parameter, and make([]T, 0, limit)
	// with a huge limit panics ("makeslice: cap out of range") or needlessly
	// allocates gigabytes even when the account has only a handful of postings.
	capHint := len(idx) - start
	if capHint < 0 {
		capHint = 0
	}
	if limit >= 0 && limit < capHint {
		capHint = limit
	}
	out := make([]Posting, 0, capHint)
	for i := start; i < len(idx) && len(out) < limit; i++ {
		out = append(out, idx[i].posting)
	}
	return out, nil
}

func union(a, b map[string]Money) map[string]struct{} {
	s := make(map[string]struct{}, len(a)+len(b))
	for k := range a {
		s[k] = struct{}{}
	}
	for k := range b {
		s[k] = struct{}{}
	}
	return s
}

// fingerprint produces a stable identity for a transaction body so that a
// reused idempotency key carrying a different body can be detected.
func fingerprint(tx Transaction) string {
	ps := make([]Posting, len(tx.Postings))
	copy(ps, tx.Postings)
	sort.Slice(ps, func(i, j int) bool {
		if ps[i].AccountID != ps[j].AccountID {
			return ps[i].AccountID < ps[j].AccountID
		}
		if ps[i].Direction != ps[j].Direction {
			return ps[i].Direction < ps[j].Direction
		}
		return ps[i].Amount < ps[j].Amount
	})
	metaKeys := make([]string, 0, len(tx.Metadata))
	for k := range tx.Metadata {
		metaKeys = append(metaKeys, k)
	}
	sort.Strings(metaKeys)
	s := ""
	for _, p := range ps {
		s += fmt.Sprintf("%s|%d|%d;", p.AccountID, p.Direction, p.Amount)
	}
	s += "#"
	for _, k := range metaKeys {
		s += k + "=" + tx.Metadata[k] + ";"
	}
	return s
}
