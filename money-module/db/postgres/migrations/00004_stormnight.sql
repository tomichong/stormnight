-- Canonical adoption baseline. Existing historical migrations are retained, not replayed.
DO $$ BEGIN
 IF to_regclass('public.accounts') IS NOT NULL THEN
   RAISE EXCEPTION 'Legacy plural accounts schema requires reviewed migration; data was not modified';
 END IF;
 IF to_regclass('public.account') IS NOT NULL THEN
   IF EXISTS (SELECT FROM account WHERE owner_type::text NOT IN ('WORLD','PLATFORM')) AND NOT EXISTS (SELECT FROM information_schema.columns WHERE table_name='account' AND column_name='society_id') THEN
     RAISE EXCEPTION 'Legacy wallets require reviewed society adoption; data was not modified';
   END IF;
 END IF;
END $$;
DO $$ BEGIN CREATE TYPE account_type AS ENUM ('VIRTUAL','REAL'); EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN CREATE TYPE owner_type AS ENUM ('ORGANISATION','USER','PLATFORM','WORLD'); EXCEPTION WHEN duplicate_object THEN NULL; END $$;
CREATE SEQUENCE IF NOT EXISTS society_number_seq MINVALUE 1;
CREATE SEQUENCE IF NOT EXISTS society_ledger_seq MINVALUE 1000 MAXVALUE 4294967295 START 1000;
CREATE TABLE IF NOT EXISTS societies (
 id uuid PRIMARY KEY, name text NOT NULL, number bigint NOT NULL UNIQUE DEFAULT nextval('society_number_seq'),
 real_ledger bigint NOT NULL UNIQUE DEFAULT nextval('society_ledger_seq'), virtual_ledger bigint NOT NULL UNIQUE DEFAULT nextval('society_ledger_seq'),
 root_id uuid NOT NULL, real_pool_id uuid NOT NULL, virtual_pool_id uuid NOT NULL,
 lifecycle text NOT NULL CHECK(lifecycle IN ('PROVISIONING','READY','FAILED')), archived_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(), CHECK(real_ledger<>virtual_ledger)
);
CREATE TABLE IF NOT EXISTS account (
 id uuid PRIMARY KEY, account_type account_type NOT NULL, account_name text NOT NULL,
 owner_type owner_type NOT NULL, owner_id uuid NOT NULL, archived_at timestamptz
);
ALTER TABLE account ADD COLUMN IF NOT EXISTS society_id uuid REFERENCES societies(id);
ALTER TABLE account ADD COLUMN IF NOT EXISTS lifecycle text NOT NULL DEFAULT 'READY';
ALTER TABLE account ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS account_society_idx ON account(society_id);
CREATE TABLE IF NOT EXISTS ledger_operations (
 id uuid PRIMARY KEY, society_id uuid NOT NULL REFERENCES societies(id), wallet_id uuid REFERENCES account(id),
 kind text NOT NULL CHECK(kind IN ('SOCIETY','WALLET','PAYMENT')),
 payload jsonb NOT NULL, state text NOT NULL DEFAULT 'PREPARED' CHECK(state IN ('PREPARED','SUCCEEDED','FAILED')),
 outcome text NOT NULL DEFAULT '', created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ledger_operations_pending_idx ON ledger_operations(society_id) WHERE state='PREPARED';
CREATE TABLE IF NOT EXISTS ledger_operation_wallets (
 operation_id uuid REFERENCES ledger_operations(id), wallet_id uuid REFERENCES account(id), PRIMARY KEY(operation_id,wallet_id)
);
CREATE INDEX IF NOT EXISTS operation_wallet_idx ON ledger_operation_wallets(wallet_id);
CREATE TABLE IF NOT EXISTS bank_details (
 account_id uuid PRIMARY KEY REFERENCES account(id), format_version integer NOT NULL,
 key_id text NOT NULL, nonce bytea NOT NULL, ciphertext bytea NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS bank_details_audit (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, account_id uuid, action text NOT NULL,
 outcome text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bank_audit_account_idx ON bank_details_audit(account_id,created_at);
CREATE TABLE IF NOT EXISTS bank_crypto_metadata (
 id integer PRIMARY KEY CHECK(id=1), key_id text NOT NULL, nonce bytea NOT NULL, ciphertext bytea NOT NULL
);
CREATE OR REPLACE FUNCTION reject_bank_audit_change() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'audit records are immutable'; END $$;
DROP TRIGGER IF EXISTS bank_audit_immutable ON bank_details_audit;
CREATE TRIGGER bank_audit_immutable BEFORE UPDATE OR DELETE OR TRUNCATE ON bank_details_audit FOR EACH STATEMENT EXECUTE FUNCTION reject_bank_audit_change();
