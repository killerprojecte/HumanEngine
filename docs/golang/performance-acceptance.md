# Native performance acceptance

Use a clean checkout and record the commit, SQLite/Go/ICU versions, CPU and memory limits, whether the cache is cold, and the number of samples. Use synthetic data, a local scripted provider, and no real credentials. Do not compare a SQL microbenchmark to an HTTP request or an elapsed wall time to total time spent waiting across concurrent goroutines.

## Repeatable scale probe

Prepare the pinned native ICU build and bundled WASM using the backend Makefile. Run from the `backend` directory with the same environment as the native integration tests:

```sh
HE_SCALE_ROWS=100000 HE_SCALE_HOT_ROWS=50000 HE_SCALE_ROUNDS=20 \
HE_SCALE_EIGHT_READERS=1 HE_SCALE_PAGED_PROFILE=1 \
go test -tags 'humanengine_icu sqlite_fts5 bundled_wasm' ./internal/app \
  -run '^(TestMemoryScaleProbe|TestInstalledApplicationBackgroundLearningForegroundProgress|TestPagedPeopleProfileMatchesLegacyOrderAndCoverage)$' -count=1 -v
```

The scale probe walks real HTTP routes with a fixed hot scope, ordinary writer traffic in a separate scope, and a deliberately occupied write connection. The installed-ingress fixture also commits same-scene learning with a local model stub. Neither fixture represents one million verified proof edges. For a release gate, additionally run one million assertion rows with 50,000 in the hot scope, a separate densely verified/multi-parent fixture, an aged recovery ledger, and eight concurrent reads with learning and index rebuild. Run enough repetitions for meaningful p95/p99; report error and timeout counts alongside latency. Keep a separate full-profile test: callers that omit page parameters still request the full body.

## Correctness invariants

- Never publish an optimistic result after a scope change, an unacknowledged recovery intent, a revoked proof, an epoch change, or a restored/foreign authority. Retrying pure preparation is not retrying output or mutation.
- Held-writer, cancellation, idle stream, last-writer shutdown, reconnect, and rollback tests must observe physical drain and not just a returned error. An observation/diagnostic failure must not produce a duplicate tool call, message, or charge.
- Test startup and first read after a real committed recovery event on both short and 100,000-entry valid ledgers. Inspect WAL checkpoint progress during and after an off-fence read.
- Compare local browser history prepend, scroll anchors, keyboard access, image loading/release, heap, and long tasks at desktop and mobile widths. Never add a history retention limit just to reduce live DOM size.
- Run the repository Check and Container workflows for the exact candidate, including Go upgrade and Node rollback. Verify unchanged proof visibility, budget reservations, day/DST grouping, and exact accounting after replay.

## Scale observations (2026-12-12)

These are local native application measurements, not production host measurements or a guarantee for arbitrary histories. The fixture used 20 waves, up to eight simultaneous authenticated HTTP requests per wave, ordinary same-instance writes in a second scope, local-only dependencies, and 50,000 hot-scope rows. The million-row process was restricted to two logical CPU cores with a 3 GiB Go soft heap limit.

| Endpoint | 100,000 rows, active writer p95 | 1,000,000 rows, active writer p95 / p99 |
| --- | ---: | ---: |
| Episodes | 121 ms | 139 / 283 ms |
| Working set | 143 ms | 137 / 416 ms |
| People directory | 78 ms | 93 / 103 ms |
| People profile, first 20 records | 55 ms | 87 / 87 ms |
| Semantics | 28 ms | 41 / 59 ms |
| Relations | 35 ms | 48 / 59 ms |
| Experience | 59 ms | 79 / 84 ms |

All phases in both ordinary scale runs returned valid, expected data. The old unpaged profile remains supported but is not comparable to the new 20-record read. The full installed learning fixture exercised actual local ingress and source attribution with a stub generation backend; it is a separate test, not part of these writer p95s.

Proof-heavy qualification is a separate release gate. Set `HE_SCALE_PROOF_ROWS` (no more than `HE_SCALE_HOT_ROWS`) to replace an explicit number of hot rows with verified leaves, each with two writer-created, immutable version-bound parent roots. The child evidence uses deterministic synthetic legacy sources and a selected profile must expose eligible learned records; this does not replace source registration, edit and recall tests. For example:

```sh
HE_SCALE_ROWS=10000 HE_SCALE_HOT_ROWS=5000 HE_SCALE_PROOF_ROWS=1000 \
HE_SCALE_ROUNDS=20 HE_SCALE_EIGHT_READERS=1 HE_SCALE_PAGED_PROFILE=1 \
go test -tags 'humanengine_icu sqlite_fts5 bundled_wasm' ./internal/app \
  -run '^TestMemoryScaleProbe$' -count=1 -v
```

The initial proof-heavy probe had no read failures at 1,000 two-parent leaves, but the people directory took about 1.10 s with the writer intentionally occupied and up to 2.18 s with active writers. Do not infer the proof-heavy result from the ordinary scale table. Report extra qualification and lock hold separately, then run the dense fixture with actual source events, parent changes, concurrent learning and rebuild before promotion.

