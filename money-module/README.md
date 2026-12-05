# Money Module

The Stormnight service implements isolated societies, real accounts, virtual budgets, five payment routes, complete logical transfer history, and encrypted banking metadata. The public API is the supplied [`mm.proto`](../protos/mm.proto), on **port 6767**. `UpdateAccount` and `UpdateBudget` remain `Unimplemented`, as permitted by the contract.

Read [`progress.md`](../progress.md), especially section 18, for implementation decisions, verification evidence, remaining limits, and the optimisation sequence.

## Run from the repository root

```bash
docker build -f money-module/Dockerfile -t money-module .
./vm/bootstrap.sh
```

Bootstrap provisions persistent secrets, starts PostgreSQL and TigerBeetle, applies the canonical schema and runtime roles, starts banking and Money Module, and checks gRPC health. Python 3, Docker, and Docker Compose are required. Application containers run as non-root. Reflection and health checks are available on the public gRPC port.

The first run generates a random encryption key unless `MM_BANK_ENCRYPTION_KEY` supplies a base64-encoded 32-byte key. Secrets persist in `.devcontainer/mm.runtime.env` with mode `0600`; bootstrap derives separate runtime files for each service. These files are excluded from Git and Docker build context. Preserve the master file together with both database volumes. A missing key on an existing deployment or an incompatible supplied key stops startup; it does not silently replace the key.

Recreate containers without removing volumes:

```bash
docker compose -f .devcontainer/money-module-docker-compose.yml down
docker compose -f .devcontainer/money-module-docker-compose.yml up -d --wait
```

The default Compose project is `stormnight`. Changing `COMPOSE_PROJECT_NAME` selects different volumes; keep the same name across bootstrap, tests, and recreation. Our local verification uses `stormnight-verify`. Both projects publish port 6767, so they cannot run simultaneously on the same host. Existing starter volumes with ordinary wallets lacking society assignments require an explicit data migration before adoption. Bootstrap refuses to guess which society owns that money.

## Active implementation

| Path | Responsibility |
| --- | --- |
| `main.go` | Public server, pools, shared ledger client, recovery, coordinator ownership |
| `internal/transport` | UUID parsing, protobuf mapping, error mapping, banking proxy |
| `internal/app` | Lifecycle, archive barriers, payment journal, immutable routing cache, history reconstruction |
| `internal/store` | Parameterised metadata queries and eligibility checks |
| `internal/ledger` | TigerBeetle conversion, linked events, original-ID reconciliation, paged queries |
| `internal/banking` | Validation, AES-256-GCM, masking, banking and audit transactions |
| `internal/runtime` | Pool setup, bounded admission, health, shutdown, private diagnostics |
| `cmd/banking` | Private banking server on 6768 |
| `cmd/migrate` | Schema and runtime role provisioning |
| `cmd/bench` | Separate synthetic load generator |
| `db/postgres/migrate.go` | Embedded, transactionally applied, checksum-verified schema baseline |
| `internal/integration` | Real gRPC/PostgreSQL/TigerBeetle acceptance and recovery tests |

The earlier `internal/grpc`, `internal/service`, `internal/repository`, and generated SQL packages remain for compatibility with concurrent work, but `main.go` does **not** wire them into the new server. Add behaviour in the active packages above. The new path uses explicit typed pgx scans and parameterised SQL; the old sqlc/goose workflow is not its migration mechanism.

## Durability and concurrency

Each society receives two distinct ledger numbers and its own root and pool accounts. Ordinary wallets have TigerBeetle overdraft protection enabled. A cross-ledger payment is one linked pair of transfers sharing a logical transaction ID. History returns that logical ID and the original endpoints.

Payments and provisioning first persist their exact ledger payload and IDs in PostgreSQL. A bounded background worker submits and reconciles the operation and commits its terminal outcome. Client cancellation does not discard accepted work or free its slot prematurely. Startup reconciles prepared operations before reporting readiness. This provides internal recovery; the supplied API has no caller idempotency key, so callers must not blindly retry a timed-out payment as a new request.

Payment preparation locks current eligibility in a short PostgreSQL transaction. Archiving prevents new preparation and waits for previously prepared operations to settle. A separate completion pool lets those workers finish while an archive holds a foreground connection. Only one archive waiter acquires database resources at a time. Run one Money Module instance; a dedicated PostgreSQL advisory-lock connection rejects a second coordinator and is monitored for loss. This is not a distributed fencing or HA protocol.

The bounded cache stores only immutable wallet-to-society mappings. It never supplies an archive decision, balance, negative lookup, bank response, or history result. Disabling it with capacity zero preserves correctness. A banking read still performs an audit write; banking is therefore not a pure read workload.

## Configuration

Set runtime overrides through Compose `environment` or an override file; exporting arbitrary shell variables does not automatically pass them into containers. Generated service env files are recreated by bootstrap, so do not use them as the permanent home of tuning changes.

| Variable | Default | Meaning |
| --- | --- | --- |
| `MM_DB_MAX_CONNS` | 4 | Money foreground database connections |
| `MM_COMPLETION_DB_MAX_CONNS` | 2 | Reserved completion/recovery connections |
| `MM_BANK_DB_MAX_CONNS` | 2 | Banking database connections |
| `MM_MAX_INFLIGHT` | 64 | Public business RPC limit and accepted financial operation limit |
| `MM_BANK_MAX_INFLIGHT` | 16 | Banking RPC limit |
| `MM_METADATA_CACHE_ENTRIES` | 10000 | Maximum routing entries; zero disables |
| `MM_BANKING_ADDRESS` | `banking:6768` | Private banking endpoint |
| `TIGERBEETLE_ADDRESS` | `warchest-tigerbeetle:3000` | Ledger endpoint |
| `MM_PORT` | 6767 | Public listener |
| `MM_DIAGNOSTICS_ADDRESS` | `127.0.0.1:9090` (Money), `127.0.0.1:9091` (banking) | Private HTTP JSON diagnostics inside each container |

