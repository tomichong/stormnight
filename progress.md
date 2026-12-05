# Money Module implementation plan and progress

> **Status: core implementation is in the working tree; local build, contract, concurrency, history, and restart/recovery checks passed. Azure deployment and performance acceptance remain.**
> Prepared on 5 December 2026, Australia/Sydney. Repository inspected at commit `d74f1e4`.
> Update the progress tracker and evidence as work lands. An unchecked task is planned, not complete.

## 1. Purpose and reading order

Build the Stormnight API correctly, deploy it automatically on the assigned Azure VM, and leave clear opportunities for measured performance improvements. This document explains what to implement, why, what must remain durable, which values are fixed, and which optimisations are deferred.

For a partner joining the implementation:

1. Read sections 2–5 for requirements, current state, and architecture.
2. Follow the milestones in section 6 in order.
3. Use sections 7–13 as the implementation specification.
4. Use sections 14–17 for configuration, deployment, tests, and performance work.
5. Record actual work and evidence in section 18. Do not convert planned decisions into claims of completed implementation.

### Source of requirements

- [Event brief](event.md): competition rules and scoring.
- [Deployment requirements](platforms-deploy.md): exact build/start commands, network binding, persistence, and secrets.
- [API requirements](contract.md): behaviours and eight numbered banking/persistence requirements.
- [Supplied protobuf](mm_stormnight_complete.proto): required public wire contract.
- [Current protobuf](protos/mm.proto): starter contract, still needing replacement at inspection time.

The event specifies a 19:30 contract release and 21:30 code freeze. These are event milestones, not a claim about how much time remains when this document is read. The eight numbered requirements below are event acceptance requirements, not a complete legal opinion.

### What changed from the earlier proposals

| Earlier proposal | Final direction here | Reason |
| --- | --- | --- |
| Shared real/virtual ledgers for every society | Two distinct ledgers per society | Clearer isolation boundaries and society-scoped ledger queries. |
| Avoid all caching initially | Add bounded immutable metadata caching after correctness works | Immutable routing metadata can be reused without stale archive decisions. |
| PostgreSQL transfer-history projection | TigerBeetle is the source for committed transfer history | Avoid maintaining a separate history projection in addition to the ledger. |
| No PostgreSQL record per payment | Still retain a durable operation journal | Crash recovery, stable event IDs, archive coordination, and logical endpoints require durable information. This is not a zero-write PostgreSQL design. |
| Always depend on an externally supplied encryption key | Accept a supplied key or securely provision one on a genuinely fresh deployment | Bootstrap must work without manual steps, but must never replace a lost key for existing data. |
| Trigger protects audit while app is superuser | Dedicated runtime roles, immutable audit permissions, optional trigger defence | A superuser can bypass permissions and disable triggers. |

## 2. Success criteria and scope

### Required outcome

- Implement societies, accurate wallets, all five transfer routes, all three history routes, and four banking routes.
- Preserve society isolation, overdraft protection, transaction IDs, and data through container recreation.
- Reject invalid requests with the specified gRPC codes without crashing the process.
- Implement all eight numbered contract requirements.
- Keep the mandatory public endpoint at `0.0.0.0:6767`, published as `6767:6767`.
- Keep these exact repository-root commands working:

```bash
docker build -f money-module/Dockerfile -t money-module .
./vm/bootstrap.sh
docker compose -f .devcontainer/money-module-docker-compose.yml down
docker compose -f .devcontainer/money-module-docker-compose.yml up -d
```

Do not add `-v` to the persistence test: that deletes the named volumes being tested.

### Explicitly out of scope for the first release

- `UpdateAccount` and `UpdateBudget`: return `Unimplemented`, as the contract permits.
- Rust rewrite, Redis, Kubernetes, external queue broker, and managed databases.
- Changing the supplied public proto to add pagination, authentication fields, bulk RPCs, or idempotency keys.
- Automatically deleting banking details when archiving a wallet or society. Only `ArchiveBankDetails` explicitly requests destruction.
- Production high availability: the assigned single VM and single development TigerBeetle replica cannot provide it.
- A guarantee of a million API requests per second or a particular latency before measurement.

The event disallows AI suggestions for “latency skips.” This plan preserves validation, audits, durable completion, and the required responses. It does not rely on omitting required work; organiser interpretation of that phrase remains outside this document.

## 3. Initial repository findings

These describe the initial inspection before implementation. See section 18 for the actual implementation and test evidence.

| Area | Observed state | Work required |
| --- | --- | --- |
| Public contract | Starter `protos/mm.proto` lacks new society/bank routes; society history uses `Empty` | Replace with supplied proto and regenerate. |
| Wallet IDs | Creation handlers derive wallet ID from owner ID | Generate an independent ID for every new wallet. |
| Wallet creation | Service omits owner ID, always selects real type/ledger, ignores account creation result statuses | Correct metadata, type selection, and every ledger result. |
| Wallet reads | Service returns budget type irrespective of requested/actual type | Return accurate metadata and reject wrong route/type combinations. |
| UUID handling | Some handlers directly convert slices to `[16]byte` | Use one nil-safe, exact-length parser everywhere. |
| Society isolation | No implemented society model | Add durable societies and scoped wallets. |
| History | One TigerBeetle page; handler returns raw event ID | Page completely and return the logical transaction ID. |
| SQL schema | Bootstrap uses singular tables/uppercase enums; migrations use plural tables/lowercase enums | Establish one canonical migration stream and regenerate SQL bindings. |
| Ledger topology | Global root/pools and ledgers 67/69 | Provision per-society root/pools and distinct ledger IDs. |
| Runtime permissions | Application connects as PostgreSQL superuser | Provision separate owner and runtime roles. |
| Banking | Not implemented | Add private banking service, encrypted storage, and immutable audits. |
| Docker | Single-stage application image; TigerBeetle image uses `latest` | Use a runtime stage and a pinned compatible ledger version. |
| Tests | Existing service unit tests include expectations for current panics/behaviour | Update incorrect expectations and add real database/gRPC tests. |

## 4. Architecture and ownership

```mermaid
flowchart LR
    H[Storm harness] -->|gRPC 6767| M[Money Module / Go]
    M -->|shared client| T[TigerBeetle]
    M -->|metadata and recovery| P[PostgreSQL]
    M -->|private gRPC 6768| B[Banking service / Go]
    B -->|encrypted details and audits| P
```

### 4.1 Two application services

**Money Module owns:** public RPC registration, societies, wallets, transfer preparation, ledger execution/recovery, history reconstruction, and immutable metadata caches.

**Banking service owns:** bank validation, encryption/decryption, masking, bank-row mutations, and audit records. It reads wallet/society eligibility in PostgreSQL but does not mutate their business state.

Use a reused private gRPC connection from Money Module to banking. The banking process can register the same generated `MoneyModule` service and implement only its four banking methods; embed the generated unimplemented server for other methods. No additional public wire schema is necessary.

Use a second executable at `money-module/cmd/banking/main.go`; retain the existing Money Module entrypoint so the mandatory Docker command remains valid. Build both executables into the application image and select the banking executable through Compose `command`.

Publish only port 6767. Banking, PostgreSQL, TigerBeetle, and diagnostic endpoints stay on the private Compose network. Forward caller deadlines to banking; do not automatically retry mutations on the proxy connection.

This is a meaningful banking boundary with a separate executable and lifecycle. It adds no banking hop to payments. The organiser's precise definition of a monolith is unspecified; this design is not a promise about supper eligibility.

### 4.2 Internal layers

| Layer | Responsibility | Must not do |
| --- | --- | --- |
| gRPC handler | Parse wire input, call service, map domain output/errors | SQL, crypto, ledger-event construction, payload logging |
| Business service | Validate domain rules and coordinate operations | Depend on protobuf-generated models throughout the domain |
| Repository | Parameterised SQL and explicit transactions | Decide public gRPC error strings |
| Ledger adapter | Construct/submit/query typed ledger events; interpret pinned-version results | Assume every error means no event committed |
| Crypto component | Versioned authenticated encryption and masking helpers | Read environment variables per request or log plaintext |

Use domain structs for `Society`, `Wallet`, `BankDetailsView`, and `LogicalTransfer`. Use a single domain-error-to-gRPC mapping. Replace multi-value metadata returns with a typed wallet object.

### 4.3 Authoritative data

| Fact | Authority | In-memory treatment |
| --- | --- | --- |
| Society/wallet identity and metadata | PostgreSQL | Cache immutable routing subset after successful creation |
| Active/archive state | PostgreSQL in first release | No TTL-based authorisation cache |
| Balances and financial event execution | TigerBeetle | Never use cached balances to authorise spending |
| Committed transfer history | TigerBeetle | Query and reconstruct; no unbounded history cache |
| Intended operation and original event IDs | PostgreSQL operation journal | May be queued only after durable preparation |
| Banking data | Encrypted PostgreSQL rows | Plaintext only for current operation; no application cache |
| Banking audit | PostgreSQL append-only table | Never an in-memory-only queue |

Banking details are cosmetic metadata according to the contract. Never add a bank-details lookup or decryption to the transfer path.

## 5. Workload assumptions and performance intent

The contract does not reveal the storm's read/write ratio. Treat it as a mixed workload and measure individual classes:

- Metadata reads: society/account/budget reads.
- Financial writes: transfers plus metadata validation and recovery writes.
- Audited reads: `ReadBankDetails` performs a read **and a durable audit write**.
- Banking writes: encrypted mutation plus audit.
- Growing reads: history queries get larger as the test runs.

