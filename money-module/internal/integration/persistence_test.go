package integration

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	tb "github.com/tigerbeetle/tigerbeetle-go"
	"money-module/internal/domain"
	"money-module/internal/ledger"
	"money-module/internal/store"
	"net"
	"os"
	"testing"
	pb "warchest/protos/mm_pb"
)

type fixture struct{ Society, Account, Budget, Existing, Recovered domain.ID }

func wire(v domain.ID) *pb.UUID { return &pb.UUID{Value: v[:]} }
func TestPersistenceAndRecovery(t *testing.T) {
	phase := os.Getenv("MM_PERSIST_PHASE")
	if phase == "" {
		t.Skip("run vm/test-persistence.sh")
	}
	ctx, c, p := setup(t)
	path := "/evidence/fixture.json"
	if phase == "seed" {
		s := society(t, ctx, c)
		a := account(t, ctx, c, s)
		b := budget(t, ctx, c, s)
		if _, err := c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 100}); err != nil {
			t.Fatal(err)
		}
		payment, err := c.PayBudgetFromAccount(ctx, &pb.PaymentRequest{PayerId: a.Id, PayeeId: b.Id, Amount: 40})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.CreateBankDetails(ctx, &pb.CreateBankDetailsRequest{AccountId: a.Id, Bsb: "062000", AccountNumber: "00123456", AccountHolderName: "Persistence Fixture"}); err != nil {
			t.Fatal(err)
		}
		f := fixture{}
		f.Society, _ = uuid.FromBytes(s.Id.Value)
		f.Account, _ = uuid.FromBytes(a.Id.Value)
		f.Budget, _ = uuid.FromBytes(b.Id.Value)
		f.Existing, _ = uuid.FromBytes(payment.TransactionId.Value)
		f.Recovered = ledger.NewID()
		societyRow, err := store.Society(ctx, p, f.Society, "")
		if err != nil {
			t.Fatal(err)
		}
		// Reconstruct the two important crash windows: committed ledger with missing SQL
		// completion, and durable preparation with no ledger submission at all.
		if _, err = p.Exec(ctx, `UPDATE ledger_operations SET state='PREPARED' WHERE id=$1`, f.Existing); err != nil {
			t.Fatal(err)
		}
		op := ledger.Operation{Version: 1, ID: f.Recovered, SocietyID: f.Society, Kind: "PAYMENT", Sender: societyRow.Root, Receiver: f.Account, Transfers: []ledger.Transfer{{ID: ledger.NewID(), Debit: societyRow.Root, Credit: f.Account, Logical: f.Recovered, Amount: 7, Ledger: societyRow.RealLedger, Code: 1, Role: 1, Society: societyRow.Number}}}
		payload, _ := json.Marshal(op)
		tx, err := p.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err = tx.Exec(ctx, `INSERT INTO ledger_operations(id,society_id,kind,payload) VALUES($1,$2,'PAYMENT',$3)`, op.ID, op.SocietyID, payload); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `INSERT INTO ledger_operation_wallets VALUES($1,$2)`, op.ID, f.Account); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(f)
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err = json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if _, err = c.ReadSociety(ctx, &pb.ReadSocietyRequest{Id: wire(f.Society)}); err != nil {
		t.Fatal(err)
	}
	if _, err = c.ReadAccount(ctx, &pb.GetWalletDetailsRequest{Id: wire(f.Account)}); err != nil {
		t.Fatal(err)
	}
	if _, err = c.ReadBudget(ctx, &pb.GetWalletDetailsRequest{Id: wire(f.Budget)}); err != nil {
		t.Fatal(err)
	}
	bank, err := c.ReadBankDetails(ctx, &pb.ReadBankDetailsRequest{AccountId: wire(f.Account)})
	if err != nil || bank.MaskedAccountNumber != "****3456" {
		t.Fatal("bank data/key not persistent", err)
	}
	history, err := c.GetSocietyTransfers(ctx, &pb.SocietyTransfersRequest{SocietyId: wire(f.Society)})
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Transfers) != 3 {
		t.Fatalf("replayed transfer duplicated or lost: %d", len(history.Transfers))
	}
	contains(t, history, wire(f.Existing), wire(f.Account), wire(f.Budget))
	var state string
	if err = p.QueryRow(ctx, `SELECT state FROM ledger_operations WHERE id=$1`, f.Recovered).Scan(&state); err != nil || state != "SUCCEEDED" {
		t.Fatal("prepared operation not recovered", err, state)
	}
	addr, err := net.ResolveTCPAddr("tcp4", "warchest-tigerbeetle:3000")
	if err != nil {
		t.Fatal(err)
	}
	native, err := tb.NewClient(tb.ToUint128(0), []string{addr.String()})
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	accounts, err := native.LookupAccounts([]tb.Uint128{ledger.Uint(f.Account), ledger.Uint(f.Budget)})
	if err != nil || len(accounts) != 2 {
		t.Fatal("ledger accounts missing", err)
	}
	for _, a := range accounts {
		credits, _ := a.CreditsPosted.Uint64()
		debits, _ := a.DebitsPosted.Uint64()
		want := uint64(40)
		if domain.ID(a.ID.Bytes()) == f.Account {
			want = 67
		}
		if credits-debits != want {
			t.Fatalf("balance after recovery: got %d want %d", credits-debits, want)
		}
	}
}
