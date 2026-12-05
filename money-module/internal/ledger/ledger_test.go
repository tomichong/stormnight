package ledger

import (
	"encoding/json"
	"errors"
	tb "github.com/tigerbeetle/tigerbeetle-go"
	"money-module/internal/domain"
	"testing"
)

type fake struct {
	tb.Client
	records   map[tb.Uint128]tb.Transfer
	calls     int
	loseReply bool
}

func (f *fake) LookupTransfers(ids []tb.Uint128) ([]tb.Transfer, error) {
	var out []tb.Transfer
	for _, id := range ids {
		if x, ok := f.records[id]; ok {
			out = append(out, x)
		}
	}
	return out, nil
}
func (f *fake) CreateTransfers(events []tb.Transfer) ([]tb.CreateTransferResult, error) {
	f.calls++
	out := make([]tb.CreateTransferResult, len(events))
	for i, e := range events {
		f.records[e.ID] = e
		out[i].Status = tb.TransferCreated
	}
	if f.loseReply {
		f.loseReply = false
		return nil, errors.New("lost reply")
	}
	return out, nil
}
func TestReplayAfterLostReply(t *testing.T) {
	op := Operation{Version: 1, ID: NewID(), Kind: "PAYMENT"}
	op.Transfers = []Transfer{{ID: NewID(), Debit: NewID(), Credit: NewID(), Logical: op.ID, Amount: ^uint64(0), Ledger: 1000, Code: 1, Role: 1, Society: 1}}
	raw, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	var restored Operation
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Transfers[0] != op.Transfers[0] {
		t.Fatal("durable payload lost numeric precision or ID")
	}
	f := &fake{records: map[tb.Uint128]tb.Transfer{}, loseReply: true}
	e := Engine{Client: f}
	if _, known, err := e.Apply(restored); known || err == nil {
		t.Fatal("lost response treated as definitive")
	}
	if code, known, err := e.Apply(restored); !known || code != "" || err != nil {
		t.Fatal("reconciliation failed", code, err)
	}
	if f.calls != 1 {
		t.Fatal("duplicate creation attempted")
	}
	restored.Transfers[0].Amount--
	if _, known, err := e.Apply(restored); known || err == nil {
		t.Fatal("mismatched replay accepted")
	}
}
func TestIDRoundTrip(t *testing.T) {
	for i := 0; i < 100; i++ {
		id := NewID()
		if domain.ID(Uint(id).Bytes()) != id {
			t.Fatal("ID bytes changed")
		}
		text := id.String()
		var decoded domain.ID
		if err := decoded.UnmarshalText([]byte(text)); err != nil || decoded != id {
			t.Fatal("SQL/text round trip failed")
		}
	}
}
