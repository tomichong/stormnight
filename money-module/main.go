package main

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	tb "github.com/tigerbeetle/tigerbeetle-go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"log"
	"money-module/internal/app"
	"money-module/internal/ledger"
	rt "money-module/internal/runtime"
	"money-module/internal/store"
	"money-module/internal/transport"
	"net"
	"os"
	"time"
	pb "warchest/protos/mm_pb"
)

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	poolEnv := "MM_DB_MAX_CONNS"
	if os.Getenv(poolEnv) == "" && os.Getenv("MM_PG_MAX_CONNS") != "" {
		poolEnv = "MM_PG_MAX_CONNS"
	}
	n, err := rt.Int(poolEnv, 4, 1, 64)
	if err != nil {
		return err
	}
	p, err := rt.Pool(ctx, os.Getenv("MM_DATABASE_URL"), n)
	if err != nil {
		return err
	}
	defer p.Close()
	n, err = rt.Int("MM_COMPLETION_DB_MAX_CONNS", 2, 1, 16)
	if err != nil {
		return err
	}
	completion, err := rt.Pool(ctx, os.Getenv("MM_DATABASE_URL"), n)
	if err != nil {
		return err
	}
	defer completion.Close()
	// A dedicated connection holds the coordinator lock without consuming pool slots.
	ownerConfig := p.Config().ConnConfig.Copy()
	ownerConfig.RuntimeParams["application_name"] = "money-module-coordinator"
	owner, err := pgx.ConnectConfig(ctx, ownerConfig)
	if err != nil {
		return err
	}
	defer owner.Close(context.Background())
	var locked bool
	if err = owner.QueryRow(ctx, `SELECT pg_try_advisory_lock(6767006)`).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return fmt.Errorf("another money coordinator is already active")
	}
	addr, err := net.ResolveTCPAddr("tcp4", rt.Env("TIGERBEETLE_ADDRESS", "warchest-tigerbeetle:3000"))
	if err != nil {
		return err
	}
	client, err := tb.NewClient(tb.ToUint128(0), []string{addr.String()})
	if err != nil {
		return err
	}
	if err = client.Nop(); err != nil {
		client.Close()
		return err
	}
	limit, err := rt.Int("MM_MAX_INFLIGHT", 64, 1, 4096)
	if err != nil {
		client.Close()
		return err
	}
	capacity, err := rt.Int("MM_METADATA_CACHE_ENTRIES", 10000, 0, 1000000)
	if err != nil {
		client.Close()
		return err
	}
	historyCapacity, err := rt.Int("MM_HISTORY_CACHE_ENTRIES", 10000, 0, 100000)
	if err != nil {
		client.Close()
		return err
	}
	historyInflight, err := rt.Int("MM_HISTORY_MAX_INFLIGHT", 2, 1, 64)
	if err != nil {
		client.Close()
		return err
	}
	service := app.New(&store.Store{Pool: p, Completion: completion}, &ledger.Engine{Client: client}, limit, capacity, historyCapacity)
	defer service.Stop()
	// Losing this session releases the single-coordinator lock. Stop work as
	// soon as that is detected; never silently reconnect without the lock.
	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	monitorDone := make(chan struct{})
	ownershipFailure := make(chan error, 1)
	go func() {
		defer close(monitorDone)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-monitorCtx.Done():
				return
			case <-ticker.C:
				checkCtx, cancelCheck := context.WithTimeout(monitorCtx, 2*time.Second)
				err := owner.Ping(checkCtx)
				cancelCheck()
				if err != nil {
					if monitorCtx.Err() == nil {
						ownershipFailure <- fmt.Errorf("coordinator ownership connection lost")
						service.Stop()
					}
					return
				}
			}
		}
	}()
	defer func() { stopMonitor(); <-monitorDone }()
	if err = service.Recover(context.Background()); err != nil {
		service.Stop()
		return err
	}
	conn, err := grpc.NewClient(rt.Env("MM_BANKING_ADDRESS", "banking:6768"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		service.Stop()
		return err
	}
	defer conn.Close()
	server, metrics := rt.NewServer(limit, map[string]*pgxpool.Pool{"foreground": p, "completion": completion}, historyInflight)
	metrics.Extra = service.Stats
	log.Printf("configuration: foreground_connections=%d completion_connections=%d max_inflight=%d cache_entries=%d", p.Config().MaxConns, completion.Config().MaxConns, limit, capacity)
	pb.RegisterMoneyModuleServer(server, &transport.Server{App: service, Bank: pb.NewMoneyModuleClient(conn)})
	return rt.Serve(server, metrics, ":"+rt.Env("MM_PORT", "6767"), rt.Env("MM_DIAGNOSTICS_ADDRESS", "127.0.0.1:9090"), service.Stop, ownershipFailure)
}
func main() {
	if err := run(); err != nil {
		log.Print("money module startup or shutdown failed: ", err)
		os.Exit(1)
	}
}
