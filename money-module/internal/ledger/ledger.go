// Package ledger is the only application package that knows TigerBeetle's wire types.
package ledger

import (
	"fmt"
	tb "github.com/tigerbeetle/tigerbeetle-go"
	"money-module/internal/domain"
	"sync/atomic"
	"time"
)

const PageSize uint32 = 8189

type Account struct {
	ID      domain.ID
	Ledger  uint32
	Code    uint16
	Normal  bool
	Society uint64
}
type Transfer struct {
	ID, Debit, Credit, Logical domain.ID
	Amount                     uint64
	Ledger                     uint32
	Code                       uint16
	Role                       uint32
	Society                    uint64
	Linked                     bool
}
type Operation struct {
	Version                 int
	ID, SocietyID, WalletID domain.ID
	Kind                    string
	Sender, Receiver        domain.ID
	Accounts                []Account
	Transfers               []Transfer
}
type Engine struct {
	Client    tb.Client
	attempts  atomic.Uint64
	nanos     atomic.Uint64
	uncertain atomic.Uint64
}

func (e *Engine) Stats() map[string]uint64 {
	return map[string]uint64{"attempts": e.attempts.Load(), "total_ns": e.nanos.Load(), "uncertain": e.uncertain.Load()}
}

func NewID() domain.ID             { return domain.ID(tb.ID().Bytes()) }
func Uint(id domain.ID) tb.Uint128 { return tb.BytesToUint128([16]byte(id)) }
func (a Account) Native(link bool) tb.Account {
	return tb.Account{ID: Uint(a.ID), Ledger: a.Ledger, Code: a.Code, UserData64: a.Society, Flags: tb.AccountFlags{DebitsMustNotExceedCredits: a.Normal, Linked: link}.ToUint16()}
}
func (t Transfer) Native() tb.Transfer {
	return tb.Transfer{ID: Uint(t.ID), DebitAccountID: Uint(t.Debit), CreditAccountID: Uint(t.Credit), Amount: tb.ToUint128(t.Amount), Ledger: t.Ledger, Code: t.Code, UserData128: Uint(t.Logical), UserData64: t.Society, UserData32: t.Role, Flags: tb.TransferFlags{Linked: t.Linked}.ToUint16()}
}

// Apply returns a definitive outcome only when the ledger has answered. A transport
// error is uncertain: the caller must retain the prepared record and original IDs.
func (e *Engine) Apply(op Operation) (outcome string, definitive bool, err error) {
	return e.apply(op, false)
}

// ApplyNewPayment is only for a newly generated payment whose prepare commit was
// acknowledged in this process and which has never been submitted. Any uncertain
// result must be retried through Apply, including after process restart.
func (e *Engine) ApplyNewPayment(op Operation) (outcome string, definitive bool, err error) {
	if op.Kind != "PAYMENT" || len(op.Accounts) != 0 || len(op.Transfers) == 0 {
		return "", false, fmt.Errorf("invalid new payment operation")
	}
	return e.apply(op, true)
}

