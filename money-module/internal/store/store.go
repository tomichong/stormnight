package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"money-module/internal/domain"
)

type DB interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}
type Store struct {
	Pool       *pgxpool.Pool
	Completion *pgxpool.Pool
}

func Map(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Fail("NotFound", "record does not exist")
	}
	var p *pgconn.PgError
	if errors.As(err, &p) && p.Code == "23505" {
		return domain.Fail("AlreadyExists", "record already exists")
	}
	return err
}
func Society(ctx context.Context, q DB, id domain.ID, lock string) (domain.Society, error) {
	var s domain.Society
	err := q.QueryRow(ctx, `SELECT id,name,number,real_ledger,virtual_ledger,root_id,real_pool_id,virtual_pool_id,lifecycle,archived_at IS NOT NULL FROM societies WHERE id=$1 `+lock, id).Scan(&s.ID, &s.Name, &s.Number, &s.RealLedger, &s.VirtualLedger, &s.Root, &s.RealPool, &s.VirtualPool, &s.State, &s.Archived)
	return s, Map(err)
}
func Wallet(ctx context.Context, q DB, id domain.ID, lock string) (domain.Wallet, error) {
	var w domain.Wallet
	err := q.QueryRow(ctx, `SELECT id,society_id,owner_id,account_name,owner_type::text,account_type::text,lifecycle,archived_at IS NOT NULL FROM account WHERE id=$1 AND society_id IS NOT NULL `+lock, id).Scan(&w.ID, &w.SocietyID, &w.OwnerID, &w.Name, &w.OwnerType, &w.Kind, &w.State, &w.Archived)
	return w, Map(err)
}
func ActiveSociety(s domain.Society) error {
	if s.Archived || s.State != "READY" {
		return domain.Fail("FailedPrecondition", "society is not active")
	}
	return nil
}
func ActiveWallet(w domain.Wallet, kind domain.Kind) error {
	if w.Kind != kind {
		return domain.Fail("InvalidArgument", "incorrect wallet type")
	}
	if w.Archived || w.State != "READY" {
		return domain.Fail("FailedPrecondition", "wallet is not active")
	}
	return nil
}
func EligibleBank(ctx context.Context, q DB, id domain.ID) (domain.Wallet, error) {
	w, err := Wallet(ctx, q, id, "")
	if err != nil {
		return w, err
	}
	s, err := Society(ctx, q, w.SocietyID, "FOR SHARE")
	if err != nil {
		return w, err
	}
	w, err = Wallet(ctx, q, id, "FOR SHARE")
	if err != nil {
		return w, err
	}
	if err = ActiveWallet(w, domain.Real); err != nil {
		return w, err
	}
	return w, ActiveSociety(s)
}
