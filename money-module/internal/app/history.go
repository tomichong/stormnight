package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"money-module/internal/domain"
	"money-module/internal/ledger"
	"money-module/internal/store"
	"sort"
)

func (a *App) History(ctx context.Context, id domain.ID, kind *domain.Kind) ([]domain.LogicalTransfer, error) {
	sid := id
	var wallet *domain.ID
	if kind != nil {
		w, err := a.ReadWallet(ctx, id, *kind)
		if err != nil {
			return nil, err
		}
		sid = w.SocietyID
		wallet = &id
	}
	s, err := store.Society(ctx, a.Store.Pool, sid, "")
	if err != nil {
		return nil, err
	}
	events, err := a.Ledger.History(s, wallet)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	ops := make(map[domain.ID]historyMetadata)
	var fetched []historyMetadata
	seen := map[domain.ID]bool{}
	for _, t := range events {
		logical := domain.ID(t.UserData128.Bytes())
		if !seen[logical] {
			seen[logical] = true
			if cached, ok := a.historyCache.get(sid, logical); ok {
				ops[logical] = cached
			} else {
				ids = append(ids, logical.String())
			}
		}
	}
	for start := 0; start < len(ids); start += 1000 {
		end := min(start+1000, len(ids))
		rows, err := a.Store.Pool.Query(ctx, `SELECT payload FROM ledger_operations WHERE id=ANY($1::uuid[]) AND society_id=$2 AND kind='PAYMENT'`, ids[start:end], sid)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var b []byte
			if err = rows.Scan(&b); err != nil {
				rows.Close()
				return nil, err
			}
			var op ledger.Operation
			if err = json.Unmarshal(b, &op); err != nil {
				rows.Close()
				return nil, err
			}
			if op.Version != 1 || op.Kind != "PAYMENT" || op.SocietyID != sid || len(op.Transfers) < 1 || len(op.Transfers) > 2 {
				rows.Close()
				return nil, fmt.Errorf("invalid logical transfer metadata")
			}
			value := historyMetadata{ID: op.ID, SocietyID: op.SocietyID, Sender: op.Sender, Receiver: op.Receiver, Count: len(op.Transfers)}
			copy(value.Transfers[:], op.Transfers)
			ops[op.ID] = value
			fetched = append(fetched, value)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	grouped := map[domain.ID]domain.LogicalTransfer{}
	counts := map[domain.ID]int{}
	for _, t := range events {
		id := domain.ID(t.UserData128.Bytes())
		op, ok := ops[id]
		if !ok {
			return nil, fmt.Errorf("missing logical transfer metadata")
		}
		matches := false
		for _, expected := range op.Transfers[:op.Count] {
			w := expected.Native()
			if w.ID == t.ID && w.DebitAccountID == t.DebitAccountID && w.CreditAccountID == t.CreditAccountID && w.Amount == t.Amount && w.Ledger == t.Ledger && w.UserData128 == t.UserData128 && w.UserData64 == t.UserData64 && w.UserData32 == t.UserData32 && w.Code == t.Code {
				matches = true
				break
			}
		}
		if !matches {
			return nil, fmt.Errorf("ledger history payload mismatch")
		}
		counts[id]++
		if kind != nil && op.Sender != *wallet && op.Receiver != *wallet {
			return nil, fmt.Errorf("history wallet mismatch")
		}
		if old, exists := grouped[id]; !exists || t.Timestamp < old.Timestamp {
			grouped[id] = domain.LogicalTransfer{ID: id, Sender: op.Sender, Receiver: op.Receiver, Timestamp: t.Timestamp}
		}
	}
	out := make([]domain.LogicalTransfer, 0, len(grouped))
	for id, t := range grouped {
		if kind == nil && counts[id] != ops[id].Count {
			return nil, fmt.Errorf("incomplete linked history")
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Timestamp == out[j].Timestamp {
			return bytes.Compare(out[i].ID[:], out[j].ID[:]) < 0
		}
		return out[i].Timestamp < out[j].Timestamp
	})
	// Publish only after the ledger payload and response have been validated.
	// Each request still queries TigerBeetle, so cached metadata never hides new
	// payments or changes the history snapshot boundary.
	for _, value := range fetched {
		a.historyCache.put(value)
	}
	return out, nil
}
