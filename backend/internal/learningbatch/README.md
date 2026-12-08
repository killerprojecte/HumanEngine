# Native source-learning batch

Each normal batch remains scoped to a scene and uses the configured learning
model for source-only candidate extraction. Extraction runs once and never
receives existing memory or grants revision authority.

When eligible work exists, one optional second request handles independent jobs
together: an omitted explicit correction/confirmation, neutral repair of a
candidate with unsupported pronouns, or comparison of an eligible correction
against current scene targets. None of these jobs is required to persist the
already-valid extraction results. Ordinary new statements do not start a
supplemental request simply because similar memories exist. Existing embedding
search remains available for candidates whose sources signal a correction, but
does not run speculatively before extraction on chatter or invalid candidates.

A supplemental request uses a maintenance budget priority and no ordinary
learning starvation deadline, provider retry, or model-route fallback. It
keeps the same per-batch accounting identity, uses the existing learning route,
and never blocks foreground on its result. Shared capacity may still affect
foreground tail latency; a runner cannot establish production capacity by
itself. The base learning coordinator's scheduling and retry policy are
unchanged. Explicit public technical promotion remains a separate, opt-in
post-write verification protocol.

The model may only repair the content of the exact offered candidate, review
an omission against its offered original messages, or select a current
reconciliation target explicitly admitted for the specific unmodified
candidate. Repairs and review output cannot expand the reconciliation
authority of the same response. The existing eight-candidate policy and 4000
UTF-16 search slice remain. The assertion writer still validates source
authority, chronology/scope and source dependencies before committing. Logs
report request/job counts without evidence text.

The source wrapper writes habits and memories through the real domain owners;
the learningowner package supplies concrete read/review/index adapters. Actual
transport and SQLite tests cover the three kinds of work in one response,
skipping unnecessary requests, rejecting cross-job evidence, and preserving
valid extraction when optional model work fails.
