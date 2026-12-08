# Memory: learning and recall

HumanEngine uses one source-backed memory system. A remembered preference,
event detail, correction, or nickname is a claim in the same system. Vectors
help find evidence; they do not establish identity or decide truth.

## Learning and correction

- Clearly standalone noise and rapidly repeated identical messages from the
  same author skip learning admission without changing retained chat history.
  Short replies with citations, mentions, or useful structure are preserved;
  unlinked ambiguous confirmations can supply context, but cannot become a
  durable assertion on their own. The learning queue links to admission logs.
- A direct, durable self-statement with a named value can be saved by the
  existing source-backed writer before generation. A correction may replace a
  uniquely grounded version locally only when it quotes the same speaker,
  concerns the same named property, and passes a version/source check at
  mutation. Unclear, future-effective, or third-party interpretations remain
  in the single ordinary extraction of the remaining batch.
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

On a group reply, the Planner can use topical matches from the latest targeted
human turn and directly linked supporting quote. A history phrase such as
"last time" is not required. If lexical evidence is weak or absent, a concrete
question or grounded quote may use one indexed lookup. A learned assertion with
no overlapping words can qualify only as a strong, separated semantic match;
close competitors are withheld. A lookup cannot turn similar text into proof
that two events are the same, and does not add a generation request.

Selected evidence fits after the stable conversation prefix and uses the same
checked version and source delivery contract as a tool result. Simulation,
disabled personalization, unrelated scopes and inactive assertions are not
automatically exposed. Search has a short foreground time budget. No new
retention or vector system is required; keep the current store authoritative.

Local learning is conservative by design. Not all ordinary chat can be
converted to accurate facts by syntax; unresolved text still uses the
configured learning model. Topic segmentation and integration across multiple
unspoken events are not proven by the first replay. Do not present this as a
zero-model system or as a measured cost or accuracy improvement.

## Verification

Keep test payloads synthetic. Count model starts and physical send receipts
separately from index/query embeddings, and verify a real source is retained
or revoked at the actual entry point. A fixture that supplies the correct
record to the reply model measures use, not whether a real model would learn
or retrieve it. Test overlapping or repeated events, suggestion versus
confirmation, paraphrased recall, and same-topic history separately when
expanding the initial trigger set.
