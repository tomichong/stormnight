package banking

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"money-module/internal/domain"
	"money-module/internal/store"
	"time"
)

type Service struct {
	Pool   *pgxpool.Pool
	Crypto *Crypto
}

func (s *Service) CheckKey(ctx context.Context) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(6767005)`); err != nil {
		return err
	}
	var key string
	var nonce, ciphertext []byte
	err = tx.QueryRow(ctx, `SELECT key_id,nonce,ciphertext FROM bank_crypto_metadata WHERE id=1`).Scan(&key, &nonce, &ciphertext)
	if errors.Is(err, pgx.ErrNoRows) {
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM bank_details`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("existing encrypted records have no sentinel")
		}
		nonce, ciphertext, err = s.Crypto.Seal(domain.ID{}, domain.BankInput{Holder: "money-module-key-check-v1"})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO bank_crypto_metadata VALUES(1,$1,$2,$3)`, s.Crypto.KeyID, nonce, ciphertext)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		value, err := s.Crypto.Open(domain.ID{}, key, nonce, ciphertext)
		if err != nil || value.Holder != "money-module-key-check-v1" {
			return fmt.Errorf("bank key does not match existing data")
		}
	}
	return tx.Commit(ctx)
}
func audit(ctx context.Context, q store.DB, id *domain.ID, action, outcome string) error {
	var arg any
	if id != nil {
		arg = *id
	}
	_, err := q.Exec(ctx, `INSERT INTO bank_details_audit(account_id,action,outcome) VALUES($1,$2,$3)`, arg, action, outcome)
	return err
}

// AuditFailure also covers malformed IDs; it deliberately never accepts raw input.
func (s *Service) AuditFailure(id *domain.ID, action string, cause error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return audit(ctx, s.Pool, id, action, domain.Code(cause))
}
func (s *Service) Do(ctx context.Context, id domain.ID, action string, in domain.BankInput) (view domain.BankView, err error) {
	defer func() {
		if err != nil {
			if auditErr := s.AuditFailure(&id, action, err); auditErr != nil {
				err = fmt.Errorf("bank operation audit failed")
			}
		}
	}()
	if action == "CREATE" || action == "UPDATE" {
		in, err = Validate(in)
		if err != nil {
			return view, err
		}
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return view, err
	}
	defer tx.Rollback(context.Background())
	if _, err = store.EligibleBank(ctx, tx, id); err != nil {
		return view, err
	}
	switch action {
	case "CREATE", "UPDATE":
		var nonce, ciphertext []byte
		nonce, ciphertext, err = s.Crypto.Seal(id, in)
		if err != nil {
			return view, err
		}
		if action == "CREATE" {
			_, err = tx.Exec(ctx, `INSERT INTO bank_details(account_id,format_version,key_id,nonce,ciphertext) VALUES($1,1,$2,$3,$4)`, id, s.Crypto.KeyID, nonce, ciphertext)
			err = store.Map(err)
		} else {
			var existing domain.ID
			err = tx.QueryRow(ctx, `UPDATE bank_details SET format_version=1,key_id=$2,nonce=$3,ciphertext=$4,updated_at=now() WHERE account_id=$1 RETURNING account_id`, id, s.Crypto.KeyID, nonce, ciphertext).Scan(&existing)
			err = store.Map(err)
		}
		if err != nil {
			return view, err
		}
		view = View(id, in)
	case "READ":
		var version int
		var key string
		var nonce, ciphertext []byte
		err = tx.QueryRow(ctx, `SELECT format_version,key_id,nonce,ciphertext FROM bank_details WHERE account_id=$1 FOR SHARE`, id).Scan(&version, &key, &nonce, &ciphertext)
		if err != nil {
			return view, store.Map(err)
		}
		if version != 1 {
			return view, fmt.Errorf("unsupported banking format")
		}
		in, err = s.Crypto.Open(id, key, nonce, ciphertext)
		if err != nil {
			return view, err
		}
		if _, err = Validate(in); err != nil {
			return view, fmt.Errorf("invalid stored banking payload")
		}
		view = View(id, in)
	case "ARCHIVE":
		var deleted domain.ID
		err = tx.QueryRow(ctx, `DELETE FROM bank_details WHERE account_id=$1 RETURNING account_id`, id).Scan(&deleted)
		if err != nil {
			return view, store.Map(err)
		}
	default:
		return view, fmt.Errorf("unknown bank operation")
	}
	if err = audit(ctx, tx, &id, action, "SUCCESS"); err != nil {
		return view, err
	}
	err = tx.Commit(ctx)
	return view, err
}
