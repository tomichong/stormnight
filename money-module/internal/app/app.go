package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"money-module/internal/domain"
	"money-module/internal/ledger"
	"money-module/internal/store"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type App struct {
	historyCache *historyCache
	Store        *store.Store
	Ledger       *ledger.Engine
	ctx          context.Context
	cancel       context.CancelFunc
	slots        chan struct{}
	archive      chan struct{}
	wg           sync.WaitGroup
	workerMu     sync.Mutex
	stopping     bool
	stopOnce     sync.Once
	cacheMu      sync.Mutex
	routing      map[domain.ID]domain.ID // only immutable, confirmed wallet -> society mapping
	cacheLimit   int
	cacheHits    atomic.Uint64
	cacheMisses  atomic.Uint64
}

func New(st *store.Store, l *ledger.Engine, limit, cacheLimit int, historyCapacity ...int) *App {
	historyLimit := 10000
	if len(historyCapacity) > 0 {
		historyLimit = historyCapacity[0]
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &App{historyCache: newHistoryCache(historyLimit), Store: st, Ledger: l, ctx: ctx, cancel: cancel, slots: make(chan struct{}, limit), archive: make(chan struct{}, 1), routing: make(map[domain.ID]domain.ID), cacheLimit: cacheLimit}
}
func (a *App) Stop() {
	a.stopOnce.Do(func() {
		a.workerMu.Lock()
		a.stopping = true
		a.cancel()
		a.workerMu.Unlock()
		a.Ledger.Client.Close()
		a.wg.Wait()
	})
}
func (a *App) acquire() error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	select {
	case a.slots <- struct{}{}:
		return nil
	default:
		return domain.Fail("ResourceExhausted", "operation capacity exhausted")
	}
}
func (a *App) cache(w domain.Wallet) {
	if w.State != "READY" || a.cacheLimit == 0 {
		return
	}
	a.cacheMu.Lock()
	defer a.cacheMu.Unlock()
	if len(a.routing) >= a.cacheLimit {
		for k := range a.routing {
			delete(a.routing, k)
			break
		}
	}
	a.routing[w.ID] = w.SocietyID
}
func (a *App) societyFor(ctx context.Context, id domain.ID) (domain.ID, error) {
	a.cacheMu.Lock()
	sid, ok := a.routing[id]
	a.cacheMu.Unlock()
	if ok {
		a.cacheHits.Add(1)
		return sid, nil
	}
	a.cacheMisses.Add(1)
	w, err := store.Wallet(ctx, a.Store.Pool, id, "")
	if err != nil {
		return sid, err
	}
	a.cache(w)
	return w.SocietyID, nil
}