`MM_PG_MAX_CONNS` is an older alias when `MM_DB_MAX_CONNS` is absent. A DSN `pool_max_conns` parameter takes precedence for pools using that DSN. There is one additional coordinator connection: the default application budget is **9 connections**, plus transient migration/test/admin connections. `MM_LEDGER_MODE` and `MM_BATCH_*` are planned experiment names, not implemented switches. There is no application microbatcher yet; one shared native client is the baseline.

Diagnostics expose RPC/status counts, latency buckets, pool waits, Go heap/goroutines, cache statistics, ledger attempt timing, and pending-operation age. They contain no bank payloads. Benchmarks provide exact sample percentiles. Go heap excludes native client memory; measure container memory too. No memory limit or CPU tuning is claimed optimal for the Azure host.

## Verify and measure

```bash
# Local Go tests; CGO/native-client prerequisites are required.
cd money-module
go test ./...
go test -race ./...
go vet ./...
cd ..

# Build pinned protobuf/test tools and regenerate bindings.
./vm/generate-protos.sh

# Against an already bootstrapped test stack; creates synthetic data.
COMPOSE_PROJECT_NAME=stormnight-verify ./vm/test-integration.sh

# Stops/recreates the entire test stack, preserving volumes.
COMPOSE_PROJECT_NAME=stormnight-verify ./vm/test-persistence.sh

COMPOSE_PROJECT_NAME=stormnight-verify ./vm/benchmark.sh -mode payment -workers 16 -wallets 32 -societies 4 -warmup 5s -duration 30s
```

Benchmark modes: `metadata`, `payment` (root funding), `bridge`, `bank` (audited reads), `history`, and `mixed` (metadata/payment/bridge/bank). Use `-wallets 1 -societies 1` for contention and `-history-seed 8200` for larger history. Setup and warm-up are excluded from samples; elapsed time includes draining calls. Output includes successful throughput, successful p50/p95/p99, all gRPC status counts, and protobuf response bytes. The generator creates durable synthetic data and does not erase it. It is closed-loop; add arrival-rate-controlled overload tests before making saturation claims. Run the generator on a separate host for target-VM measurements.

The persistence test simulates both an operation prepared but not submitted and an operation executed by TigerBeetle whose PostgreSQL outcome is missing. It verifies original IDs, balances, history, and bank decryption after recreation. The additional outage harness tests real dependency stops and a SIGKILL with pending payments; exhaustive process-kill coverage at every state boundary and long-duration soak tests remain future exercises.

Databases run on the application VM. Deploy on the assigned Australian-region host; local Docker tests do not verify Azure region, attached disk performance, or the 2-vCPU/4-GB budget. See `progress.md` for evidence and the order of future optimisations.

## Additional release checks

```bash
# Run from the repository root. Secret tests use temporary directories.
python3 -m unittest discover -s vm -p test_prepare_secrets.py -v

# DISRUPTIVE: isolated test/verify project only. Stops each database in turn,
# tests caller timeouts/admission bounds, kills Money Module, then restores it.
COMPOSE_PROJECT_NAME=stormnight-verify ./vm/test-outages.sh

# Scans retained logs for known synthetic bank fields and persisted secrets.
# Only pass/fail labels are printed; no log contents or secret values are shown.
COMPOSE_PROJECT_NAME=stormnight-verify python3 vm/check-logs.py
```

The outage test waits for public gRPC readiness after restoration, including Docker restart backoff. It checks 80 concurrent requests, a maximum of 64 durable pending payments, continued admission protection after caller timeouts, and matching recovered IDs/history/balances. It tests a finite outage and one abrupt crash window; it is not an exhaustive multi-hour failure campaign.

Only the organisers can access the assigned Azure VM. They own final host/region verification, public VNet reachability, and measurements on the actual 2-vCPU/4-GB machine. No remote deployment was performed by this task. Preserve `.devcontainer/mm.runtime.env` and both data volumes across deployments. Bootstrap creates synthetic-free infrastructure; the test/benchmark scripts create synthetic data and should run only on the selected test stack.

## Bounded history optimisation

`MM_HISTORY_CACHE_ENTRIES` defaults to 10,000; set it to zero to disable the cache. Entries contain only immutable, validated logical transfer metadata and at most two native transfer descriptions, stored as fixed-size values. FIFO eviction bounds memory; no bank data, archive status, balances, or complete history responses are cached. Every history request still queries TigerBeetle and validates its returned events. New payments remain visible after cache warm-up, and archived-wallet history remains available. Private diagnostics report `app.history_cache` capacity, entries, hits, and misses.

`MM_HISTORY_MAX_INFLIGHT` defaults to 2 and is capped by the public admission limit. Excess history calls return `ResourceExhausted` before taking a general RPC slot, preserving capacity for payments. Configure this through Compose environment settings if a different tradeoff is needed. This is intentional overload protection, not a promise that arbitrary concurrent history calls all succeed. Benchmark at two workers for a cache comparison, and report rejected calls explicitly in overload tests. No batching or durability settings were changed for this optimisation.
