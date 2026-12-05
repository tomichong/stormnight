package main

import (
	"context"
	"fmt"
	"log"
	db "money-module/db/postgres"
	rt "money-module/internal/runtime"
	"os"
	"time"
)

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	p, err := rt.Pool(ctx, os.Getenv("MM_ADMIN_DATABASE_URL"), 2)
	if err != nil {
		return err
	}
	defer p.Close()
	if err = db.Migrate(ctx, p); err != nil {
		return err
	}
	for _, role := range []struct{ name, env string }{{"mm_money", "MM_MONEY_PASSWORD"}, {"mm_bank", "MM_BANK_PASSWORD"}} {
		password := os.Getenv(role.env)
		if len(password) < 24 {
			return fmt.Errorf("missing runtime database password")
		}
		var exists bool
		if err = p.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)`, role.name).Scan(&exists); err != nil {
			return err
		}
		verb := "CREATE"
		if exists {
			verb = "ALTER"
		}
		var sql string
		if err = p.QueryRow(ctx, `SELECT format('%s ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD %L',$1::text,$2::text,$3::text)`, verb, role.name, password).Scan(&sql); err != nil {
			return err
		}
		if _, err = p.Exec(ctx, sql); err != nil {
			return fmt.Errorf("runtime role provisioning failed")
		}
	}
	_, err = p.Exec(ctx, `
 REVOKE CREATE ON SCHEMA public FROM PUBLIC;
 GRANT USAGE ON SCHEMA public TO mm_money,mm_bank;
 GRANT SELECT,INSERT,UPDATE ON societies,account,ledger_operations,ledger_operation_wallets TO mm_money;
 GRANT USAGE,SELECT ON SEQUENCE society_number_seq,society_ledger_seq TO mm_money;
 GRANT SELECT ON societies,account TO mm_bank;
 GRANT UPDATE(id) ON societies,account TO mm_bank;
 GRANT SELECT,INSERT,UPDATE,DELETE ON bank_details TO mm_bank;
 GRANT SELECT,INSERT ON bank_crypto_metadata TO mm_bank;
 GRANT INSERT ON bank_details_audit TO mm_bank;
 GRANT USAGE,SELECT ON SEQUENCE bank_details_audit_id_seq TO mm_bank;
 REVOKE UPDATE,DELETE,TRUNCATE ON bank_details_audit FROM mm_bank,mm_money;
 `)
	return err
}
func main() {
	if err := run(); err != nil {
		log.Print("migration failed: ", err)
		os.Exit(1)
	}
}
