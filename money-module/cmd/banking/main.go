package main

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"log"
	"money-module/internal/banking"
	rt "money-module/internal/runtime"
	"money-module/internal/transport"
	"os"
	"time"
	pb "warchest/protos/mm_pb"
)

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	crypto, err := banking.NewCrypto(os.Getenv("MM_BANK_ENCRYPTION_KEY"))
	if err != nil {
		return err
	}
	n, err := rt.Int("MM_BANK_DB_MAX_CONNS", 2, 1, 32)
	if err != nil {
		return err
	}
	p, err := rt.Pool(ctx, os.Getenv("MM_BANK_DATABASE_URL"), n)
	if err != nil {
		return err
	}
	defer p.Close()
	svc := &banking.Service{Pool: p, Crypto: crypto}
	if err = svc.CheckKey(ctx); err != nil {
		return err
	}
	limit, err := rt.Int("MM_BANK_MAX_INFLIGHT", 16, 1, 1024)
	if err != nil {
		return err
	}
	s, m := rt.NewServer(limit, map[string]*pgxpool.Pool{"banking": p})
	pb.RegisterMoneyModuleServer(s, &transport.BankServer{Service: svc})
	return rt.Serve(s, m, ":6768", rt.Env("MM_DIAGNOSTICS_ADDRESS", "127.0.0.1:9091"), nil)
}
func main() {
	if err := run(); err != nil {
		log.Print("banking startup or shutdown failed: ", err)
		os.Exit(1)
	}
}