Optimisation priority is fewer unnecessary round trips, bounded memory/concurrency, and efficient use of existing database capabilities. Two full CPU cores do not make memory, managed-disk I/O, or database commits free. The 4 GiB budget includes Ubuntu, Docker, both databases, applications, native client allocations, filesystem cache, and builds.

The CPU/RAM and absence of a local temporary disk are documented in the [Azure Falsv6 specifications](https://learn.microsoft.com/en-us/azure/virtual-machines/sizes/compute-optimized/falsv6-series). Attached-disk performance must still be measured.

The intended first payment path is:

```text
parse -> immutable routing lookup -> short SQL validation/preparation
      -> shared TigerBeetle client -> durable SQL outcome -> response
```

Immutable caching does not remove the first version's SQL archive checks or journal writes. Later mutable-state optimisation may remove repeated eligibility reads, but journal writes remain unless the recovery protocol is deliberately redesigned.

## 6. Ordered implementation milestones

No milestone below was implemented by preparing this document.

| Milestone | Tasks | Completion gate | Status |
| --- | --- | --- | --- |
| M0: reproducible baseline | Install proto; regenerate; adapt signatures; pin compatible dependencies; build and bootstrap | Stack starts and a real RPC reaches the service | Not started |
| M1: foundation | Domain errors/types; canonical migrations; runtime roles; shared ledger adapter; config validation | Fresh/repeated schema setup and representative error tests pass | Not started |
| M2: societies/wallets | Per-society provisioning; independent IDs; correct metadata; archive coordination | Two isolated societies, multiple wallets per owner, accurate responses | Not started |
| M3: payments/recovery | Durable operation state machine; five routes; overdraft/linked semantics; crash recovery | Money conservation, isolation, and failure injection pass | Not started |
| M4: history | Full pagination; logical IDs; endpoint reconstruction; society filtering | All successful transfers appear correctly in every applicable history route | Not started |
| M5: banking | Private service; all eight requirements; key provisioning; role isolation | Validation/crypto/audit/delete/correction tests pass | Not started |
| M6: safe reuse | Bounded immutable metadata cache; shared-client concurrency; metrics | Cached/uncached behaviour identical; cold misses correct | Not started |
| M7: release verification | Exact build/bootstrap/recreation; clean deployment; restart and load tests | Complete contract passes with evidence recorded | Not started |
| M8: measured improvements | Pool/concurrency tuning, optional batcher, optional coherent mutable state | Improvement demonstrated without correctness regressions | Deferred |

Build and smoke-test after each milestone. Reserve the final 25–30 minutes of the event window for deployment, persistence, and fixes. If time is short, defer M8; do not omit mandatory history, audit, validation, or persistence behaviour.

## 7. Schema, IDs, and ledger topology

### 7.1 One schema source

Use versioned SQL migrations in `money-module/db/postgres/migrations` as the canonical schema. Configure sqlc against that same stream. Bootstrap invokes the migration runner; `vm/init_db.sql` must no longer maintain a second business schema. It may retain only idempotent bootstrap concerns such as migration/role setup.

The migration runner records applied versions and serialises concurrent migration attempts with a database advisory lock. Repeat bootstrap applies only unapplied migrations. Check generated code into the repository so the mandatory application build does not depend on manual local code generation.

Before changing the starter migration files, inspect the target's migration history. Never rewrite an already applied migration in a shared database. For an existing starter database, use a forward adoption/reconciliation migration; do not drop data to resolve singular/plural table or enum conflicts.

### 7.2 Proposed durable records

Keep the existing `account` table name to minimise unnecessary renaming. New tables use these names:

| Table | Minimum fields and invariants |
| --- | --- |
| `societies` | UUID PK, name, unique internal integer sequence, real/virtual ledger IDs, three system-account IDs, lifecycle (`PROVISIONING`, `READY`, `FAILED`), nullable `archived_at`, creation timestamp |
| `account` | Existing UUID PK and owner fields; add society FK, lifecycle, timestamps; real/virtual type; archive timestamp; explicit system-account kind where applicable |
| `ledger_operations` | UUID operation/logical ID, kind, society FK, immutable request metadata, exact versioned ledger-event payload, state (`PREPARED`, `SUCCEEDED`, `FAILED`), sanitised outcome, timestamps |
| `ledger_operation_wallets` | Operation FK and affected wallet FK; PK over both; index by wallet for archive coordination |
| `bank_details` | `account_id` PK/FK, encryption-format version, key ID, nonce, ciphertext/tag, created/updated timestamps; no plaintext BSB/account number/holder fields |
| `bank_details_audit` | Generated ID, nullable account UUID for malformed attempts, action, outcome, timestamp; no plaintext request values |
| `bank_crypto_metadata` | Singleton active key identifier and an authenticated encrypted sentinel to detect a wrong key before serving |

Do not persist a second mutable balance. Preserve the old unused `transfer` table during adoption, but do not make it a new history projection.

Index `account(society_id)`, pending operations by society/state, operation-wallet references by wallet, and audits by account/time if needed for inspection. Do not add an index to every field: each index has write and memory cost.

The operation journal is retained in the first release. It is used for recovery and logical endpoint metadata, not as proof that money moved. History includes ledger-confirmed events, even if their journal completion was temporarily delayed. Do not prune journal rows until endpoint reconstruction and recovery no longer depend on them.

### 7.3 IDs and encoding

- Generate society, wallet, and logical transaction IDs on the server; never reuse owner ID as wallet ID.
- Use `tb.ID()` where appropriate for ledger object IDs. Centralise conversion to/from exactly 16 raw bytes and PostgreSQL UUID representation.
- Test round trips; do not assume textual UUID ordering and TigerBeetle numeric ordering have identical byte interpretation.
- Keep IDs opaque to callers. Do not invent a custom UUID bit layout for type, society, or archive state.
- Validate ID existence from durable state or a confirmed immutable cache entry; attacker-controlled ID bits are never proof of existence.
- Represent account numbers and BSBs as strings to preserve leading zeros.
- Keep money as integer units. Do not introduce floating-point calculations or infer a currency scale absent from the contract.
- Persist `uint64` amounts in a representation that can hold the full range, such as `NUMERIC(20,0)` or a versioned string field in the journal; do not silently cast them to signed `BIGINT`.

### 7.4 Two ledgers per society

Allocate ledger IDs from a durable PostgreSQL sequence, with a checked range of 1 through `2^32 - 1`. Reserve legacy IDs 67/69; new allocations start at 1000. Allocate two IDs per society and persist them explicitly. Gaps after failed creation are acceptable; IDs are never recycled.

Each society receives:

- One real ledger and one virtual ledger.
- One real-ledger world/root account.
- One real-ledger liquidity pool.
- One virtual-ledger liquidity pool.

Ordinary wallets are credit-normal and use `DebitsMustNotExceedCredits`. Root/pool accounts use the intentionally unrestricted balancing behaviour of the starter design; they must not be exposed as user-created wallets.

Keep account/transfer codes as named, versioned constants. Suggested account codes are `1 = real wallet`, `2 = virtual wallet`, `3 = root`, `4 = real pool`, `5 = virtual pool`. Suggested transfer codes are `1 = root to account`, `2 = account to root`, `3 = budget to budget`, `4 = account to budget`, `5 = budget to account`.

For transfer events:

- `UserData128`: logical transaction ID, identical on both linked legs.
- `UserData64`: immutable internal society sequence, useful for correlation/filtering.
- `UserData32`: named leg role (`1 = single`, `2 = debit-side bridge`, `3 = credit-side bridge`).

These are storage-format constants, not arbitrary performance switches. A future change needs backward-compatible decoding and migration planning.

**Isolation limitation:** separate ledgers prevent a direct event between different ledgers, but buggy application code could still construct a valid bridge leg in society A and another in society B. Explicit same-society validation remains mandatory.

### 7.5 Existing data

The clean deployment is the primary event path; repeated startup of that deployment must be supported. Do not silently discard starter data if it exists.

For consistent old single-society data, an adoption migration may assign it to one durable legacy society using ledgers 67/69 and the existing system IDs. Validate ledger accounts against metadata before marking it ready. Do not rewrite the ledger of an existing TigerBeetle account.

If old metadata is inconsistent with TigerBeetle, or both conflicting table families contain data, stop migration with an actionable diagnostic. Preserve volumes and require a reviewed repair; do not guess ownership or fabricate balances. Existing starter defects mean arbitrary old databases cannot safely be auto-repaired.

## 8. Public API behaviour

### 8.1 Common validation and errors

Parse nil/malformed UUIDs uniformly; require exactly 16 bytes. Reject zero amounts and same payer/payee. Convert protobuf owner enums explicitly (`ORG` to `ORGANISATION`); reject unknown enum values. Trim names when checking for blank input. Do not include submitted names, BSBs, account numbers, or protobuf dumps in errors.

| Domain condition | gRPC response |
| --- | --- |
| Invalid syntax, wrong wallet type, zero amount, self-transfer | `InvalidArgument` |
| Missing society, wallet, or bank details | `NotFound` |
| Cross-society transfer | `PermissionDenied` |
| Archived society/wallet or insufficient funds | `FailedPrecondition` |
| Duplicate bank-details creation | `AlreadyExists` |
| Unexpected database, crypto, or ledger failure | `Internal` |
| Admission capacity exhausted | `ResourceExhausted` |
| Caller deadline/cancellation | Standard gRPC deadline/cancellation status; never claim this proves a submitted payment did not execute |

Validate syntax first. For valid IDs, check existence/type before business eligibility. Do not require an external owner record in `users`: the supplied API does not create those records.

### 8.2 Society and wallet RPCs

- `CreateSociety`: reject blank name; duplicate names are allowed because uniqueness is not specified. Prepare provisioning durably, create the three system accounts as one linked account-creation group, then mark ready and return.
- `ReadSociety`: return persisted identity/name/archive status. Incomplete provisioning is not a ready society; surface an unavailable/precondition state rather than a false successful creation.
- `ArchiveSociety`: soft-archive after coordinating accepted operations. Repeated archive returns the archived society. Do not cascade deletion of wallets, balances, history, or bank rows.
- `CreateAccount`/`CreateBudget`: require a ready, active society; generate new wallet ID; preserve owner ID/type/name; use the correct ledger and wallet type. Return only after both metadata and ledger account are ready.
- `ReadAccount`/`ReadBudget`: check actual type and return all seven metadata fields accurately, including archived state. Reads of an archived wallet remain useful and are allowed.
- `ArchiveAccount`/`ArchiveBudget`: validate actual type, coordinate accepted operations, and return accurate archived metadata. Repeated archive is idempotent.
- `UpdateAccount`/`UpdateBudget`: remain `Unimplemented`.

### 8.3 Payment routes

| RPC | Logical sender/receiver | Ledger events |
| --- | --- | --- |
| `PayAccountFromRoot` | Society root -> real account | One event on the society real ledger |
| `PayRootFromAccount` | Real account -> its society root | One event on the society real ledger |
| `SendBetweenBudgets` | Virtual budget -> virtual budget | One event on the same society virtual ledger |
| `PayBudgetFromAccount` | Real account -> virtual budget | Account -> real pool; virtual pool -> budget, atomically linked |
| `PayAccountFromBudget` | Virtual budget -> real account | Budget -> virtual pool; real pool -> account, atomically linked |

Every route checks applicable wallet and society archive state. Root routes derive the root from the ordinary wallet's society, not from a global root constant. Banking details are never a precondition.

## 9. Durable operations, concurrency, and recovery

### 9.1 Operation state machine

```text
validated request -> PREPARED (PostgreSQL commit)
                  -> TigerBeetle submission
                  -> SUCCEEDED or FAILED (PostgreSQL commit)
                  -> public result

transport uncertainty / process crash -> retain PREPARED -> recovery
```

`PREPARED` means the server has durably accepted responsibility for completing/reconciling the operation. It does not prove execution. `SUCCEEDED` is written only after ledger confirmation. `FAILED` means a definite rejection whose outcome has been persisted.

1. Acquire an admission slot before doing substantial work.
2. Generate and retain one operation ID and exact ledger event IDs.
3. Start a short PostgreSQL transaction. Lock the society, then ordinary wallets in stable UUID-byte order using shared row locks. Revalidate active/type/society conditions.
4. Persist the immutable request/event payload and operation-wallet references as `PREPARED`. Commit and release the database connection.
5. Submit through the shared ledger client.
6. Interpret every event result using the pinned client/server API. Do not assume a result array is sparse or dense without checking that version.
7. Persist the definitive outcome through the reserved completion pool.
8. Return `PASSED` plus the logical ID only after durable success bookkeeping. Return a domain rejection only after recording its definitive failed state.

Once preparation commits, client cancellation does not erase the accepted operation. A bounded server-owned worker continues completion/reconciliation independently of the caller's context. Before preparation commits, cancellation can abort without submitting.

Do not hold a SQL transaction or connection while waiting for TigerBeetle or while collecting a batch.

### 9.2 Archive ordering

The first release uses database coordination rather than a distributed cache protocol:

1. Acquire the affected society/wallet's exclusive row lock, following the same society-before-wallet order. Wallet archive takes a shared society lock before the wallet lock; society archive takes the exclusive society lock.
2. New prepares must acquire conflicting shared locks, so they cannot pass this archive.
3. Query durable `PREPARED` operations affecting that society/wallet. Wait for them to resolve, using fresh statements at `READ COMMITTED` visibility.
4. Completion workers update operation outcomes without acquiring the archive's parent-row locks. Do not add a final revalidation that would deadlock them against the waiting archive.
5. Mark archived and commit after the pending set is empty.
6. If the caller deadline expires, roll back; do not report a successful archive.

Allow only one archive waiter at a time initially. This is a resource-control default, not a global payment mutex. Reserve completion connections so archive waits cannot consume all database capacity needed to finish transfers.

Accepted operations may finish before the archive completes; no new operation may become accepted against the archived object after the archive commits. The concurrent ordering tests must validate this precise rule.

Banking operations use shared eligibility locks for their short transaction. A concurrent archive waits for that banking operation to finish; a bank request starting after archive observes the archived state.

The locking implementation must follow [PostgreSQL's row-lock conflicts and ordering rules](https://www.postgresql.org/docs/18/explicit-locking.html). In particular, choose a lock mode that conflicts with updating `archived_at`; a key-only shared lock is not sufficient protection for an ordinary non-key field update.

### 9.3 Crash and uncertain-outcome handling

| Failure point | Required recovery |
| --- | --- |
| Before prepared commit | No ledger submission; request may fail without financial effect |
| After prepared commit, before submission | Replay exact saved events |
| Submission may have committed but reply lost | Lookup original event IDs; compare payload; replay only the same IDs when necessary |
| Ledger succeeded, SQL completion failed | Keep prepared; reconcile and mark succeeded; never generate replacement events |
| Definite rejection not yet durably recorded | Do not send a final business rejection; retain an uncertain/recoverable operation |
| Process restarts | Recover incomplete provisioning/payments before readiness |
| Existing ledger ID has different fields | Invariant failure; stop affected processing and report sanitised diagnostic, never count as success |

TigerBeetle deduplicates successful object creation by ID. A previously rejected event may not have a stored object; replay after an uncertain outcome can be evaluated against later state. Therefore only a **durably recorded** failure is final, and a timed-out RPC is not proof of non-execution.

There is no caller idempotency key in the supplied proto. Never deduplicate public payments merely because payer/payee/amount match: repeated identical payments can be intentional. Durable IDs solve internal replay, not arbitrary caller retries.

See [TigerBeetle's reliable submission guidance](https://docs.tigerbeetle.com/coding/reliable-transaction-submission/) for why a missing response does not establish that an operation failed.

Use one recovery owner in the first deployment. On shutdown, stop admission, attempt to drain accepted work, and preserve unresolved journal rows. The native client's cancellation/close semantics must be tested; closing it must not be interpreted as rolling back submitted events.

## 10. History without a second transfer projection

### 10.1 Ledger history is the source of execution truth

- Query both society ledgers for `GetSocietyTransfers` and validate every returned ledger belongs to that society.
- Query the wallet's TigerBeetle transfers for account/budget history after existence/type validation.
- Use `UserData128` as the logical ID for newly created payments, never the bridge event ID.
- Collapse linked bridge legs to one logical payment with the original sender/receiver.
- Exclude pool-only/internal provisioning activity from public business history.
- Return `description` as empty for new payments because the input contract provides no description.
- Allow history inspection after wallet/society archival; archive blocks new financial activity, not access to persisted history.

The journal holds original logical endpoints. For wallet history, collect logical IDs from a page and bulk-load their operation metadata in one SQL query, rather than issuing one query per transfer to find the other bridge leg. Validate the metadata against the returned ledger event. Missing or inconsistent metadata is an error to investigate, not permission to fabricate an endpoint.

For society history, reconstruct pairs directly from the two ledger streams, with journal metadata available for validation. This avoids a separate PostgreSQL history-projection table, but does **not** pretend the journal is free or that every history request is SQL-free.

### 10.2 Pagination and a consistent read boundary

TigerBeetle returns bounded pages. A single `Limit: 8189` call is not “all transfers.”

The [query-transfers reference](https://docs.tigerbeetle.com/reference/requests/query_transfers/) specifies timestamp-based pagination; the [query-filter reference](https://docs.tigerbeetle.com/reference/query-filter/) specifies ledger and user-data filters.

At the start of a history request, obtain a global committed-transfer high-water timestamp using a newest-first, one-result ledger query. If there are no transfers, return empty. Use that timestamp as the inclusive upper bound for every subsequent query in this request. It comes from a committed ledger view, not the application wall clock.

Read each required stream in ascending timestamp order; advance `timestamp_min` beyond the last timestamp already processed. Check overflow/end conditions. Merge using ledger timestamps, deduplicate by logical ID, and verify both legs of bridge operations are present. The high-water capture must not cut a committed linked group in half; cover this with concurrent-write integration tests against the pinned server.

The public proto has no paging or streaming mechanism. Internal paging limits intermediate work but the final response still grows with total history. Do not silently cap the returned list. Measure response size and memory; if transport limits are reached, return an explicit error rather than a successful partial history. Arbitrarily large history with constant latency is impossible under this API.

## 11. Banking requirements 1–8

All four RPCs run in the banking service. The table numbers match the contract.

| # | Requirement | Implementation and rationale |
| --- | --- | --- |
| 1 | Validation | Accept only `[0-9]{6}` or `[0-9]{3}-[0-9]{3}` BSB format and normalise to six digits. Account number is `[0-9]{6,9}`. Trim holder name and reject blank. Validate real-wallet type, existence, and active wallet/society. Check syntax before expensive operations. |
| 2 | Encryption | Encrypt normalised BSB, account number, and holder name together using AES-256-GCM. Use a fresh cryptographic nonce for every create/update and account UUID bytes plus format version as authenticated associated data. Store no plaintext last-four field. |
| 3 | Masking/no raw logs | Return normalised BSB, holder name, and `****` plus last four digits. Construct response explicitly. No request/response payload logging, raw SQL parameter dumps, secret-bearing errors, or panic dumps of banking objects. |
| 4 | Audit | Every create/read/update/archive attempt gets a non-sensitive audit outcome. Successful reads commit an audit insert before returning; successful mutations and audits share one transaction. Runtime roles cannot update/delete/truncate audit rows or disable their protection. |
| 5 | Destruction | `ArchiveBankDetails` deletes the encrypted row and adds its audit in one transaction. Subsequent reads return `NotFound`. Keep the non-sensitive audit. Do not soft-delete bank rows. |
| 6 | Correction | Update requires an existing row, fresh validation/encryption, a fresh nonce, and transactional audit. Serialize concurrent updates with row locking; last committed update wins. Subsequent reads use the committed replacement. |
| 7 | Residency | Keep banking processing/storage on the assigned Australian VM. No external telemetry containing bank data, remote crypto service, or non-Australian database. |
| 8 | Persistence | Preserve PostgreSQL/TigerBeetle volumes and the same encryption key across recreation. Keep durable database settings. Repeat migrations safely. Recover incomplete operations before readiness. |

### 11.1 Operation defaults

- `CreateBankDetails` on an existing details row: `AlreadyExists`.
- `ReadBankDetails`, `UpdateBankDetails`, or `ArchiveBankDetails` without a details row: `NotFound`.
- Wrong wallet type: `InvalidArgument`; nonexistent wallet: `NotFound`.
- Apply the contract's archived-object precondition to banking operations on an archived wallet/society. No automatic deletion cascade is added. If the organiser requires post-archive bank deletion access, record that explicit clarification and amend this rule/test.
- Use strings for the entire banking payload; preserve leading account-number zeros.
- No arbitrary holder-name cap smaller than the configured transport request limit; the contract only requires nonblank input. Resource limits must be explicit rather than hidden validation changes.
- Database row locks protect read/update/delete ordering and audit pairing.
- Use an application runtime role distinct from migration ownership. A trigger can reject accidental mutation as additional defence, but permissions and role separation are the primary boundary.

### 11.2 Failure audits

For successful operations, audit and data outcome are atomic. After rolling back an expected failed operation, insert its rejection audit in a separate short transaction. A malformed UUID produces a nullable account ID and a sanitised reason, never the raw bytes/string.

If the database itself is unavailable, a durable database audit cannot be guaranteed. Fail the RPC; do not return success or claim that logging to memory/stdout met the audit requirement. Emit only a non-sensitive operational metric/diagnostic. This is a real availability limitation, not an excuse to omit audits during normal operation.

### 11.3 Key format and lifecycle

- Environment format: `MM_BANK_ENCRYPTION_KEY` is base64 for exactly 32 bytes. Validate at startup and initialise the cipher once.
- Persist a key identifier and authenticated sentinel. Verify the sentinel at startup so a wrong key fails readiness before serving requests.
- Store `format_version`, `key_id`, nonce, and ciphertext/tag with every bank row.
- A key ID identifies the necessary key; it does not recover a lost key or implement rotation by itself.
- Key rotation is deferred. Replacing the active environment value without retaining/decrypting old records is not rotation.
- Go cannot promise all plaintext copies are immediately wiped from memory. Minimise lifetime and avoid caches or logs; do not claim guaranteed zeroisation.

Hard deletion is the mechanism explicitly accepted by the event. PostgreSQL pages/WAL/backups can retain historical encrypted bytes; this is not a promise of immediate physical media erasure. Do not disable WAL or durability to alter that behaviour.

## 12. Caching and in-memory work

### 12.1 First cache: immutable routing only

Provide a `MetadataResolver` interface and a bounded in-process implementation. Use simple typed maps plus bounded eviction and miss coalescing; avoid a network cache and avoid an unbounded map.

| Cache entry | Fields allowed | Fields excluded |
| --- | --- | --- |
| Society routing | Society ID, real/virtual ledger IDs, root/pool IDs, internal sequence | Archive state, mutable names |
| Wallet routing | Wallet ID, society ID, wallet type, ledger ID | Archive state, balances, bank details |

Populate only after successful provisioning or a verified ready-state database read. Do not negative-cache missing IDs initially: a later successful create must be immediately visible. On eviction, fall back to PostgreSQL; eviction changes performance, not correctness.

Initial aggregate entry limit: 10,000. This is an experiment default, not a calculated RAM guarantee. Measure actual map/entry overhead and RSS. Immutable entries need no freshness TTL while these fields cannot change; if an implemented feature later allows reassignment/type changes, revise invalidation before enabling it.

The normal first-release transfer still reads live archive state under the preparation transaction. Keep the same-society/type comparisons even on cache hits. The aim is to obtain facts cheaply, not eliminate business rules.

### 12.2 Later: coherent mutable state, not a TTL shortcut

Only attempt this if measurements show live SQL eligibility reads materially affect latency. Requirements:

1. Money Module is the only writer of society/wallet lifecycle state, and there is exactly one active owner instance.
2. All affected operations share a per-entity locking/version protocol; cache misses cannot republish pre-update state after invalidation.
3. Archive blocks new affected operations, settles accepted work, commits durable state, then updates memory before acknowledging.
4. An uncertain database commit invalidates/quarantines the affected state until reloaded; do not leave an optimistic active entry.
5. Startup/recovery establishes the durable state before admitting affected traffic.
6. Eviction/reload is safe while operations hold references; active entries cannot disappear underneath coordination.
7. Banking eligibility reads remain consistent with committed PostgreSQL state.
8. Multi-instance deployment is disabled until an explicit distributed ownership/invalidation design exists.

This is deferred because it changes the concurrency proof. Do not mix it casually with the initial database-lock protocol. Re-run archive races, recovery, and differential tests before enabling it.

### 12.3 Work that stays durable

No cache replaces overdraft enforcement, ledger writes, bank audits, operation preparation, or confirmed completion. Persisting accepted work after responding would change the API's guarantees. Faster in-memory computation is useful; replacing required durable effects with memory is not.

## 13. Batching and ledger flags

### 13.1 First release

Share one TigerBeetle client across concurrent requests in Money Module. Verify its automatic batching in the pinned version. Do not instantiate one client per RPC or put a global mutex around all calls.

This shared-client behaviour is documented in the [Go client batching guide](https://docs.tigerbeetle.com/coding/clients/go/). [Linked-event semantics](https://docs.tigerbeetle.com/coding/linked-events/) explain why independent payment chains can share a batch without sharing their success/failure outcome.

Always submit both bridge legs in the same call. First leg: `Linked=true`; final leg: `Linked=false`. Independent payments must not be joined into one linked chain.

Important flags are semantic:

- Ordinary credit-normal wallets: `DebitsMustNotExceedCredits` prevents overspending atomically.
- Bridge transfers: `Linked` gives all-or-nothing financial movement.
- `history` concerns historical balance snapshots; do not enable it merely because the API lists transfers. Check pinned-version documentation before adding memory/storage-heavy features.
- Account-closing flags are a separate possible archive-enforcement design, not a drop-in substitute for society-wide archive coordination.

Do not disable invariants or enable imported-event semantics as a performance trick.

### 13.2 Optional application batcher

Implement later behind the same ledger adapter, with default mode `shared-client` and experimental mode `microbatch`.

- A queue item is one prepared logical operation containing one or two inseparable events and its completion channel.
- Initial maximum is 64 events, not 64 payments.
- Initial maximum collection delay is 250 microseconds from the first item in an empty batch. Do not reset the timer for every arrival.
- Flush on event count or timer. If the next pair would exceed the limit, leave the complete pair for the next batch.
- Bound queued work; admission slots remain held until completion, including after caller cancellation. Do not spawn an unbounded number of blocked goroutines.
- Preserve linked boundaries and correctly map results to each operation.
- The documented maximum request size is a compatibility ceiling to verify, not a target to wait for under light load.
- Shutdown/recovery preserves prepared operations; the queue is never the only copy of accepted work.

Benchmark light load as well as saturation: waiting to fill batches can increase latency. Keep the new mode only if repeated tests improve successful throughput or tail latency at the relevant load without materially degrading low-load behaviour.

## 14. Constants, configuration, and why values exist

**Classification:** contract constants cannot change for the event; storage-format constants need versioning; operational defaults are tunable; secrets must never be hardcoded.

| Setting | Initial value/policy | Classification and rationale |
| --- | --- | --- |
| Public gRPC binding | `0.0.0.0:6767`, publish `6767:6767` | Contract constant; harness depends on it |
| Banking port | Private `6768` | Deployment default; configure through `MM_BANKING_ADDRESS` |
| UUID length | 16 raw bytes | Wire-contract constant |
| BSB/account digit counts | 6 / 6–9 | Validation constants from contract |
| Mask | `****` + last four digits | Chosen consistent representation matching contract example |
| Encryption | AES-256-GCM; 32-byte decoded key | Versioned format; not user-selectable per request |
| Key, database passwords | Securely generated/provided and persisted outside Git | Secrets; no fixed fallback |
| Ledger IDs | Allocated durably; reserve 67/69; start new sequence at 1000 | Migration/allocation policy, not a performance knob |
| Account/transfer codes and leg roles | Named constants from section 7 | Stored interpretation; do not change casually |
| Money foreground DB pool | 4 connections | Tunable starting point for two CPUs |
| Money completion/recovery pool | 2 connections | Reserved capacity prevents archive/completion starvation |
| Banking DB pool | 2 connections | Tunable; audit transactions also consume connections |
| Money business admission | 64 operations | Tunable bound; retain slot for accepted background completion |
| Banking admission | 16 operations | Tunable bound |
| Concurrent archive waiters | 1 | Protects scarce foreground connections |
| Immutable cache capacity | 10,000 aggregate entries | Tunable; measure true memory footprint |
| Ledger submission mode | `shared-client` | Baseline uses native client batching |
| Experimental batch | 64 events / 250 microseconds | Disabled until tested; not guaranteed optimal |
| PostgreSQL `shared_buffers` | 128 MiB initially | Conservative shared-host baseline |
| PostgreSQL `work_mem` | 4 MiB initially | Can multiply by operations and sessions; not a total cap |
| Go CPU settings | Runtime defaults initially | Two cores are shared; do not blindly give every process dedicated cores |
| Go memory target | Derive from measured per-process budget | `GOMEMLIMIT` is soft and excludes native allocations |
| Durable database settings | Keep fsync/WAL/durable acknowledgement enabled | Correctness requirement, not a tuning shortcut |
| CPU compilation | Default Go target initially; keep CGO for ledger client | CPU-specific flags only after compatibility check and benchmark |

Use explicit environment names for tunables, such as `MM_DB_MAX_CONNS`, `MM_COMPLETION_DB_MAX_CONNS`, `MM_BANK_DB_MAX_CONNS`, `MM_MAX_INFLIGHT`, `MM_BANK_MAX_INFLIGHT`, `MM_METADATA_CACHE_ENTRIES`, `MM_LEDGER_MODE`, `MM_BATCH_MAX_EVENTS`, and `MM_BATCH_MAX_DELAY_US`. Validate ranges at startup and report effective non-secret settings once.

Do not put unmeasured container memory limits in the repository and call them optimised. First measure cold start, build overlap, steady state, and peak load; then budget all processes with OS/native-client headroom. Record chosen limits and evidence in section 18.

For the limits above, see [PostgreSQL memory settings](https://www.postgresql.org/docs/18/runtime-config-resource.html) and [Go's runtime memory-limit definition](https://go.dev/src/runtime/extern.go). Neither `work_mem` nor `GOMEMLIMIT` is a hard cap on the entire VM or all native allocations.

## 15. Deployment and secret provisioning

### 15.1 Build and startup

- Preserve the exact mandatory Docker command and existing repository-root build context.
- Use a multi-stage build, retaining required CGO runtime libraries. Verify executable startup in the runtime image; do not assume a Go binary with a native client works in `scratch`.
- Pin TigerBeetle server and client to a tested compatible pair. Start by validating the current `v0.17.9` client against the matching server release; do not upgrade one side implicitly through `latest`.
- Run generation with pinned tools in a reproducible development command; keep generated artifacts committed.
- Bootstrap prepares secrets, starts databases, applies migrations/roles, and starts both application services.
- Wait for actual database/ledger readiness, then recovery completion and gRPC health. A TCP port opening alone does not establish readiness.
- A banking failure should make banking unavailable without introducing banking calls into otherwise valid financial routes. Overall startup verification still requires both services healthy.
- Register gRPC health and reflection for smoke tests; keep profiling private and disabled by default.
- On shutdown, stop admission, drain with a bounded grace period, and preserve unresolved journal records.
- Configure Docker log rotation. Do not expose PostgreSQL or TigerBeetle through host ports.

### 15.2 Stable runtime environment file

Use `.devcontainer/mm.runtime.env` as a gitignored, mode-0600 runtime file, created atomically. Add it to `.dockerignore` as well. Reference it explicitly using Compose service `env_file`, so the exact later `docker compose ... up -d` command also loads it without shell state or additional flags.

On first bootstrap:

1. Start/inspect PostgreSQL as needed to determine whether banking crypto metadata or encrypted records already exist.
2. If a valid `MM_BANK_ENCRYPTION_KEY` was supplied, persist that effective key into the protected runtime file for subsequent recreation.
3. Otherwise reuse the persisted key.
4. Only when no previous crypto metadata/encrypted data exists, generate a cryptographically random 32-byte key and persist its base64 value.
5. If existing data needs a key and none is available, stop with a non-secret diagnostic. Never manufacture a replacement.
6. Validate the persisted/supplied key against the sentinel before readiness; an incompatible override is an error, not a rotation.

Persist runtime database credentials similarly. Separate owner/migration credentials from ordinary application roles; do not use the starter `postgres:password` superuser connection in the application. Audit permissions must be tested using the real runtime role.

Pass `MM_BANK_ENCRYPTION_KEY` through to `money_module` as required by deployment instructions and to the banking process that uses it. Money Module must not log it or decrypt details unnecessarily.

Do not print rendered Compose configuration or environment dumps containing credentials during normal bootstrap. Keep the runtime file on the persistent host filesystem; a Git pull must not replace it. The data volumes and runtime secrets file must be preserved together when moving the deployment.

## 16. Verification and test plan

### 16.1 Functional and concurrency tests

| Area | Required cases |
| --- | --- |
| IDs/errors | Nil, short, long, malformed UUIDs; unknown enums; no process crash; exact gRPC mappings |
| Societies | Blank name; create/read/archive; repeated archive; missing/archived society during wallet creation |
| Wallets | Multiple wallets for one owner; correct ID/owner/name/type/society/archive fields; wrong route/type rejection |
| Isolation | Two societies; every cross-society payment rejected; no transfer-history leakage; root resolved per society |
| Money | All five routes; zero/self payment; concurrent spending cannot overdraw; unchanged total accounting across transfers |
| Bridge payments | Both legs commit or neither; same logical ID; real sender/receiver in history |
| Archives | Transfer versus wallet/society archive; creation versus archive; bank operations versus archive; no deadlock/starvation from completion pool exhaustion |
| History | Empty, one page, multiple pages beyond 8,189 raw events; paired legs spanning pages/ledgers; concurrent writes during listing; archived-wallet history |
| Banking | Both BSB formats; leading zeros; 6/9 digit boundaries; blank holder; budget/missing/archived rejection; duplicate create; missing update/delete |
| Crypto | Round trip; fresh nonce on update; wrong key; modified tag/ciphertext; ciphertext copied to another account; sentinel validation |
| Privacy | Raw BSB/account absent from database plaintext fields and logs on successful and failed requests |
| Audit | Create/read/update/delete and rejected attempts; data/audit atomicity; runtime update/delete/truncate denied |
| Destruction/correction | Read after update reflects replacement; read after deletion returns NotFound; audit remains |
| Caching | Cached versus uncached identical; only ready objects inserted; eviction/cold misses; no stale negative cache |
| Batching | Mixed success/failure; independent chains; no pair split; count and timer flush; cancellation; queue bounds |

Update starter tests that intentionally expect panics or incorrect metadata. Passing old tests that encode broken behaviour is not a release gate.

### 16.2 Failure injection

Terminate/restart the application at each operation-state boundary: before prepare commit, after prepare, after ledger submission, after ledger confirmation, and before outcome commit. Check no duplicate financial execution, no acknowledged loss, and no readiness before reconciliation.

Simulate PostgreSQL and TigerBeetle unavailability separately. Verify bounded admitted work, sanitised errors, preserved pending records, and eventual recovery. Verify a timed-out caller cannot cause an internal retry with a new transfer ID.

Test society/wallet provisioning failures as well as payments. Orphaned ledger objects are not a reason to silently publish incomplete PostgreSQL metadata.

### 16.3 Deployment acceptance

Run the four exact commands in section 2 on a clean test deployment. Before recreation, create two societies, real/virtual wallets, successful transfers, bank data, and audits. After recreation, re-read every item, verify balances through ledger queries/test tooling, and match every logical transaction ID.

Repeat bootstrap without deleting volumes. Verify schema and key remain unchanged. Verify missing/wrong-key scenarios fail safely. Do not use live personal banking data in tests.

## 17. Further optimisation roadmap

### 17.1 Measurement first

Track per-RPC p50/p95/p99, successful operations/second, business rejections, overload rejections, internal failures, CPU, RSS, GC work, pool waits, ledger time, prepared-operation age, cache hit rate, and history response bytes. Use RPC/status labels, not society/account IDs as metric labels.

Run at least these workloads, with a load generator outside the measured VM when permitted:

1. Metadata-read-heavy with warm and cold caches.
2. Transfers spread across many wallets and societies.
3. Transfers concentrated on a small set of wallets.
4. Bank-read-heavy, including required audit writes.
5. Mixed traffic with concurrent archives/updates.
6. Large history after sustained writes.

For each change, compare repeated runs with identical dataset, concurrency, duration, VM/disk, and build. Report errors/rejections alongside throughput so rejecting more traffic cannot masquerade as a performance improvement. Record warm-up and memory peaks. Do not infer sustainable performance from a short disk-burst window.

### 17.2 Ordered experiments

| Order | Experiment | Why it may help | What makes it difficult / gate |
| --- | --- | --- | --- |
| 1 | Query shape/indexes and pooled connections | Removes avoidable SQL work | Validate plans and lock behaviour; indexes add write cost |
| 2 | Immutable cache sizing and miss coalescing | Avoids repeated routing reads | Memory is limited; still need current eligibility/preparation |
| 3 | Admission/pool/memory tuning | Prevents overload collapse and excessive waiting | Too-small pools throttle useful concurrency; too-large pools amplify contention |
| 4 | Bounded microbatcher | Amortises ledger submission work under load | Added queue delay, linked boundaries, result routing, cancellation |
| 5 | Coherent mutable metadata ownership | Can eliminate repeated eligibility SELECTs | Requires a new archive/recovery/cache-coherence proof; no TTL shortcut |
| 6 | Journal/group-commit optimisation | May reduce PostgreSQL commit overhead | Must preserve durable acceptance and per-operation outcomes; do not conflate this with ledger batching |
| 7 | History reconstruction improvements | Reduces intermediate allocations and metadata round trips | Public response still grows; no hidden truncation |
| 8 | Representative Go PGO / CPU target experiment | May improve CPU-bound application code | Profiles and exposed CPU support must be representative; cannot fix disk waits |

Rust is not planned: replacing Go does not remove database commits, locks, or response bytes. Redis is not planned: a network cache adds memory, lifecycle, and consistency work for data that can initially be cached in process.

Enabling TigerBeetle account closure, changing journal retention, adding multiple Money Module replicas, introducing key rotation, or changing the public history API are architecture changes. Give each its own design and tests; they are not late-night configuration tweaks.

### 17.3 Known limits and unresolved external facts

- The storm's request mix, concurrency, history size, and latency expectations are not supplied.
- The attached Azure disk SKU/performance is not specified in the repo.
- TigerBeetle's production hardware recommendations exceed this event VM's RAM; measure the supplied development setup. No production HA claim is made.
- The native client's auto-batching/result/cancellation behaviour must be verified for the pinned version, not assumed from a different release.
- The organiser's interpretation of “monolith” and “latency skips” is not defined precisely.
- An unlimited unary history response cannot have bounded size and constant latency.
- Application metadata isolation is not caller authentication. The proto gives no caller identity/authorisation scheme; do not claim this plan implements one.

The hardware concern comes from [TigerBeetle's production guidance](https://docs.tigerbeetle.com/operating/hardware/), which specifies at least 6 GiB per replica. The event's supplied development-mode configuration is a separate, smaller deployment that still needs direct testing.

## 18. Progress and partner handoff

### Implementation handover — 5 December 2026

The implementation was committed concurrently as `f1d9828` ("jason's eight feature"). This task did not create that commit or push it. The final handover, outage tests, log scanner, and secret-provisioning tests remain uncommitted for the user's final commit. Concurrent partner changes through `784e5f3` were preserved. The active public entrypoint now uses `internal/transport`, `internal/app`, `internal/store`, `internal/ledger`, and `internal/banking`. The earlier `internal/grpc`, `internal/service`, `internal/repository`, and generated SQL packages remain but are not wired into the new server. Consult [money-module/README.md](money-module/README.md) for commands, configuration, and the code map.

### Eight contract requirements

| Requirement | Implemented behaviour | Evidence / boundary |
| --- | --- | --- |
| 1. Input quality | Exact 16-byte UUID parsing; society/wallet eligibility; ASCII BSB and account-number validation; holder validation | Unit and live contract tests passed |
| 2. Encryption at rest | AES-256-GCM encrypts BSB, account number, and holder together; random nonce; account-bound authenticated data; persisted environment key | Crypto round-trip, tamper, nonce, cross-account, and persisted-bank tests passed |
| 3. Masking and log privacy | Only last four account digits returned; errors sanitised; no request payload logging | Response/ciphertext checks passed; repeatable scan found no known raw banking fixture values or persisted secrets in retained Compose logs |
| 4. Audit | Successful bank operations and audit commit together; rejected handler attempts receive separate PII-free audits; runtime role cannot mutate audit rows | Live create/read/update/delete audit counts and UPDATE/DELETE/TRUNCATE denial passed. Requests rejected before handler admission do not execute a bank operation |
| 5. Destruction | ArchiveBankDetails hard-deletes the encrypted row; audit retained | Live row-count and subsequent NotFound checks passed. This is contract-level hard deletion, not physical erasure from historical database backups/WAL |
| 6. Correction | Update replaces encrypted details with fresh nonce; subsequent read returns corrected masked data | Live update/read checks passed |
| 7. Australian residency | All services/databases run locally on the assigned VM; no external data service introduced | Deployment must use the supplied Australian-region VM. Local tests cannot attest actual Azure region |
| 8. Persistence | Named PostgreSQL/TigerBeetle volumes, stable secrets, prepared-operation reconciliation before readiness | Full down/up recreation passed with balances, history, metadata, and bank details intact |

Multi-society isolation, accurate wallet metadata, five payment routes, and three history routes are also implemented and exercised. UpdateAccount/UpdateBudget intentionally remain Unimplemented under the supplied scope exception.

### Milestone status

| Milestone | Implementation / evidence | Remaining work |
| --- | --- | --- |
| M0: contract/build | Supplied proto installed, generated bindings, pinned tool image, exact Docker build and healthy bootstrap passed | Final coordinator configuration fix rebuilt successfully; target-VM verification belongs to organisers |
| M1: schema/errors | Embedded canonical baseline, checksum/advisory locking, runtime roles, exact UUID/error mapping; repeat bootstrap passed | Explicit legacy-data mapping if adopting wallets without society assignment |
| M2: lifecycle | Per-society ledgers/root/pools; independent wallet IDs; provisioning states and archive barriers; live metadata/isolation/archive tests passed | More exhaustive creation/archive race cases |
| M3: payments/recovery | Durable exact payloads/IDs; linked bridge legs; bounded background reconciliation; reserved completion pool; concurrent overdraft and replay tests passed | Real dependency stops and SIGKILL with pending payments passed; exhaustive boundary coverage and extended soak remain future work |
| M4: history | Complete timestamp-bounded paging; original logical IDs/endpoints; ledger-backed reconstruction; 8,200-transfer test passed | Very large responses, history under sustained concurrent writes, memory profiling |
| M5: banking | Private service, AES-GCM, key sentinel, validation/masking, atomic audits, hard deletion, least-privilege roles | Physical backup retention and explicit key rotation are separate designs |
| M6: bounded resources/cache | Immutable wallet-to-society cache, admission limits, archive limiter, pool separation, metrics | Target-VM memory/load tuning; cache-off comparative benchmark |
| M7: deployment/verification | Non-root runtime, matching TigerBeetle 0.17.9 client/server, PostgreSQL 18.6, stable secrets, repeat bootstrap and recreation passed | Target Azure acceptance is organiser-owned; final local image verified |
| M8: optimisation | Benchmark harness and diagnostics implemented; short local smoke measurement recorded below | Comparative experiments, microbatching, PGO, further cache changes deliberately deferred until measurement |

### Important implementation decisions and deviations

1. **Explicit pgx rather than regenerated starter sqlc.** The starter SQL schema/query stream conflicts with the deployed bootstrap schema. The new path uses typed scans and parameterised statements in its active packages, with a standalone embedded adoption baseline (`00004_stormnight.sql`). Old migrations are not replayed first. `vm/init_db.sql` points to this single schema source. The runner checks a persisted checksum; extend it with a forward migration rather than modifying an applied file.
2. **Refuse ambiguous legacy adoption.** Existing ordinary wallets without society ownership cannot be safely assigned automatically. Bootstrap fails with a migration diagnostic instead of deleting records or inventing ownership. Fresh deployment and repeat bootstrap were tested.
3. **One shared native ledger client.** No application batch timer or queue was added. It is premature to pay extra queueing latency before testing the baseline. `MM_LEDGER_MODE`/`MM_BATCH_*` in the design are future switches, not active settings.
4. **Cache only wallet-to-society routing.** Active eligibility is reread and locked in PostgreSQL. Cache hits save a routing lookup; they do not skip archive checks, journal writes, ledger checks, or bank audits. Capacity is bounded, with simple eviction and zero-capacity disable support. No Redis or Rust rewrite was added.
5. **Two database commits are intentional for financial operations.** Prepare exact IDs/payload durably, submit/reconcile ledger events, then commit outcome. A successful reply waits for both ledger confirmation and durable outcome. Caller cancellation leaves accepted work recoverable. The public API has no caller idempotency token; a new caller retry is a new operation.
6. **Reserved completion connections prevent archive starvation.** Default pools are 4 foreground + 2 completion + 2 banking. A dedicated coordinator ownership connection adds one, for 9 steady-state application connections. One archive waiter holds database resources at a time. Admission bounds both requests and accepted background financial work.
7. **Single coordinator, not HA.** An advisory lock rejects a second coordinator. A two-second heartbeat detects loss and stops the service; it is not a fencing token or permission to deploy replicas. Shutdown prevents new worker registration and closes the native client once. The latest source fix obtains the coordinator connection config from the parsed pool config so DSN pool settings are not sent to PostgreSQL as server parameters.
8. **Persisted secrets are fail-closed.** A protected master environment file produces service-specific files. Existing-volume detection refuses replacement credentials if the master file is lost. A sentinel validates the key before readiness. A separate process with the wrong key was tested and exited with a sanitised error.
9. **io_uring needs container permissions.** The native TigerBeetle client required the same seccomp allowance as the supplied server in local Docker. Money and TigerBeetle use `seccomp:unconfined`; application processes remain non-root. Review a narrower syscall profile separately if required by the deployment host.
10. **Constants describe stored meaning or contract semantics.** UUID size, bank field validation, ledger account/payment/leg codes, operation format version, and encryption format must not change as tuning experiments. Ledger allocation starts at 1000 to avoid starter IDs. Pool/admission/cache sizes are tunable defaults, not proven optimal values. See section 14.

### Verification actually run

- `go test ./...`: passed across active and retained packages. Live integration tests skip unless explicitly enabled.
- `go test -race ./...`: passed. This tests Go code in those packages; it does not instrument the separately built running server used by integration tests.
- `go vet ./...`: initial test-literal warnings were fixed; final check passed.
- Required `docker build -f money-module/Dockerfile -t money-module .`: passed. The final rebuild including the coordinator connection-config fix also passed, followed by bootstrap, contract/concurrency tests, and full container recreation.
- Bootstrap on isolated Compose project `stormnight-verify`: passed; repeat bootstrap with existing volumes/key also passed.
- Live TestContract: passed, including all five payment routes, cross-society rejection, correct logical history, masking/correction/deletion, and runtime audit permission checks.
- Live TestConcurrentOverdraft: passed; 20 concurrent spends against a balance of 10 produced exactly 10 successful spends.
- Live TestHistoryPagination: passed with 8,200 transfers, beyond a single 8,189-event TigerBeetle page; account and society histories matched.
- Live TestArchiveRace: passed; archive rejected later payments and allowed already admitted work to settle.
- `vm/test-persistence.sh`: passed after full container recreation, preserving balances and encrypted details. A prepared-but-unsubmitted payment completed; an executed payment with missing SQL outcome reconciled without duplicate financial execution.
- Wrong-key banking startup: refused as expected, with no raw key/bank data in the error.
- Shell syntax and `git diff --check`: passed.
- Final-source follow-up: Docker rebuild, repeat bootstrap, all live contract/concurrency/history tests, and full persistence/recovery recreation passed again.
- `vm/test-outages.sh`: passed for TigerBeetle and PostgreSQL stops. During the ledger outage, 80 concurrent callers produced 64 deadline responses and 16 capacity rejections; exactly 64 prepared payments remained durable. Eight further calls were rejected after the first callers timed out, proving cancellation did not free accepted-work slots. After a 15-second additional outage hold and SIGKILL, all 64 recovered with matching IDs, history, and balances, without duplicates. PostgreSQL outage produced 80 Unavailable responses; coordinator exited on ownership loss, restarted, and recovered public readiness and successful new payments after database restoration.
- The first outage harness run observed a false failure from Compose's stale unhealthy status during Docker restart backoff. Diagnostics confirmed eventual application recovery. The harness now waits up to 180 seconds for the public gRPC health check; the complete rerun passed. No application change was needed.
- `python3 -m unittest discover -s vm -p test_prepare_secrets.py -v`: all four tests passed (stable re-provisioning, 0600 permissions, missing key with existing volume, wrong override, invalid initial key).
- `COMPOSE_PROJECT_NAME=stormnight-verify python3 vm/check-logs.py`: passed across retained Compose logs, checking known synthetic raw bank values and actual persisted runtime secret values without printing them.
- Go race tests and vet passed after adding the outage tests. Live integration exercises the normal container build, not an instrumented race build.

The restart test seeds durable states on both sides of ledger submission, and the outage test performs a real abrupt kill with prepared work. Neither claims every possible process-kill/network-failure boundary was injected, nor multi-hour outage coverage. Missing/invalid/mismatched key provisioning paths now have isolated automated tests. Log scanning checks known synthetic values and persisted secrets; it cannot prove privacy for arbitrary future log statements.

### Local benchmark smoke evidence

Command: `COMPOSE_PROJECT_NAME=stormnight-verify ./vm/benchmark.sh -mode payment -duration 5s -warmup 1s -workers 16 -wallets 32 -societies 4`.

| Field | Observed value |
| --- | --- |
| Environment | Local Docker Desktop Linux/amd64; Docker reported 7.749 GiB available; not Standard_F2als_v6 |
| Ledger/database | TigerBeetle client/server 0.17.9; PostgreSQL 18.6 |
| Workload | Root funding; 16 concurrent clients; 32 accounts over 4 societies; 1 second warm-up |
| Successful operations | 1,876; all returned OK |
| Measured duration including drain | 5.021 seconds |
| Successful throughput | 373.6 operations/second |
| Successful p50 / p95 / p99 | 38.074 / 62.201 / 157.819 ms |
| Response payload total | 41,272 protobuf bytes |
| Approximate container-memory snapshot during local exercise | Money 48.91 MiB; banking 12.42 MiB; PostgreSQL 65.64 MiB; TigerBeetle 1.452 GiB |

These numbers verify the harness; they are not a capacity claim, an Azure prediction, a measured improvement, or a memory peak. CPU usage exceeded the target VM's two-core budget during local exercises. The generator shares the local Docker host and uses closed-loop traffic. Future comparisons must use equal hardware/data/concurrency, sustained runs, error counts, and an external generator where possible. Do not add a batcher based on this single short run.

### Final local workload sweep

All seven workloads ran sequentially after outage recovery with 16 clients, 1 second warm-up, and 10 seconds measured traffic each. Setup/warm-up are excluded. The history workload used two accounts with 1,001 transfers each; other spread workloads used 32 wallet pairs across four societies. The contention workload used one pair in one society. All **68,524 measured requests returned OK**.

| Workload | Successful requests/sec | p50 ms | p95 ms | p99 ms | Errors |
| --- | ---: | ---: | ---: | ---: | ---: |
| metadata | 4340.0 | 3.375 | 5.977 | 8.266 | 0 |
| payment | 478.4 | 32.497 | 42.038 | 49.028 | 0 |
| bridge | 425.1 | 36.109 | 47.892 | 71.110 | 0 |
| bank | 441.5 | 33.948 | 48.411 | 94.264 | 0 |
| history | 117.7 | 128.924 | 183.569 | 277.695 | 0 |
| mixed | 629.6 | 31.753 | 44.931 | 52.030 | 0 |
| payment (one wallet) | 409.9 | 35.359 | 62.593 | 119.677 | 0 |

These are short local baselines, not evidence of an optimisation gain or sustainable Azure capacity. No batching, durability flags, validation shortcuts, or unmeasured pool changes were enabled. Bank reads still include durable audits. History responses scale with transfer count; this run transferred about 73.5 MB of history protobuf responses. The raw local results are in `/tmp/stormnight-release-benchmarks.jsonl`; the summary above is preserved in this document.

Only organisers can run target-VM acceptance. Release checks available locally are complete; deployment/region verification and target-machine measurements remain explicitly organiser-owned.

### Partner's next steps

1. Implementation files are in commit `f1d9828`; include the final README/progress.md updates, integration outage test, and three vm verification scripts in your final commit. Runtime `.env` files were verified ignored and untracked. Nothing was pushed by this task.
2. Organisers must run the image build and bootstrap on the assigned Australian-region VM, retaining the runtime secrets file and named volumes. The user confirmed only organisers have access. They must confirm effective region, memory, disk, and public port; all these commands passed locally.
3. Run `vm/test-integration.sh` and `vm/test-persistence.sh` against a test stack before event traffic. The persistence script restarts the entire selected stack; never add `-v`.
4. Repeat `vm/benchmark.sh` workloads on target-equivalent hardware: metadata, payment, bridge, bank, history, mixed, and one-wallet contention. The local baseline and dependency-outage exercises are recorded here; extended soak and combined archive/write pressure remain future experiments.
5. Record target-VM p50/p95/p99, success/error rates, CPU, container memory peaks, pool waits, pending age, and cache hit rate. Tune pool/admission settings before experimenting with microbatching.
6. Keep the invariants in sections 7–13. Any later mutable cache, multiple coordinators, caller idempotency extension, key rotation, journal retention change, or Rust rewrite needs a separate justification and correctness tests.

## 19. Reference material

These sources explain mechanisms; verify compatibility with the pinned software versions. Proposed limits and service boundaries above are our design choices, not vendor performance guarantees.

- [Azure Falsv6 specifications](https://learn.microsoft.com/en-us/azure/virtual-machines/sizes/compute-optimized/falsv6-series): VM resources and storage ceilings.
- [TigerBeetle hardware](https://docs.tigerbeetle.com/operating/hardware/): production hardware guidance and remote storage tradeoffs.
- [TigerBeetle requests](https://docs.tigerbeetle.com/coding/requests/): events, batching, and request semantics.
- [TigerBeetle Go client](https://docs.tigerbeetle.com/coding/clients/go/): shared-client usage and batching.
- [Linked events](https://docs.tigerbeetle.com/coding/linked-events/): independent chains and atomic linked operations.
- [Reliable transaction submission](https://docs.tigerbeetle.com/coding/reliable-transaction-submission/): stable IDs and uncertain outcomes.
- [Query filter](https://docs.tigerbeetle.com/reference/query-filter/) and [query transfers](https://docs.tigerbeetle.com/reference/requests/query_transfers/): ledger/user-data filtering and timestamp pagination.
- [TigerBeetle account reference](https://docs.tigerbeetle.com/reference/account/): account flags and closure.
- [PostgreSQL 18 explicit locking](https://www.postgresql.org/docs/18/explicit-locking.html): lock modes, ordering, and deadlocks.
- [PostgreSQL 18 resource settings](https://www.postgresql.org/docs/18/runtime-config-resource.html): memory settings and their multiplicative costs.
- [Docker Compose environment handling](https://docs.docker.com/compose/how-tos/environment-variables/variable-interpolation/): variable lookup and precedence; test the exact deployment commands.
- [Go runtime settings](https://go.dev/src/runtime/extern.go): soft memory limits and native-memory exclusions.
- [Go PGO](https://go.dev/doc/pgo): representative profiling before compiler optimisation.

The next release action is **final-image verification on the target VM**, followed by measured M8 experiments. No caching or batching experiment should hide a failing contract test.

## 20. Time-boxed payment optimisation — 5 December 2026

Implemented the narrow payment-path changes within the requested five-minute window:

- An acknowledged prepare commit is carried into the completion worker, avoiding the redundant journal-confirmation SELECT. Ambiguous commits and startup recovery still confirm the durable journal before ledger execution.
- Newly prepared payments use a first-submission ledger path without LookupTransfers. Only a payment known to be new in this process qualifies. After any uncertain result, retries use original-ID lookup and reconciliation; startup recovery always uses that path. Provisioning keeps its existing ledger reconciliation.
- Payment completion uses one autocommit UPDATE instead of BEGIN/UPDATE/COMMIT. Durable acknowledgement is retained. Society and wallet provisioning still update lifecycle and operation outcome in one explicit transaction.
- Wallet references are inserted in one statement, saving a round trip for two-wallet payments while preserving the preparation transaction and eligibility locks.
- A focused test proves the first submission performs no lookup and a lost reply reconciles without creating a duplicate transfer.

This removes three PostgreSQL command round trips and one TigerBeetle lookup from a normal root payment; two-wallet payments also save one reference-insert round trip. It does not remove either durable financial journal phase, change bank audits, alter archive rules, add a batch timer, or change runtime tuning settings. No latency improvement percentage is claimed without a controlled comparison.

Verification: `go test ./...`, focused `go test -race ./internal/ledger ./internal/app`, `go vet ./...`, mandatory Docker build, live contract/overdraft/archive tests, the 8,200-transfer history test, and full container recreation with prepared/already-executed payment recovery all passed. The longer dependency-outage suite was not rerun in this five-minute window; the new lost-reply test and restart/recovery test cover the changed submission/reconciliation boundary. History caching, more complex SQL restructuring, custom batching, and further memory/pool tuning were deliberately excluded from this time box.

Post-change five-second local payment smoke: 2,539 successful requests, zero errors, 505.7 requests/sec; p50 27.969 ms, p95 47.888 ms, p99 102.362 ms (16 clients, 32 wallet pairs, four societies, one-second warm-up). This is not a controlled before/after comparison: the current committed deployment/build configuration also differs from the earlier baseline. No improvement percentage or Azure latency guarantee is claimed. Changes and verification finished within the five-minute budget and remain uncommitted.

## 21. Eight-minute history optimisation — 5 December 2026

Implemented a bounded, society-checked cache of immutable history metadata. TigerBeetle remains authoritative for which transfers exist and for the snapshot boundary; only decoding/retrieval of already validated operation descriptions is avoided on hits. Cache misses retain the existing parameterised SQL lookup and full event matching. Cache entries are fixed-size values with at most two transfer descriptions, so callers cannot mutate shared slices and entry size cannot grow with user input. FIFO eviction bounds the entry count. The default capacity is 10,000 (`MM_HISTORY_CACHE_ENTRIES`); zero disables it. Cache statistics are available in private diagnostics.

Added an independent history concurrency limit, default two (`MM_HISTORY_MAX_INFLIGHT`). Excess calls return ResourceExhausted before consuming public admission capacity, rather than queuing behind expensive reads and starving payments. Responses are never truncated. UUID tie-breaking during history sorting now compares raw bytes rather than allocating UUID strings.

Focused tests cover bounded eviction, disabled caching, cross-society cache misses, value ownership, concurrent cache access, and payment admission while history is full. A live test warms the cache, adds a new bridge payment, verifies that it appears with its original logical ID/endpoints, checks archived-account history, and checks another society remains empty.

Pre-change local baseline: two history workers, two accounts with 1,001 transfers each, one-second warm-up and five seconds measured: 303 successful requests (60.3/sec), p50 30.571 ms, p95 43.663 ms, p99 58.219 ms, zero errors. This new baseline uses the current deployment configuration and two workers to avoid conflating cache benefit with the new admission limit.

Post-change matching local history run: 957 successful requests (191.1/sec), p50 9.896 ms, p95 14.247 ms, p99 17.992 ms, zero errors. Observed successful throughput was about 3.2 times the immediate pre-change run, and p95 was about 67% lower. Both runs used two workers, the same history size, the same configuration and warm-up/duration, and zero overload rejections. They created separate equivalent synthetic datasets; this is one short local before/after comparison, not sustained target-VM capacity evidence.

Verification passed: full Go suite, focused cache/runtime/ledger race tests, go vet, mandatory Docker build, live contract and concurrent-overdraft checks, complete 8,200-transfer history, archive race, cache visibility/isolation checks, and full container recreation with exact recovery. New configurable defaults are operational starting points, not Azure-optimal claims. No schema migration, bank validation change, durability relaxation, or application batching was introduced.

Final checks also passed on the new image: real TigerBeetle and PostgreSQL outages, SIGKILL with 64 pending payments, exact recovery without duplication, restored readiness, and the retained-log privacy scan. Work finished within the eight-minute limit. All changes from this history optimisation are left uncommitted for the user; the previous payment optimisation is already in commit 4295f70.

## 22. Comparison after teammate pull — 5 December 2026

Compared committed main `6997357` against that commit plus the uncommitted history changes. Committed main was built from a temporary git archive; the working tree was never checked out/reset. Both used identical pulled Compose settings, including banking pool 8 and banking admission 128. Database volumes were shared sequentially, with fresh equivalent synthetic fixtures for each case. Each first-pass case used one-second warm-up and five seconds measured. These are short local closed-loop tests, not Azure-capacity guarantees.

| Workload / callers | Main success/sec | Improved success/sec | Main p95 ms | Improved p95 ms | Main errors | Improved errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| history / 2 | 57.8 | 184.0 | 50.467 | 15.046 | 0 | 0 |
| payment / 16 | 606.4 | 599.3 | 33.801 | 33.960 | 0 | 0 |
| bridge / 16 | 563.1 | 581.0 | 35.414 | 35.117 | 0 | 0 |
| bank / 16 | 847.6 | 856.9 | 24.355 | 24.972 | 0 | 0 |
| bank / 64 | 963.1 | 932.9 | 73.145 | 83.192 | 0 | 0 |
| mixed / 16 | 892.0 | 703.3 | 34.209 | 45.654 | 0 | 0 |
| history / 16 | 131.4 | 148.4 | 158.978 | 24.380 | 0 | 40324 |

**Important:** the default history admission limit of two rejected 40,324 requests at 16 callers. The history throughput at two callers improved without rejections, but successful-only latency does not describe the overload experience. The two-call limit is an explicit tradeoff, not an unqualified performance win. A temporary 16-call limit was evaluated separately, with results below. Main and improved both had zero banking errors at 16 and 64 callers with the teammate settings.

Raw first-pass results: `/tmp/stormnight-main-comparison.jsonl`. The mixed-case first-pass difference needs repeat measurement; no conclusion of a general payment/banking regression or improvement is drawn from one five-second sample.

### Follow-up: history admission and mixed-run variability

| Variant / workload | Successful/sec | p95 ms | p99 ms | Errors |
| --- | ---: | ---: | ---: | ---: |
| improved-history-limit16 / history | 323.7 | 73.151 | 104.882 | 0 |
| improved-repeat / mixed | 838.1 | 36.282 | 51.106 | 0 |
| main-repeat / mixed | 708.0 | 40.522 | 129.113 | 0 |

The temporary history limit of 16 served all requests at 16 callers and retained the cache speedup: 323.7 successful requests/sec, versus 131.4 on committed main. The follow-up history run used two seconds of warm-up rather than one, and five seconds measured. This is a promising tested setting for that workload, not proof of optimality on Azure or under simultaneous payment/history pressure. Calls above the configured history limit can still be rejected.

Mixed runs reversed their ordering: the first pass was main 892.0 vs improved 703.3 requests/sec, while the ten-second repeat was main 708.0 vs improved 838.1. That variability does not support a general regression or gain claim for the mixed workload, which contains no history requests. The clear repeatable improvement is warm history metadata reuse.

Recommendation from this check: retain immutable history caching and consider setting `MM_HISTORY_MAX_INFLIGHT: "16"` in Compose when the harness issues concurrent history calls. The current default of two is intentionally restrictive and caused heavy rejection at 16 callers. No source/configuration change was made by this benchmark task; the test stack was restored to the improved image with repository defaults (history limit two, teammate banking pool/admission 8/128). History changes remain uncommitted, including the new cache files. Both compared versions already contain payment optimisation commit 4295f70.

Raw follow-up results: `/tmp/stormnight-main-comparison-followup.jsonl`. No commits or pushes were performed.
