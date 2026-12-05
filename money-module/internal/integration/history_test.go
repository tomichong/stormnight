package integration

import (
	"bytes"
	"context"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sync"
	"testing"
	pb "warchest/protos/mm_pb"
)

func TestHistoryPagination(t *testing.T) {
	ctx, c, _ := setup(t)
	s := society(t, ctx, c)
	a := account(t, ctx, c, s)
	const count = 8200
	jobs := make(chan int)
	var wg sync.WaitGroup
	ids := sync.Map{}
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				r, err := c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 1})
				if err != nil {
					t.Errorf("funding: %v", err)
					continue
				}
				ids.Store(string(r.TransactionId.Value), true)
			}
		}()
	}
	for i := 0; i < count; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if t.Failed() {
		return
	}
	for _, get := range []func(context.Context) (*pb.TransfersResponse, error){func(ctx context.Context) (*pb.TransfersResponse, error) {
		return c.GetSocietyTransfers(ctx, &pb.SocietyTransfersRequest{SocietyId: s.Id})
	}, func(ctx context.Context) (*pb.TransfersResponse, error) {
		return c.GetAccountTransfers(ctx, &pb.TransfersRequest{Id: a.Id})
	}} {
		r, err := get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Transfers) != count {
			t.Fatalf("history truncated: got %d want %d", len(r.Transfers), count)
		}
		seen := map[string]bool{}
		for _, x := range r.Transfers {
			k := string(x.TransferId.Value)
			if _, ok := ids.Load(k); !ok || seen[k] {
				t.Fatal("unknown or duplicate history ID")
			}
			seen[k] = true
			if !bytes.Equal(x.Receiver.Value, a.Id.Value) {
				t.Fatal("incorrect receiver")
			}
		}
	}
}
func TestArchiveRace(t *testing.T) {
	ctx, c, _ := setup(t)
	s := society(t, ctx, c)
	a := account(t, ctx, c, s)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 1})
			if err != nil && status.Code(err) != codes.FailedPrecondition {
				t.Errorf("racing transfer: %v", err)
			}
		}()
	}
	close(start)
	if _, err := c.ArchiveSociety(ctx, &pb.ArchiveSocietyRequest{Id: s.Id}); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	_, err := c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 1})
	code(t, err, codes.FailedPrecondition)
}
