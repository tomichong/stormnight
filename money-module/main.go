package main

import (
	ctx "context"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	constants "money-module/internal/config"
	handlers "money-module/internal/grpc"
	service "money-module/internal/service"

	pb "warchest/protos/mm_pb"

	"github.com/jackc/pgx/v5/pgxpool"
	tb "github.com/tigerbeetle/tigerbeetle-go"
	"google.golang.org/grpc"
)

func init_tb() (tb.Client, error) {
	tbAddress := os.Getenv("TIGERBEETLE_ADDRESS")
	if len(tbAddress) == 0 {
		tbAddress = os.Getenv("TB_ADDRESS")
	}
	if len(tbAddress) == 0 {
		tbAddress = "3000"
	} else if strings.Contains(tbAddress, ":") {
		// TigerBeetle's C client requires a raw IP:port, not a DNS hostname.
		resolved, err := net.ResolveTCPAddr("tcp4", tbAddress)
		if err != nil {
			log.Printf("Error resolving TigerBeetle address %q: %v", tbAddress, err)
			return nil, err
		}
		tbAddress = resolved.String()
	}
	client, err := tb.NewClient(tb.ToUint128(0),
		[]string{tbAddress})
	if err != nil {
		log.Printf("Error creating client: %s", err)
		return nil, err
	}

	// boot-strap system accounts
	systemAccounts := []tb.Account{
		{
			ID:     constants.GetRealLedgerLiquidityBookId(),
			Ledger: constants.RealAccountLedger,
			Code:   constants.RealAccountCode,
		},
		{
			ID:     constants.GetRealLedgerWorldBookId(),
			Ledger: constants.RealAccountLedger,
			Code:   constants.RealAccountCode,
		},
		{
			ID:     constants.GetVirtualLedgerLiquidityBookId(),
			Ledger: constants.VirtualAccountLedger,
			Code:   constants.VirtualAccountCode,
		},
	}
	results, err := client.CreateAccounts(systemAccounts)

	if err != nil {
		log.Printf("Error creating accounts: %v", err)
		return nil, err
	}

	for _, result := range results {
		// If the account already exists or it has been created we are fine
		if result.Status != tb.AccountExists && result.Status != tb.AccountCreated {
			client.Close()
			return nil, fmt.Errorf(
				"issue with world account creating accounts: %v",
				result.Status.String(),
			)
		}
	}
	return client, nil
}

// Default Postgres pool size. pgxpool's own default is max(4, NumCPU), which
// is 4 on a 2 vCPU host. Each transfer performs several sequential reads, so
// that cap leaves requests queueing for a connection while the CPU sits idle.
// 16 keeps Postgres (max_connections=100 by default) well within limits.
const defaultPgMaxConns int32 = 16

func newPgPool(initCtx ctx.Context, dbURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return nil, fmt.Errorf("invalid MM_DATABASE_URL: %w", err)
	}

	// An explicit pool_max_conns in the URL wins; otherwise use MM_PG_MAX_CONNS
	// or the default above.
	parsedURL, _ := url.Parse(dbURL)
	if parsedURL == nil || !parsedURL.Query().Has("pool_max_conns") {
		cfg.MaxConns = defaultPgMaxConns
		if raw := os.Getenv("MM_PG_MAX_CONNS"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("invalid MM_PG_MAX_CONNS %q", raw)
			}
			cfg.MaxConns = int32(n)
		}
	}
	// Keep a few warm connections so a burst does not pay connection setup.
	cfg.MinConns = min(4, cfg.MaxConns)

	return pgxpool.NewWithConfig(initCtx, cfg)
}

func main() {
	grpcServer := grpc.NewServer(
		grpc.ChainUnaryInterceptor(handlers.RecoveryInterceptor),
	)

	initCtx, cancel := ctx.WithTimeout(ctx.Background(), 10*time.Second)
	defer cancel()

	dbURL := os.Getenv("MM_DATABASE_URL")
	if dbURL == "" {
		log.Fatal("MM_DATABASE_URL environment variable is required")
	}

	dbPool, err := newPgPool(initCtx, dbURL)
	if err != nil {
		log.Fatalf("Failed to initialise Postgres Pool: %v", err)
	}
	log.Printf("Postgres pool max connections: %d", dbPool.Config().MaxConns)
	defer dbPool.Close()
	if err = dbPool.Ping(initCtx); err != nil {
		log.Fatalf("Failed to ping Postgres: %v", err)
	}

	tbClient, err := init_tb()
	if err != nil {
		log.Fatalf("Error initialising tb client: %v", err)
	}
	defer tbClient.Close()

	service := &service.MoneyModuleService{
		Tb: tbClient,
		Pg: dbPool,
	}

	handler := &handlers.MoneyModuleHandler{
		Svc: service,
	}
	pb.RegisterMoneyModuleServer(grpcServer, handler)

	port := os.Getenv("MM_PORT")
	if port == "" {
		port = "6767"
	}

	lis, err := net.Listen("tcp", ":"+port)
	if err != nil {
		log.Fatalf("Failed to listen on port %s: %v", port, err)
	}

	log.Printf("MoneyModule gRPC server listening on :%s...", port)
	if err = grpcServer.Serve(lis); err != nil {
		log.Fatalf("gRPC server failed: %v", err)
	}
}
