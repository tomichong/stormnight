package integration

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	tb "github.com/tigerbeetle/tigerbeetle-go"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"money-module/internal/domain"
	"money-module/internal/ledger"
	pb "warchest/protos/mm_pb"
)

// The shell harness controls real dependency outages and kills the coordinator.
func TestDependencyOutage(t *testing.T) {
	phase := os.Getenv("MM_OUTAGE_PHASE")
	if phase == "" {
		t.Skip("run vm/test-outages.sh")
	}
	ctx, c, p := setup(t)
	type evidence struct {
		Society, Account domain.ID
		Prepared         int
	}
	var f evidence
	path := "/evidence/outage.json"
	write := func() {
		data, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if phase == "seed" {
		s := society(t, ctx, c)
		a := account(t, ctx, c, s)
		f.Society, _ = uuid.FromBytes(s.Id.Value)
		f.Account, _ = uuid.FromBytes(a.Id.Value)
		write()
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if phase == "outage" {
		var wg sync.WaitGroup
		results := make(chan error, 80)
		for i := 0; i < 80; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				_, err := c.PayAccountFromRoot(callCtx, &pb.RootPaymentRequest{NonRootId: wire(f.Account), Amount: 1})
				results <- err
			}()
		}
		wg.Wait()
		close(results)
		counts := map[codes.Code]int{}
		for err := range results {
			counts[status.Code(err)]++
			switch status.Code(err) {
			case codes.DeadlineExceeded, codes.Unavailable, codes.ResourceExhausted, codes.Internal, codes.Canceled:
			default:
				t.Fatalf("unexpected outage response: %s", status.Code(err))
			}
		}
		t.Logf("outage response counts: %v", counts)
		if os.Getenv("MM_OUTAGE_DEPENDENCY") == "warchest-tigerbeetle" {
			if err = p.QueryRow(ctx, `SELECT count(*) FROM ledger_operations WHERE society_id=$1 AND kind='PAYMENT' AND state='PREPARED'`, f.Society).Scan(&f.Prepared); err != nil {
				t.Fatal(err)
			}
			if f.Prepared < 1 || f.Prepared > 64 {
				t.Fatalf("pending admission bound: %d", f.Prepared)
			}
			// A second wave must not free the first wave's accepted work on timeout.
			for i := 0; i < 8; i++ {
				callCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				_, err := c.PayAccountFromRoot(callCtx, &pb.RootPaymentRequest{NonRootId: wire(f.Account), Amount: 1})
				cancel()
				if f.Prepared == 64 {
					code(t, err, codes.ResourceExhausted)
				}
			}
			if err = p.QueryRow(ctx, `SELECT count(*) FROM ledger_operations WHERE society_id=$1 AND kind='PAYMENT'`, f.Society).Scan(&f.Prepared); err != nil {
				t.Fatal(err)
			}
			if f.Prepared > 64 {
				t.Fatal("canceled callers bypassed admission bound")
			}
			t.Logf("durable pending payments retained after caller timeouts: %d", f.Prepared)
		}
		write()
		return
	}
	if phase != "verify" {
		t.Fatal("unknown outage phase")
	}
	var total, succeeded int
	if err = p.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE state='SUCCEEDED') FROM ledger_operations WHERE society_id=$1 AND kind='PAYMENT'`, f.Society).Scan(&total, &succeeded); err != nil {
		t.Fatal(err)
	}
	if total != f.Prepared || succeeded != total {
		t.Fatalf("recovery outcomes: total=%d succeeded=%d expected=%d", total, succeeded, f.Prepared)
	}
	h, err := c.GetAccountTransfers(ctx, &pb.TransfersRequest{Id: wire(f.Account)})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Transfers) != succeeded {
		t.Fatal("recovered history count mismatch")
	}
	seen := map[string]bool{}
	for _, item := range h.Transfers {
		id := string(item.TransferId.Value)
		if seen[id] {
			t.Fatal("duplicate recovered logical ID")
		}
		seen[id] = true
		var state string
		uid, err := uuid.FromBytes(item.TransferId.Value)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.QueryRow(ctx, `SELECT state FROM ledger_operations WHERE id=$1 AND society_id=$2`, uid, f.Society).Scan(&state); err != nil || state != "SUCCEEDED" {
			t.Fatal("history ID differs from durable operation", err)
		}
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
	accounts, err := native.LookupAccounts([]tb.Uint128{ledger.Uint(f.Account)})
	if err != nil || len(accounts) != 1 {
		t.Fatal("missing recovered account", err)
	}
	credits, _ := accounts[0].CreditsPosted.Uint64()
	debits, _ := accounts[0].DebitsPosted.Uint64()
	if credits-debits != uint64(succeeded) {
		t.Fatal("balance differs from exactly-once journal outcomes")
	}
	if _, err = c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: wire(f.Account), Amount: 1}); err != nil {
		t.Fatal("payments unavailable after recovery", err)
	}
}
