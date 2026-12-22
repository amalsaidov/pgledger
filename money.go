package pgledger

import "fmt"

// Money is an amount in the smallest indivisible unit of its currency
// (cents for USD, satoshi for BTC, and so on). Money is always an integer:
// pgledger never uses floating point for monetary values, because binary
// floating point cannot represent most decimal fractions exactly and silent
// rounding in a ledger corrupts the books.
type Money int64

// Currency is an ISO-4217-style code ("USD", "EUR") or any opaque asset
// identifier. pgledger does not interpret it; it only enforces that a single
// transaction, and every account it touches, use one consistent currency.
type Currency string

// Direction is the side of a posting in double-entry bookkeeping.
type Direction uint8

const (
	// Debit is the left side of the ledger.
	Debit Direction = iota
	// Credit is the right side of the ledger.
	Credit
)

func (d Direction) String() string {
	switch d {
	case Debit:
		return "debit"
	case Credit:
		return "credit"
	default:
		return fmt.Sprintf("Direction(%d)", uint8(d))
	}
}

// Kind classifies an account and fixes which side increases its balance.
// Debit-normal: Asset, Expense. Credit-normal: Liability, Equity, Revenue.
type Kind uint8

const (
	Asset Kind = iota
	Liability
	Equity
	Revenue
	Expense
)

func (k Kind) String() string {
	switch k {
	case Asset:
		return "asset"
	case Liability:
		return "liability"
	case Equity:
		return "equity"
	case Revenue:
		return "revenue"
	case Expense:
		return "expense"
	default:
		return fmt.Sprintf("Kind(%d)", uint8(k))
	}
}

// debitNormal reports whether the account kind increases on the debit side.
func (k Kind) debitNormal() bool {
	return k == Asset || k == Expense
}

// valid reports whether k is one of the defined account kinds.
func (k Kind) valid() bool {
	return k <= Expense
}
