# Live experience owner candidate

This package implements the live `ExperienceService` policy/trial owner in native Go. It is a review candidate, **not** a claim that the robot migration or runtime integration is complete.

## Implemented responsibilities

- Exact feedback roots, duplicate conflicts, explicit withdrawal/counterexample checks, source/snapshot qualification, candidate proposals and mechanical validation.
- Policy CAS/review, active/expired support handling, hints, snapshot validation, observed-use storage, source revocation and deletion.
- Persistent trial start/collect/promote/suspend/expire/erase, independence gates and immutable evidence bindings. Authority intent precedes each dependent mutation; default trial writes raise minimum reader 9. `BeforeTrialWrite` is an explicitly trusted source-equivalent override, not the production default.
- `NativePorts` reads real persisted settings/scenes/recall state and source identity/edit proof through the supplied `WriteSession`. The required live-preview callback must be composed with the actual runtime cache, never a model/tool/history result. There is no permissive preview fallback.
- `RuntimeRecallPreparation` joins existing ingress recall ownership. Offline replay remains the existing `recoverydomains` owner and does not become a live fallback.
- Domain/feedback helpers, fixed action rendering, native observed-operation eligibility and all 16 fixed mechanical holdouts are included.

All dependent proof/config reads and SQL writes use one root owned writer. Nested service calls use savepoints; callbacks cannot retain the session after return. Ordinary caught SQL errors stay recoverable; native transaction loss poisons the root. The internal `fault` unwind converts only package-owned synchronous failures to errors before transaction completion and does not swallow arbitrary panics.

Source product bounds (20 outcomes, 40 policy page, first 200/201 stored policies, 3 hints, 20 target uses, two positive reports and 4096 trial tombstones) are retained. No additional admission/resource caps were added.

## Native administration read path

The list route publishes a verified WAL snapshot without checking out the main
writer. It filters by effective status: a due trial is expired and an active
policy without current support (or past expiry) is suspended. While those
updates are pending, the response still carries the **stored** policy and trial
versions. A concurrent committed transition may make an admin action conflict,
as with other concurrent reviews.

Only successfully published lists hand discovered transitions to the application
lifecycle worker. It rechecks scene, settings, expiry and support in the
existing recovery writer, and stops with the application. A restart before the
transition commits leaves the stored records unchanged; the next list can
rediscover them. No idle polling or main-database scan is needed, and the
existing runtime admission and recovery paths are unchanged.

## Required production composition and remaining work

1. Provide `topiccollation.Collator.Compare` using the deployment's actual resolved source locale. `Compare` is required; no lexical or host-locale fallback exists. Legacy unknown JSON properties participate in qualification with this comparator.
2. Bind `NativePorts` live-preview to the authoritative runtime snapshot. Existing `botruntime.Runtime.Snapshot` performs display authority projection and must not be called from an owned writer in a way that re-enters authority. A scoped runtime preview bridge still needs implementation and race tests.
3. Port `src/memory/experience/runtime-hints.ts`: `LearningPaused`, `Received`, `PlannerContext`, `Outcomes`, `DeliverOutcomes`, `Propose`, `DeliveredTool`, `Sent`. This must retain per-turn learning epochs, source-exposure identity/deep-equality receipts, semantic-read ordering, observed applied operations, deferred exposure and ACK-only target association. ACK must not infer conclusion-first ordering.
4. Compose those methods into `botruntime.Extension` (`Received`, planner contribution, tool `Delivered`), `TurnContext.AddDependency` / scoped validation / deferred memory exposure, and transport sent events. Scope validators must use the active read/write authority rather than opening another transaction during send validation.
5. Wire native experience admin HTTP handlers, startup/shutdown owner composition, learning-pause epochs, and composite recall preparations without replacing other domain callbacks. No endpoint or engine composition was changed in this patch.
6. The final owner candidate passed native-ICU race tests and vet with REQUIRE_ICU=1, including the actual source-reference matrix and close/reopen tests. Complete integrated CI and caller-graph acceptance remain separate. Full runtime composition and source-free robot acceptance remain unclaimed.
7. Feedback NFKC currently uses the repository's existing `golang.org/x/text` normalization. The source-pinned selected feedback corpus is covered, but exhaustive Node Unicode-17 normalization equivalence is not established.

`RecoverState` / `RecoverDelete` are deliberately not exposed by the live service: existing `recoverydomains.Owner` / `Trials` exclusively perform maintenance-gated replay and qualification. New service code never synthesizes evidence on restart.

## Evidence and validation status

- `testdata/domain-oracle.json`: generated by actual pinned Node v24.22.1 TS modules, 3 policy/receipt fixtures, 9 validation mutations, 12 feedback cases, 16 fixed behavior holdouts; source SHA-256 provenance included.
- `testdata/service-oracle.json`: actual live TS service traces for preference and operation-trial paths: duplicate feedback, list/admin/hints, use recording, two reports/promotion, version errors, negative feedback, source revoke and repeat admission, plus trial mutation events.
- `integration_test.go`: independent sibling main/authority disk directories validated through `recovery.AuthorityPath`; real persisted NativePorts SQL; one-connection ownership probe; source registration/edit/account mismatch; restart without live preview; caught ordinary SQL; lost native transaction; durable intent with rolled-back ACK; trial/positive erase. These tests require the pinned native ICU build and explicitly skip if unavailable, never replace its comparator.
- `domain_test.go`: actual source differential corpus, lossless UTF-16 codecs, unknown-property retention and authority-negative cases.

