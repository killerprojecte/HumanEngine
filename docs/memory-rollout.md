# Memory: first implementation slice

HumanEngine uses one source-backed memory system. A remembered preference,
event detail, correction, or nickname is a claim in the same system. Vectors
help find evidence; they do not establish identity or decide truth.

## Learning and correction

- The existing scene-scoped learning coordinator still groups incoming messages.
  The initial extraction is unchanged in purpose: propose claims with real
  source references and keep casual messages from becoming permanent facts.
- When there is enough evidence for discretionary judgment, the runner sends
  one supplemental request for all eligible omitted-source, neutral-language
  repair, and reconciliation jobs in that batch. Each job keeps its own source
  window. A model can propose several results in the same response, but cannot
  grant itself new source or correction authority.
- Existing assertions and their version, source, scope and deletion checks
  remain authoritative. A future effective date is not the date a fact was
  learned. Do not add a second ledger or automatically replace a fact because
  its embedding is similar to a new statement.
- Reconciliation searches after it has an eligible candidate, not before
  extraction. The regular extraction route and its fairness are unchanged.
  Supplemental judgment does not inherit that route's retry/overdue behavior;
  this is an admission rule, not a promise of zero shared-provider impact.

## Automatic recall in replies

When an addressed group turn has a lookback cue, try the existing local ranking
with the target text and any directly linked supporting quote. If nothing
qualifies, the existing hybrid retrieval path can use one query embedding when
its index is available. This lookup has a short foreground time budget. There
is no extra generation request just to look up memories. The evidence is
packed after the stable conversation prefix, and the Planner can select it for
the reply using the same checked memory evidence contract as a tool result.
Simulation, disabled personalization, unrelated scopes and inactive assertions
do not enter this automatic path.

The first trigger set is intentionally narrow. Broad semantic discovery from
unprompted cues, an independent episode index, learned event segmentation and
a non-generative general correction classifier are not part of this slice.
The MVP still calls the configured learning model for ordinary extraction.
Do not present it as a zero-model learning system or as a measured cost or
accuracy improvement.

## Verification

Keep test payloads synthetic. Count model starts and physical send receipts
separately from index/query embeddings, and verify a real source is retained
or revoked at the actual entry point. A fixture that supplies the correct
record to the reply model measures use, not whether a real model would learn
or retrieve it. Test overlapping or repeated events, suggestion versus
confirmation, paraphrased recall, and same-topic history separately when
expanding the initial trigger set.
