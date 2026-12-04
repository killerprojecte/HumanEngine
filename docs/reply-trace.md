# Look up a sent reply's decision trace

The Go backend records accepted model decisions and delivery for confirmed real-chat replies.
In Chat, use **Trace** next to a message in a real conversation. The lookup uses
the transcript’s exact message and scene keys. For an API lookup, use the
**HumanEngine message ID** together with its **HumanEngine scene ID**. With
OneBot, use the complete scene-scoped message key, not a raw QQ numeric ID:

```sh
curl -fsS -G "$HUMANENGINE_URL/api/reply-trace" \
  -H "Authorization: Bearer $HUMANENGINE_ADMIN_TOKEN" \
  --data-urlencode "sceneId=$SCENE_ID" \
  --data-urlencode "messageId=$PLATFORM_MESSAGE_ID"
```

The result ties that message to its turn ID, participation/Planner/Replyer model
steps, elapsed time, allowed tools, observed Planner tool outcomes and result
counts, the plan's selected target/context IDs and delivery choice, and the
turn's final status with confirmed delivery IDs. Split replies can be looked up
by any confirmed segment. Failed or unconfirmed IDs and simulations do not
create lookup entries. A failure after one segment was confirmed does not
remove that segment's trace. In the runtime logs, the same turn ID identifies
the other events for this turn.

The `participation` object shows the accepted participation action and its
model-produced reason code. The `plan` object shows the accepted strategy,
constraints, expression goals and claims with their cited evidence IDs, before
context is packed for Replyer. An evidence ID is not proof of a claim, and some
evidence may not have reached Replyer after applying the context budget. Older
traces may lack these fields. No extra model call is made to explain a reply.

Lookup visibility expires 24 hours after the confirmed send. The SQLite rows
survive a normal restart. Expired rows are pruned at startup and as new traces
are written; an idle process may still have expired, non-queryable rows until
the next write. The endpoint returns 404 for expired, missing, or wrong-scene
IDs. A failed trace write is logged and never retries or reverses the actual
chat send. A crash before turn finalization can leave a sent message without a
trace.

Trace capture does not copy prompts, Replyer outputs, tool inputs or outputs,
provider credentials, transport errors, or private reasoning blocks. Accepted
Planner text can nevertheless describe details from the conversation: treat
it as administrative diagnostic data, not a public log. This
API is unavailable in the legacy TypeScript runtime.
