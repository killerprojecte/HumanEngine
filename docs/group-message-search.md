# Group message search

The Go Planner can call `messages.search` for literal text in the current
real group's retained messages. It accepts `query`, an optional `userId`, and
a result `limit` (1–30, default 20). Matching is case-sensitive and works with
single Chinese characters and literal punctuation. The newest matching
non-recalled records are returned in conversation order and can be selected as
Replyer context.

This searches the existing retained message bodies, not remote history or the
long-term memory store. It does not add a write path or a text index. Empty
results do not imply that the message was never sent. Use `messages.get` for a
known message ID, `messages.around` for its neighbors, and `memory.search` for
remembered facts or preferences instead of exact wording.
