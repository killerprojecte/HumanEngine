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