func (e *Engine) apply(op Operation, freshPayment bool) (outcome string, definitive bool, err error) {
	start := time.Now()
	e.attempts.Add(1)
	defer func() {
		e.nanos.Add(uint64(time.Since(start)))
		if !definitive {
			e.uncertain.Add(1)
		}
	}()
	if op.Version != 1 {
		return "", false, fmt.Errorf("unsupported operation version")
	}
	if len(op.Accounts) > 0 {
		ids := make([]tb.Uint128, len(op.Accounts))
		for i, a := range op.Accounts {
			ids[i] = Uint(a.ID)
		}
		found, err := e.Client.LookupAccounts(ids)
		if err != nil {
			return "", false, err
		}
		if len(found) > 0 {
			if len(found) != len(ids) {
				return "", false, fmt.Errorf("partially committed linked accounts")
			}
			byID := map[tb.Uint128]tb.Account{}
			for _, a := range found {
				byID[a.ID] = a
			}
			for _, a := range op.Accounts {
				actual, ok := byID[Uint(a.ID)]
				want := a.Native(false)
				if !ok || actual.Ledger != want.Ledger || actual.Code != want.Code || actual.UserData64 != want.UserData64 || actual.AccountFlags().DebitsMustNotExceedCredits != a.Normal {
					return "", false, fmt.Errorf("account replay mismatch")
				}
			}
			return "", true, nil
		}
		accounts := make([]tb.Account, len(op.Accounts))
		for i, a := range op.Accounts {
			accounts[i] = a.Native(i < len(op.Accounts)-1)
		}
		results, err := e.Client.CreateAccounts(accounts)
		if err != nil {
			return "", false, err
		}
		if len(results) != len(accounts) {
			return "", false, fmt.Errorf("unexpected account result count")
		}
		for _, r := range results {
			if r.Status == tb.AccountExists {
				return "", false, fmt.Errorf("account submission needs reconciliation")
			}
			if r.Status != tb.AccountCreated {
				return "Internal", true, nil
			}
		}
		return "", true, nil
	}
	ids := make([]tb.Uint128, len(op.Transfers))
	for i, t := range op.Transfers {
		ids[i] = Uint(t.ID)
	}
	var found []tb.Transfer
	if !freshPayment {
		var err error
		found, err = e.Client.LookupTransfers(ids)
		if err != nil {
			return "", false, err
		}
	}
	if len(found) > 0 {
		if len(found) != len(ids) {
			return "", false, fmt.Errorf("partially committed linked payment")
		}
		byID := map[tb.Uint128]tb.Transfer{}
		for _, t := range found {
			byID[t.ID] = t
		}
		for _, t := range op.Transfers {
			a, ok := byID[Uint(t.ID)]
			w := t.Native()
			if !ok || a.DebitAccountID != w.DebitAccountID || a.CreditAccountID != w.CreditAccountID || a.Amount != w.Amount || a.Ledger != w.Ledger || a.Code != w.Code || a.UserData128 != w.UserData128 || a.UserData64 != w.UserData64 || a.UserData32 != w.UserData32 {
				return "", false, fmt.Errorf("payment replay mismatch")
			}
		}
		return "", true, nil
	}
	events := make([]tb.Transfer, len(op.Transfers))
	for i, t := range op.Transfers {
		events[i] = t.Native()
	}
	results, err := e.Client.CreateTransfers(events)
	if err != nil {
		return "", false, err
	}
	if len(results) != len(events) {
		return "", false, fmt.Errorf("unexpected payment result count")
	}
	outcome = ""
	for _, r := range results {
		switch r.Status {
		case tb.TransferExists:
			return "", false, fmt.Errorf("payment submission needs reconciliation")
		case tb.TransferCreated:
		case tb.TransferLinkedEventFailed:
			if outcome == "" {
				outcome = "Internal"
			}
		case tb.TransferExceedsCredits, tb.TransferExceedsDebits:
			outcome = "FailedPrecondition"
		default:
			if outcome != "FailedPrecondition" {
				outcome = "Internal"
			}
		}
	}
	return outcome, true, nil
}

func (e *Engine) History(society domain.Society, wallet *domain.ID) ([]tb.Transfer, error) {
	latest, err := e.Client.QueryTransfers(tb.QueryFilter{Limit: 1, Flags: tb.QueryFilterFlags{Reversed: true}.ToUint32()})
	if err != nil {
		return nil, err
	}
	if len(latest) == 0 {
		return nil, nil
	}
	high := latest[0].Timestamp
	var out []tb.Transfer
	ledgers := []uint32{society.RealLedger, society.VirtualLedger}
	if wallet != nil {
		ledgers = []uint32{0}
	}
	for _, number := range ledgers {
		var low uint64
		for {
			var page []tb.Transfer
			if wallet == nil {
				page, err = e.Client.QueryTransfers(tb.QueryFilter{Ledger: number, TimestampMin: low, TimestampMax: high, Limit: PageSize})
			} else {
				page, err = e.Client.GetAccountTransfers(tb.AccountFilter{AccountID: Uint(*wallet), TimestampMin: low, TimestampMax: high, Limit: PageSize, Flags: tb.AccountFilterFlags{Debits: true, Credits: true}.ToUint32()})
			}
			if err != nil {
				return nil, err
			}
			for _, t := range page {
				if (t.Ledger != society.RealLedger && t.Ledger != society.VirtualLedger) || t.UserData64 != society.Number {
					return nil, fmt.Errorf("ledger history society mismatch")
				}
			}
			out = append(out, page...)
			if len(page) < int(PageSize) {
				break
			}
			last := page[len(page)-1].Timestamp
			if last >= high {
				break
			}
			low = last + 1
		}
	}
	return out, nil
}