With request-local proof, tombstone and source lookups batched and administrative legacy import scoped to selected records, the 20-wave 1,000-leaf mixed run again returned no read failures. Its p95 was 252 ms for the people directory, 140 ms for the first profile page, 274 ms for episodes, and 273 ms for the working set. In the serial phase, the cold-inclusive maximum for episodes was 120 ms, down from 1.10 s in a separate run of the same fixture before scoping legacy import. These results are below the original multi-second stalls but do not satisfy the 200 ms mixed gate.

A two-wave diagnostic with 1,000,000 total records and 50,000 verified leaves in the hot scope also returned no read failures. The maximum active-writer observations were 7.04 s for people, 1.93 s for working set and 1.49 s for episodes. Two waves are not enough to report a p95. That diagnostic reused 100 deterministic legacy source IDs across leaves; the probe now assigns a distinct source ID per leaf to avoid optimistic reuse. Repeat with distinct and registered sources before using the result as a release gate. No merge should be based on that diagnostic.

## Dense proof bottleneck and next release work

The directory computes exact totals by traversing current proof eligibility for every evidence-bearing candidate. Bulk lookups and per-transaction input caches reduce database round trips, but do not remove that linear CPU work. The recovery fence can repeat pure projection when the main database changes, even for an unrelated scene. Moving the first pass off the authority lock is not sufficient when the second pass must repeat thousands of proofs.

The next structural optimization should be an exact dependency-backed directory projection, or narrower per-request witness reuse as an intermediate step:

1. Record scoped candidate membership and each proof's dependencies. Include both present and absent dependencies: source registration, edit/version and tombstone; parent scope, current state, bound revision and independent support paths; assertion status, observation/validity windows and deletion epoch. Include scene identity and shared-scope dependencies where the authority actually reads them.
2. Invalidate affected entries transactionally on all writers, not only the admin code path. Do not infer that a local acknowledgement or an unchanged assertion version makes a writer unrelated. Distinguish ordinary main writes from authority changes, and retain ABA, rollback, foreign-write and unfinished-intent rejection.
3. Recompute only changed proof branches from a pinned read snapshot. Incrementally update exact per-person counts and newest eligible sort position. Expiry can invalidate without a write; a pending or unproven entry must take the original authoritative route, not be omitted from an allegedly exact count.
4. Before publication, verify the witness against current authorized state. Never reuse a previous reply body or an authorization verdict from another snapshot. If a witness is incomplete, use the authoritative path; do not hide slow or failed reads behind an empty successful response.
5. Test initial build and restart, backfill, high-frequency unrelated and related writes, all six admin reads, actual registered sources edited/recalled while the projection is in flight, group reassignment, alternative proof branches, hard time boundaries, index rebuild and existing migration/rollback contracts. Measure how long writers wait and count unavailable responses, in addition to read latency.

Additional validation remains for idle process CPU and constrained-host/browser resource behavior. The native per-slice tests are not, by themselves, a full production workload replay.

### Registered evidence, parent fanout and transient authority reads

Use `HE_SCALE_REGISTERED_SOURCES=1` with `HE_SCALE_PROOF_ROWS` to register the sources through the real local ingress store before the measured workload, and attach the exact event refs to the synthetic leaves. The probe checks every person identity and count against the full seeded scope. To vary ancestry independently of source diversity, set `HE_SCALE_PROOF_PARENT_COUNT=65` (or 256); leaves still bind two revisions, selected from that many distinct roots. Check the 2-root control as well. The test does not contact a model provider.

A native 20-wave registered-source run, with 100,000 total records, 5,000 hot rows and 1,000 verified leaves, exposed two separate issues:

- With active authorized writes the directory's p95/p99 were 1,368/1,441 ms on the initial branch. Batching current source-head, matching revision and tombstone input in its pinned WAL snapshot reduced an intermediate candidate to 439/477 ms. The proof still passed full current-version, deletion and scope checks. Episodes and working set p95 in that candidate were 438 and 431 ms; do not use the directory improvement as evidence that all routes are faster.
- During a deterministic legitimate local writer's acknowledgement gap, episodes, working set and their current-plan pre-read could return 503 before qualification started. The source of truth is still the recovery authority. Waiting for the already-recognized local intent in the pre-read, then opening a fresh verified view, allowed a single normal response in targeted tests. Unknown authority, rolled-back acknowledgements, foreign gaps and a callback or sink that has already started must never be retried.

The raw parent/revision memo originally cleared all 64 entries on overflow. Native pinned reads of 1,024 dual-parent leaves with 65 cyclic keys did 2,048 raw record reads and 2,048 raw revision reads. Keeping bounded eviction slots without storing proof decisions reduced both counts to 228 in that harness. The 256-key case remains costly; this removes the 65-key cliff, not the need for a true incremental proof projection.

### High-cardinality presentation reads

Proof density and directory cardinality are separate. The common proof-scale
probe uses 30 people. A pinned native directory test with 8,000 distinct
people and 20 synthetic repetitions instead exercises name lookups. Batching
the exact scoped config keys reduced wall-time median/max from 232/298 ms
to 108/163 ms in that test. This is not the mixed-writer proof benchmark.
The test checks all person IDs and counts, absence/normalization of names,
an intervening name change before publication and a malformed late profile.

```sh
HE_PEOPLE_NAMES_ROWS=8000 HE_PEOPLE_NAMES_ROUNDS=20 \
go test -tags 'humanengine_icu sqlite_fts5' ./internal/memoryservice \
  -run '^TestPinnedDirectoryManyPresentations$' -count=1 -v
```