Node generators and Node syntax checks succeeded. All added Go files are gofmt clean. The final owner candidate passed actual native-ICU race tests and vet with REQUIRE_ICU=1 and no skips. Earlier failed candidates were corrected before this acceptance; the 112-case actual-service reference matrix distinguishes missing, null and every JSON value class without manufacturing authority. The service oracle currently uses source resolved locale `en-US`; integration tests instantiate the actual native comparator for that locale.

Regenerate the live source trace with:

    node --experimental-transform-types backend/internal/experienceservice/testdata/service-oracle.mjs /absolute/path/to/pinned/source

Run focused native tests only after the resource window is granted, with the repository's pinned ICU environment and tags (including `sqlite_fts5`), `GOMAXPROCS=1`, and `-p=1`.

## Patch dependencies

All files are new. The only modification outside this package is the new fixed-schema capability file `internal/recovery/session_experience_schema.go`. Dependencies are the existing `recovery.WriteSession` (including `WithSavepoint`, `CheckBinding`, `RequireReader`, `AppendIntent`), `sourceevents.BorrowReadScope`, `jsjson`, `jsdate`, `topiccollation`, `botruntime` recall types and existing x/text module. No module/lockfile, existing parent code, live database, or publication was changed.

## Independent-review revision (v2)

The original frozen v1 patch and checksum manifest remain alongside this overlay.

- Source event reference numbers are checked for finiteness, integer value, safe-number range, positive revision and nonnegative epoch before any integer conversion. Invalid values cannot become a valid head through truncation.
- Nested policy references retain complete unknown properties and original key order. Duplicate roots compare their complete serialized policy references, while id/version matching retains the source's field-wise behavior.
- Nested source/target event references retain unknown properties for historical storage and recovery qualification. Registered snapshot qualification parses the complete retained object with the strict source-event schema; unknown keys cannot disappear into an authorized typed ref.
- Trial identifier lengths use lossless UTF-16 code-unit counts, including isolated surrogates.
- `REQUIRE_ICU=1` turns unavailable pinned ICU into a hard test failure. Native acceptance must set it, rather than accept skipped integration tests.
- The restart test actually closes and reopens both main database and recovery authority before reconstructing the service.
- `reference-oracle.json` exercises the real TS SourceEventStore eligibility parser, TrialReceiptSchema identifier boundaries, nested qualification material and duplicate-root behavior. Service traces now cover six preference/person/plan scenarios, explicit withdrawals, property-order-sensitive proposals and expiration.

All new Go tests remain unexecuted until an approved build window. These fixes are source/fixture-supported changes, not a claim that compilation or integration acceptance has passed.

## Historical-reference boundary correction (v3)

Historical Source/Target DTO decoding now retains malformed reference objects without converting their numeric fields to typed authority. A non-authoritative invalid presence marker accompanies the untouched raw object. Non-snapshot feedback therefore preserves source-allowed fractional/unsafe ref material in storage and qualification. Only registered snapshot proof parses the complete raw object and obtains a strictly validated `sourceevents.Ref` for `Current`.

The actual live TS service oracle now includes eight registered-source cases: fractional revision, fractional epoch, unsafe revision and unknown nested properties, each through non-snapshot preference feedback (accepted and retained) and operation-trial snapshot feedback (rejected with zero stored outcomes). Native tests compare acceptance, stored material, recovery qualification and decoding round-trips. No new Go test execution is claimed.

## Native compile checkpoint (v4)

Added the missing jsjson import used by the scoped raw-reference parameter. Native single-package compile-only completed with exit 0 using pinned Go, restored ICU, `sqlite_fts5,humanengine_icu`, `GOMAXPROCS=1`, `-p=1`, and `REQUIRE_ICU=1`. This checkpoint does not claim tests executed: command used `-run '^$'`. Terminal log and exit status are retained in the overlay's `validation-v4` directory. Earlier v1/v2/v3 patch evidence remains unchanged.

The v4 actual native single-package suite subsequently ran with `REQUIRE_ICU=1` and finished **exit 0**, with no skipped tests. The first execution exposed a production Outcome field-order mismatch (`sceneId` belongs before `rootId`/`rootFamily`); the declaration now matches source insertion order. The existing historical assertion already compared Outcome to Outcome, but its diagnostic printed the outer wrapper; that diagnostic now displays the same layer. No assertion was weakened. The failed first-run log is preserved as `validation-v4/focused-first.log`; final passing evidence is `validation-v4/focused.log` and `focused.exit`. Race tests, wider suites, runtime wiring and complete robot acceptance remain unclaimed.

## Complete raw-reference presence correction (v5)

Raw reference material now has an explicit presence wrapper with an arbitrary lossless JSON value, separate from the optional typed `sourceevents.Ref`. Missing is distinct from explicit null, false, zero, empty string and every other JSON value. DTO decoding preserves all such material and only populates typed authority when strict parsing succeeds; no invalid presence marker or numeric coercion is used. Historical serialization and qualification retain the raw value exactly. An unregistered snapshot accepts only absent material; a registered snapshot applies the source's truthiness check and then parses the complete raw value before using the typed authority.

`presence-oracle.json` is generated by actual Node v24.22.1 ExperienceService, not only a schema parser. Its 112 cases cover source and target, registered and unregistered, snapshot and non-snapshot, each across missing/null/false/true/zero/number/empty string/string/empty array/array/empty object/valid object/fractional object/extra-property object. Native tests compare admission, exact source error branch where applicable, presence and retained values, stored count, serialized outcomes, qualification hashes and persisted decode round-trips. Feedback adapter truthiness also uses the raw value rather than treating nil typed authority as absence.

The v4 native test results do not validate this v5 delta. v5 has source-oracle and static-format evidence only until the separately granted native test run completes. No runtime/read-scope bridge changes are included here.
