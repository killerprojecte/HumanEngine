# Replyer delivery

The Replyer should prefer the planned `messages.send` tool. It can put
multiple messages in one call's `segments`, or supply multiple calls with
distinct operation IDs in the same response. OpenAI Responses requests for the
core send tool keep a strict parameter schema, allow parallel calls, and use
automatic tool selection so plain text is possible.

Calls from one core Replyer response are collected before dispatch. All inputs
and references are checked before the first send; messages are dispatched in
response order, not through simultaneous platform requests. Delivery still
honors the same eligibility, grounding, typing-delay and receipt rules. There
is no extra Replyer request merely to acknowledge successful sends. An unknown
platform result stops the batch and is not retried.

Only a Replyer turn with no tool calls can use plain text as final delivery.
Each nonblank logical line becomes one unquoted message, in order. LF, CRLF and
CR are accepted, blank lines are skipped, and text alongside or after any tool
call is ignored for fallback delivery. This applies to the core send path, not
arbitrary extension tools or Planner actions. The per-response ceiling is 64
messages; an oversized batch is rejected before dispatch rather than truncated.