func (a *App) Stats(ctx context.Context) any {
	a.cacheMu.Lock()
	entries := len(a.routing)
	a.cacheMu.Unlock()
	var pending int
	var age float64
	err := a.Store.Completion.QueryRow(ctx, `SELECT count(*),COALESCE(EXTRACT(EPOCH FROM now()-min(created_at)),0)::float8 FROM ledger_operations WHERE state='PREPARED'`).Scan(&pending, &age)
	return map[string]any{"history_cache": a.historyCache.stats(), "admitted": len(a.slots), "cache_entries": entries, "cache_hits": a.cacheHits.Load(), "cache_misses": a.cacheMisses.Load(), "ledger": a.Ledger.Stats(), "pending_operations": pending, "oldest_pending_seconds": age, "pending_query_ok": err == nil}
}
func save(ctx context.Context, tx pgx.Tx, op ledger.Operation, wallets ...domain.ID) error {
	b, err := json.Marshal(op)
	if err != nil {
		return err
	}
	var wid any
	if op.WalletID != (domain.ID{}) {
		wid = op.WalletID
	}
	_, err = tx.Exec(ctx, `INSERT INTO ledger_operations(id,society_id,wallet_id,kind,payload) VALUES($1,$2,$3,$4,$5)`, op.ID, op.SocietyID, wid, op.Kind, b)
	if err != nil {
		return err
	}
	if len(wallets) > 0 {
		ids := make([]string, len(wallets))
		for i, id := range wallets {
			ids[i] = id.String()
		}
		_, err = tx.Exec(ctx, `INSERT INTO ledger_operation_wallets(operation_id,wallet_id) SELECT $1,unnest($2::uuid[]) ON CONFLICT DO NOTHING`, op.ID, ids)
	}
	return err
}
func (a *App) finish(op ledger.Operation, outcome string) error {
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()
	state := "SUCCEEDED"
	lifecycle := "READY"
	if outcome != "" {
		state = "FAILED"
		lifecycle = "FAILED"
	}
	// A payment has only one completion write. Autocommit preserves durable
	// acknowledgement without explicit BEGIN/COMMIT network round trips.
	if op.Kind == "PAYMENT" {
		tag, err := a.Store.Completion.Exec(ctx, `UPDATE ledger_operations SET state=$2,outcome=$3,updated_at=now() WHERE id=$1`, op.ID, state, outcome)
		if err == nil && tag.RowsAffected() != 1 {
			return fmt.Errorf("payment completion record missing")
		}
		return err
	}
	// Provisioning still updates metadata and outcome in one transaction.
	tx, err := a.Store.Completion.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if op.Kind == "SOCIETY" {
		_, err = tx.Exec(ctx, `UPDATE societies SET lifecycle=$2 WHERE id=$1`, op.SocietyID, lifecycle)
	}
	if op.Kind == "WALLET" {
		_, err = tx.Exec(ctx, `UPDATE account SET lifecycle=$2 WHERE id=$1`, op.WalletID, lifecycle)
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE ledger_operations SET state=$2,outcome=$3,updated_at=now() WHERE id=$1`, op.ID, state, outcome)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (a *App) complete(op ledger.Operation, preparedHere bool) error {
	var outcome string
	known := false
	// Only an acknowledged prepare commit in this process permits the fast path.
	// Recovery and ambiguous commits always re-read the journal and ledger.
	confirmed := preparedHere
	freshPayment := preparedHere && op.Kind == "PAYMENT"
	for {
		if a.ctx.Err() != nil {
			return a.ctx.Err()
		}
		// A lost COMMIT reply is ambiguous. Never submit until a fresh connection
		// confirms that the operation was durably prepared.
		if !confirmed {
			ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
			var state, savedOutcome string
			err := a.Store.Completion.QueryRow(ctx, `SELECT state,outcome FROM ledger_operations WHERE id=$1`, op.ID).Scan(&state, &savedOutcome)
			cancel()
			if err == pgx.ErrNoRows {
				return domain.Fail("Internal", "operation was not prepared")
			}
			if err == nil {
				if state == "SUCCEEDED" {
					return nil
				}
				if state == "FAILED" {
					return domain.Fail(savedOutcome, "ledger rejected operation")
				}
				confirmed = true
			}
			if !confirmed {
				select {
				case <-a.ctx.Done():
					return a.ctx.Err()
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
		}
		if !known {
			var err error
			if freshPayment {
				freshPayment = false // every uncertain retry reconciles original IDs
				outcome, known, err = a.Ledger.ApplyNewPayment(op)
			} else {
				outcome, known, err = a.Ledger.Apply(op)
			}
			if err != nil {
				known = false
			}
		}
		if known && a.finish(op, outcome) == nil {
			if outcome != "" {
				return domain.Fail(outcome, "ledger rejected operation")
			}
			return nil
		}
		select {
		case <-a.ctx.Done():
			return a.ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
func (a *App) submit(ctx context.Context, op ledger.Operation, preparedHere bool) error {
	ch := make(chan error, 1)
	a.workerMu.Lock()
	if a.stopping {
		a.workerMu.Unlock()
		<-a.slots
		return context.Canceled
	}
	a.wg.Add(1)
	a.workerMu.Unlock()
	go func() { defer a.wg.Done(); defer func() { <-a.slots }(); ch <- a.complete(op, preparedHere) }()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (a *App) Recover(ctx context.Context) error {
	rows, err := a.Store.Completion.Query(ctx, `SELECT payload FROM ledger_operations WHERE state='PREPARED' ORDER BY created_at,id`)
	if err != nil {
		return err
	}
	var ops []ledger.Operation
	for rows.Next() {
		var b []byte
		if err = rows.Scan(&b); err != nil {
			rows.Close()
			return err
		}
		var op ledger.Operation
		if err = json.Unmarshal(b, &op); err != nil {
			rows.Close()
			return err
		}
		ops = append(ops, op)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, op := range ops {
		err = a.complete(op, false)
		if err != nil {
			var domainError *domain.Error
			if !errors.As(err, &domainError) {
				return err
			}
		}
	}
	return nil
}
func (a *App) CreateSociety(ctx context.Context, name string) (domain.Society, error) {
	var s domain.Society
	name = strings.TrimSpace(name)
	if name == "" {
		return s, domain.Fail("InvalidArgument", "society name is required")
	}
	if err := a.acquire(); err != nil {
		return s, err
	}
	owned := true
	defer func() {
		if owned {
			<-a.slots
		}
	}()
	s = domain.Society{ID: ledger.NewID(), Name: name, Root: ledger.NewID(), RealPool: ledger.NewID(), VirtualPool: ledger.NewID(), State: "PROVISIONING"}
	tx, err := a.Store.Pool.Begin(ctx)
	if err != nil {
		return s, err
	}
	defer tx.Rollback(context.Background())
	err = tx.QueryRow(ctx, `INSERT INTO societies(id,name,root_id,real_pool_id,virtual_pool_id,lifecycle) VALUES($1,$2,$3,$4,$5,'PROVISIONING') RETURNING number,real_ledger,virtual_ledger`, s.ID, s.Name, s.Root, s.RealPool, s.VirtualPool).Scan(&s.Number, &s.RealLedger, &s.VirtualLedger)
	if err != nil {
		return s, err
	}
	op := ledger.Operation{Version: 1, ID: ledger.NewID(), SocietyID: s.ID, Kind: "SOCIETY", Accounts: []ledger.Account{{ID: s.Root, Ledger: s.RealLedger, Code: 3, Society: s.Number}, {ID: s.RealPool, Ledger: s.RealLedger, Code: 4, Society: s.Number}, {ID: s.VirtualPool, Ledger: s.VirtualLedger, Code: 5, Society: s.Number}}}
	if err = save(ctx, tx, op); err != nil {
		return s, err
	}
	// complete verifies a possibly ambiguous commit before touching the ledger.
	preparedHere := tx.Commit(ctx) == nil
	owned = false
	if err = a.submit(ctx, op, preparedHere); err != nil {
		return s, err
	}
	s.State = "READY"
	return s, nil
}
func (a *App) ReadSociety(ctx context.Context, id domain.ID) (domain.Society, error) {
	s, err := store.Society(ctx, a.Store.Pool, id, "")
	if err == nil && s.State != "READY" {
		err = domain.Fail("FailedPrecondition", "society is not ready")
	}
	return s, err
}
func (a *App) CreateWallet(ctx context.Context, sid, owner domain.ID, name, ownerType string, kind domain.Kind) (domain.Wallet, error) {
	var w domain.Wallet
	if ownerType != "USER" && ownerType != "ORGANISATION" {
		return w, domain.Fail("InvalidArgument", "invalid owner type")
	}
	if err := a.acquire(); err != nil {
		return w, err
	}
	owned := true
	defer func() {
		if owned {
			<-a.slots
		}
	}()
	tx, err := a.Store.Pool.Begin(ctx)
	if err != nil {
		return w, err
	}
	defer tx.Rollback(context.Background())
	s, err := store.Society(ctx, tx, sid, "FOR SHARE")
	if err != nil {
		return w, err
	}
	if err = store.ActiveSociety(s); err != nil {
		return w, err
	}
	w = domain.Wallet{ID: ledger.NewID(), SocietyID: sid, OwnerID: owner, Name: name, OwnerType: ownerType, Kind: kind, State: "PROVISIONING"}
	_, err = tx.Exec(ctx, `INSERT INTO account(id,account_type,account_name,owner_type,owner_id,society_id,lifecycle) VALUES($1,$2,$3,$4,$5,$6,'PROVISIONING')`, w.ID, string(kind), name, ownerType, owner, sid)
	if err != nil {
		return w, err
	}
	number, code := s.RealLedger, uint16(1)
	if kind == domain.Virtual {
		number = s.VirtualLedger
		code = 2
	}
	op := ledger.Operation{Version: 1, ID: ledger.NewID(), SocietyID: sid, WalletID: w.ID, Kind: "WALLET", Accounts: []ledger.Account{{ID: w.ID, Ledger: number, Code: code, Normal: true, Society: s.Number}}}
	if err = save(ctx, tx, op, w.ID); err != nil {
		return w, err
	}
	preparedHere := tx.Commit(ctx) == nil
	owned = false
	if err = a.submit(ctx, op, preparedHere); err != nil {
		return w, err
	}
	w.State = "READY"
	a.cache(w)
	return w, nil
}
func (a *App) ReadWallet(ctx context.Context, id domain.ID, kind domain.Kind) (domain.Wallet, error) {
	w, err := store.Wallet(ctx, a.Store.Pool, id, "")
	if err != nil {
		return w, err
	}
	if w.Kind != kind {
		return w, domain.Fail("InvalidArgument", "incorrect wallet type")
	}
	if w.State != "READY" {
		return w, domain.Fail("FailedPrecondition", "wallet is not ready")
	}
	a.cache(w)
	return w, nil
}
func (a *App) Archive(ctx context.Context, id domain.ID, kind *domain.Kind) error {
	select {
	case a.archive <- struct{}{}:
		defer func() { <-a.archive }()
	case <-ctx.Done():
		return ctx.Err()
	}
	sid := id
	var err error
	if kind != nil {
		sid, err = a.societyFor(ctx, id)
		if err != nil {
			return err
		}
	}
	tx, err := a.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	lock := "FOR UPDATE"
	if kind != nil {
		lock = "FOR SHARE"
	}
	s, err := store.Society(ctx, tx, sid, lock)
	if err != nil {
		return err
	}
	if s.State != "READY" {
		return domain.Fail("FailedPrecondition", "society is not ready")
	}
	if kind != nil {
		w, err := store.Wallet(ctx, tx, id, "FOR UPDATE")
		if err != nil {
			return err
		}
		if w.Kind != *kind {
			return domain.Fail("InvalidArgument", "incorrect wallet type")
		}
		if w.State != "READY" {
			return domain.Fail("FailedPrecondition", "wallet is not ready")
		}
	}
	for {
		var pending bool
		query := `SELECT EXISTS(SELECT FROM ledger_operations WHERE society_id=$1 AND state='PREPARED')`
		if kind != nil {
			query = `SELECT EXISTS(SELECT FROM ledger_operations o JOIN ledger_operation_wallets w ON w.operation_id=o.id WHERE w.wallet_id=$1 AND o.state='PREPARED')`
		}
		if err = tx.QueryRow(ctx, query, id).Scan(&pending); err != nil {
			return err
		}
		if !pending {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	if kind == nil {
		_, err = tx.Exec(ctx, `UPDATE societies SET archived_at=COALESCE(archived_at,now()) WHERE id=$1`, id)
	} else {
		_, err = tx.Exec(ctx, `UPDATE account SET archived_at=COALESCE(archived_at,now()) WHERE id=$1`, id)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (a *App) Pay(ctx context.Context, kind domain.PaymentKind, payer, payee domain.ID, amount uint64) (domain.ID, error) {
	if amount == 0 {
		return domain.ID{}, domain.Fail("InvalidArgument", "amount must be positive")
	}
	if payer == payee {
		return domain.ID{}, domain.Fail("InvalidArgument", "payer and payee must differ")
	}
	if err := a.acquire(); err != nil {
		return domain.ID{}, err
	}
	owned := true
	defer func() {
		if owned {
			<-a.slots
		}
	}()
	regular := payer
	if kind == domain.RootIn {
		regular = payee
	}
	sid, err := a.societyFor(ctx, regular)
	if err != nil {
		return domain.ID{}, err
	}
	tx, err := a.Store.Pool.Begin(ctx)
	if err != nil {
		return domain.ID{}, err
	}
	defer tx.Rollback(context.Background())
	s, err := store.Society(ctx, tx, sid, "FOR SHARE")
	if err != nil {
		return domain.ID{}, err
	}
	if err = store.ActiveSociety(s); err != nil {
		return domain.ID{}, err
	}
	ids := []domain.ID{regular}
	if kind != domain.RootIn && kind != domain.RootOut {
		ids = []domain.ID{payer, payee}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	wallets := map[domain.ID]domain.Wallet{}
	for _, id := range ids {
		w, err := store.Wallet(ctx, tx, id, "FOR SHARE")
		if err != nil {
			return domain.ID{}, err
		}
		if w.SocietyID != sid {
			return domain.ID{}, domain.Fail("PermissionDenied", "cross-society payment is forbidden")
		}
		want := domain.Real
		if kind == domain.BudgetSend || (kind == domain.AccountToBudget && id == payee) || (kind == domain.BudgetToAccount && id == payer) {
			want = domain.Virtual
		}
		if err = store.ActiveWallet(w, want); err != nil {
			return domain.ID{}, err
		}
		wallets[id] = w
	}
	if kind == domain.RootIn {
		payer = s.Root
	}
	if kind == domain.RootOut {
		payee = s.Root
	}
	op := ledger.Operation{Version: 1, ID: ledger.NewID(), SocietyID: sid, Kind: "PAYMENT", Sender: payer, Receiver: payee}
	event := func(debit, credit domain.ID, number uint32, role uint32, linked bool) ledger.Transfer {
		return ledger.Transfer{ID: ledger.NewID(), Debit: debit, Credit: credit, Logical: op.ID, Amount: amount, Ledger: number, Code: uint16(kind), Role: role, Society: s.Number, Linked: linked}
	}
	switch kind {
	case domain.RootIn, domain.RootOut:
		op.Transfers = []ledger.Transfer{event(payer, payee, s.RealLedger, 1, false)}
	case domain.BudgetSend:
		op.Transfers = []ledger.Transfer{event(payer, payee, s.VirtualLedger, 1, false)}
	case domain.AccountToBudget:
		op.Transfers = []ledger.Transfer{event(payer, s.RealPool, s.RealLedger, 2, true), event(s.VirtualPool, payee, s.VirtualLedger, 3, false)}
	case domain.BudgetToAccount:
		op.Transfers = []ledger.Transfer{event(payer, s.VirtualPool, s.VirtualLedger, 2, true), event(s.RealPool, payee, s.RealLedger, 3, false)}
	default:
		return domain.ID{}, fmt.Errorf("unknown payment kind")
	}
	if err = save(ctx, tx, op, ids...); err != nil {
		return domain.ID{}, err
	}
	preparedHere := tx.Commit(ctx) == nil
	owned = false
	if err = a.submit(ctx, op, preparedHere); err != nil {
		return domain.ID{}, err
	}
	return op.ID, nil
}
