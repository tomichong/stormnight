// bench generates synthetic traffic. Run it only against a disposable test dataset.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	pb "warchest/protos/mm_pb"
)

type fixture struct{ account, budget *pb.UUID }
type result struct {
	Codes      map[string]int `json:"codes"`
	Successful int            `json:"successful"`
	Seconds    float64        `json:"elapsed_seconds"`
	QPS        float64        `json:"successful_per_second"`
	P50        float64        `json:"successful_p50_ms"`
	P95        float64        `json:"successful_p95_ms"`
	P99        float64        `json:"successful_p99_ms"`
	Bytes      int64          `json:"successful_response_protobuf_bytes"`
}

func run() error {
	address := flag.String("address", "money_module:6767", "public gRPC endpoint")
	mode := flag.String("mode", "payment", "metadata, payment, bridge, bank, history, mixed")
	workers := flag.Int("workers", 16, "concurrent clients")
	wallets := flag.Int("wallets", 32, "wallet pairs; use 1 for contention")
	societies := flag.Int("societies", 4, "societies across which to spread wallet pairs")
	duration := flag.Duration("duration", 10*time.Second, "measurement period")
	warmup := flag.Duration("warmup", 2*time.Second, "unmeasured warm-up period")
	seed := flag.Int("history-seed", 100, "extra transfers per account for history workload")
	flag.Parse()
	if *workers < 1 || *workers > 4096 || *wallets < 1 || *societies < 1 || *duration <= 0 || *warmup < 0 || *seed < 0 {
		return fmt.Errorf("invalid benchmark configuration")
	}
	switch *mode {
	case "metadata", "payment", "bridge", "bank", "history", "mixed":
	default:
		return fmt.Errorf("unknown mode")
	}
	conn, err := grpc.NewClient(*address, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20)))
	if err != nil {
		return err
	}
	defer conn.Close()
	c := pb.NewMoneyModuleClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	sids := make([]*pb.UUID, *societies)
	for i := range sids {
		s, err := c.CreateSociety(ctx, &pb.CreateSocietyRequest{Name: "synthetic benchmark"})
		if err != nil {
			return fmt.Errorf("seed society: %s", status.Code(err))
		}
		sids[i] = s.Id
	}
	fs := make([]fixture, *wallets)
	for i := range fs {
		owner := uuid.New()
		a, err := c.CreateAccount(ctx, &pb.CreateAccountRequest{SocietyId: sids[i%len(sids)], OwnerId: &pb.UUID{Value: owner[:]}, BudgetName: "synthetic account"})
		if err != nil {
			return fmt.Errorf("seed account: %s", status.Code(err))
		}
		b, err := c.CreateBudget(ctx, &pb.CreateBudgetRequest{SocietyId: sids[i%len(sids)], OwnerId: &pb.UUID{Value: owner[:]}, BudgetName: "synthetic budget"})
		if err != nil {
			return fmt.Errorf("seed budget: %s", status.Code(err))
		}
		fs[i] = fixture{a.Id, b.Id}
		if _, err = c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 1_000_000_000}); err != nil {
			return fmt.Errorf("seed funds: %s", status.Code(err))
		}
		if *mode == "bank" || *mode == "mixed" {
			if _, err = c.CreateBankDetails(ctx, &pb.CreateBankDetailsRequest{AccountId: a.Id, Bsb: "062000", AccountNumber: "00123456", AccountHolderName: "Synthetic Benchmark"}); err != nil {
				return fmt.Errorf("seed banking: %s", status.Code(err))
			}
		}
		if *mode == "history" {
			for j := 0; j < *seed; j++ {
				if _, err = c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 1}); err != nil {
					return fmt.Errorf("seed history: %s", status.Code(err))
				}
			}
		}
	}
	invoke := func(ctx context.Context, n uint64) (proto.Message, error) {
		f := fs[n%uint64(len(fs))]
		m := *mode
		if m == "mixed" {
			m = []string{"metadata", "payment", "bridge", "bank"}[(n/uint64(len(fs)))%4]
		}
		switch m {
		case "metadata":
			return c.ReadAccount(ctx, &pb.GetWalletDetailsRequest{Id: f.account})
		case "payment":
			return c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: f.account, Amount: 1})
		case "bridge":
			return c.PayBudgetFromAccount(ctx, &pb.PaymentRequest{PayerId: f.account, PayeeId: f.budget, Amount: 1})
		case "bank":
			return c.ReadBankDetails(ctx, &pb.ReadBankDetailsRequest{AccountId: f.account})
		default:
			return c.GetAccountTransfers(ctx, &pb.TransfersRequest{Id: f.account})
		}
	}
	phase := func(d time.Duration) result {
		start := time.Now()
		until := start.Add(d)
		var counter atomic.Uint64
		var wg sync.WaitGroup
		var mu sync.Mutex
		r := result{Codes: map[string]int{}}
		var latencies []float64
		for i := 0; i < *workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for time.Now().Before(until) {
					callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					t := time.Now()
					response, err := invoke(callCtx, counter.Add(1)-1)
					elapsed := float64(time.Since(t).Microseconds()) / 1000
					cancel()
					mu.Lock()
					r.Codes[status.Code(err).String()]++
					if err == nil {
						r.Successful++
						latencies = append(latencies, elapsed)
						r.Bytes += int64(proto.Size(response))
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		r.Seconds = time.Since(start).Seconds()
		r.QPS = float64(r.Successful) / r.Seconds
		sort.Float64s(latencies)
		if len(latencies) > 0 {
			r.P50 = latencies[(len(latencies)-1)*50/100]
			r.P95 = latencies[(len(latencies)-1)*95/100]
			r.P99 = latencies[(len(latencies)-1)*99/100]
		}
		return r
	}
	if *warmup > 0 {
		_ = phase(*warmup)
	}
	r := phase(*duration)
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"mode": *mode, "workers": *workers, "wallet_pairs": *wallets, "societies": *societies, "duration": duration.String(), "warmup": warmup.String(), "history_seed": *seed, "result": r})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
