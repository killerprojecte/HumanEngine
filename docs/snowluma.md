# SnowLuma / OneBot connection

The adapter is independently implemented against OneBot's wire protocol and
SnowLuma's documented actions. No SnowLuma implementation code is vendored or
copied. The shared transport is `OneBotAdapter`; optional action names and
capability declarations are supplied by `OneBotProfile`. This release supplies
`SNOWLUMA_PROFILE` and a conservative `ONEBOT_V11_PROFILE`, not a NapCat plugin.

## Built-in plugin and compatibility

SnowLuma comes with the Go Docker image as an independent WASM package and appears
on the Plugins page without a separate installation. The legacy TypeScript image
uses the corresponding source plugin in `src/plugins/builtin/snowluma/`.
It is disabled on a fresh installation. Existing stored enable state, connection
configuration and normalized scene/message identifiers are preserved. Configure
and explicitly enable the plugin; disabled configuration saves do not connect.
Disabling immediately blocks ingress, cancels affected turns and learning, closes
connections/listeners and invalidates pending actions. Re-enabling starts a new
account handshake, never an old send queue.

## WebSocket setup

1. In the account's SnowLuma network settings, enable a **Universal forward
   WebSocket server** and **array** message format. The default documented
   address is `ws://127.0.0.1:3001/`; use your actual configured address.
2. Configure an access token in SnowLuma and enter that token in HumanEngine's
   **SnowLuma access token** password field. It is encrypted in the database and
   never returned by GET. No environment variable is required. Blank preserves
   the saved credential; the explicit delete control removes it. Never put a
   token in the URL. Use `wss:` on untrusted networks. Legacy `credentialEnv`
   remains optional for existing deployments; a database credential takes precedence.
3. Supply the exact QQ account ID. HumanEngine calls `get_login_info` before
   allowing actions and rejects an account mismatch. Events with a different
   `self_id` are discarded even on an established connection.
4. Enable the desired scenes in HumanEngine. Receiving an event does not itself
   authorize the runtime to participate or learn.

The adapter sends `Authorization: Bearer` in the upgrade request. URL credentials,
query strings, and redirects are rejected. Transport errors are fixed diagnostic
codes without token, URL, upstream wording, or message body.

## HTTP actions and event reporting

Select `transport: "http"`, use an action base URL such as
`http://127.0.0.1:3000/`, and enter the exact account ID plus the database-backed access token.
The adapter POSTs JSON to `/{action}` with `Authorization: Bearer`, validates
`get_login_info`, and checks the OneBot envelope rather than HTTP 200 alone.
There is no redirect following or automatic retry of an uncertain send.

HTTP also requires explicitly configuring:

- `eventPort`: listener port 1–65535.
- `eventToken`: HTTP event signature password field; enter the same value as
  SnowLuma's HTTP client `accessToken`. It is encrypted in the database. The
  optional legacy `eventCredentialEnv` is a fallback, not a prerequisite.
- Optional `eventHost`: `127.0.0.1` (default), `::1`, `0.0.0.0`, or `::`.
- Optional `eventPath`: `/onebot/events` by default.

Point SnowLuma's **HTTP event reporting client** (`httpClients`) at this listener.
The authenticated event channel is not a polling/history substitution. SnowLuma
signs the exact request bytes with **HMAC-SHA1** in `X-Signature: sha1=...` and
sends `X-Self-ID`; it does **not** send an inbound Bearer header. HumanEngine
checks the signature, header account and body account before accepting an event.
Use a trusted reverse proxy with HTTPS when crossing an untrusted network;
binding all interfaces intentionally exposes a network listener. The listener
has no TLS termination of its own and never returns OneBot quick actions.
Only enable after saving both credentials in the plugin page and configuring the SnowLuma
reporting destination. No token is accepted in an action URL or returned to UI.

The listener starts only after account verification, accepts only JSON POSTs to
the configured path, caps request bodies at 1 MiB and connections at 64. Action
responses are capped at 8 MiB. Disable/shutdown closes the listener and aborts
outgoing calls; a transmitted send whose result is lost is **unknown**, not
cancelled or retried. Event duplication has the same core message-ID handling
as WebSocket. Receiving offline/late events does not authorize participation.

## Public API

```ts
const adapter = new OneBotAdapter(
  {
    id: 'snowluma-main',
    accountId: '123456789',
    url: 'ws://127.0.0.1:3001/',
    credentialEnv: 'SNOWLUMA_TOKEN',
  },
  {
    onMessage(message, scene) {
      /* Route through the core. */
    },
    onRecall(event, scene) {
      /* Persist tombstone and invalidate dependencies. */
    },
    isRecalled(sceneId, messageId) {
      return store.isRecalled(sceneId, messageId)
    },
  },
)
await adapter.connect()
```

- `scene(kind, platformSceneId)` creates the stable, connection/account-scoped
  scene reference. `messageId(scene, platformId)` and `userId(platformId)` provide
  matching opaque IDs. Never construct neighboring message IDs arithmetically.
- `send(scene, segment, signal?)` sends one validated core segment, preserving
  text, mentions, and a quote. It returns `sent`, `failed`, `unknown`, or
  `cancelled`. Only a valid successful receipt supplies a normalized message ID.
- `getMessage(scene, id, signal?)` returns scoped history or an explicit reason.
- `history(scene, {limit, cursor?}, signal?)` returns a bounded older history
  window, an opaque continuation anchor when available, and honest coverage.
- `dispose()` rejects pending actions, terminates the socket, and cancels
  reconnection. There is no persisted connection/send queue.

Only the core should hold this adapter and call `send`; plugins use the core
send service. The adapter has no participation, learning, or role policy of its
own. Real chat preview is read-only at the core/API layer.

## History and recalls

The SnowLuma profile enables `get_group_msg_history` and
`get_friend_msg_history`. Both use an actual previous `message_id` with
`reverse_order: true`, whose window includes its anchor; HumanEngine removes the
repeated anchor, never increments/decrements IDs, and preserves negative IDs.
These are **SnowLuma extensions**, not promises of generic OneBot support. A
bounded result is always marked partial: an empty page cannot prove complete
historic coverage. Native by-user and arbitrary around-message lookup are not
claimed. Callers may implement bounded scans with explicit incomplete coverage.

`get_msg` and history can omit `self_id` in their response records. The established
connection is pinned to an account, while every returned record is independently
checked against the requested scene. A mismatch fails closed. History is always
`origin: history` and never emits a live message callback.

`group_recall` uses `group_id` plus `message_id`; `friend_recall` uses the peer's
`user_id` plus `message_id`. Both require the matching account `self_id`. The
adapter records a process-local tombstone before notifying the core and consults
`isRecalled` to apply the core's persistent tombstones. A late history/get result
cannot resurrect content after a recall; live replays have empty parts and a
recalled status. The core must also invalidate in-flight generation and pending
learning, remove affected evidence, and check send eligibility after every await.
An account being offline or missing an upstream recall notice is not evidence
that no recall occurred.

## Delivery and media limits

WebSocket `echo` correlates responses; it is **not** a platform idempotency key.
A timeout, disconnect, or cancellation after transmission makes a send unknown.
The adapter never retries it. Reconnection re-establishes reception and validates
the account again, but does not replay actions or old history as new input.

Received image/audio/video parts preserve remote references without downloading
or interpreting them. By default such references can only be sent in their source
scene. The core may inject `resolveMedia(assetId, scene)` for an already authorized
shared asset; it owns privacy, local file, URL, and MIME validation. Unsupported
segments are explicit, not silently converted into plausible text. Configure
array format; CQ-string parsing is intentionally not guessed.

GIF/WebP playback on recipient clients remains unverified. This adapter does not
claim animation transcoding, album upload, arbitrary file send, native per-user
history, or temporary private sessions originating from groups. Group-temporary
private events are rejected rather than accidentally sent as ordinary friend
messages. Ordinary passive friend/private conversations are supported; the core
must disallow proactive private messages.

## Evidence and tests

Reviewed official action contracts and account/recall envelopes at SnowLuma
commit `3bd74acb60e45fed7fa0451be11c54905dee0670` on 2026-10-25. The local WebSocket
fixtures cover auth, account/scene isolation, text/mention/quote conversion,
private direction, recall/history races, persisted recall consultation, send
receipts, unknown delivery, cancellation, reconnect/dispose, and generic-profile
capability limits. **No real QQ account or live SnowLuma instance was tested.**

- [SnowLuma API and authentication](https://snowluma.github.io/en/docs/api)
- [Group history](https://snowluma.github.io/en/docs/api/extended/get_group_msg_history)
- [Friend history](https://snowluma.github.io/en/docs/api/extended/get_friend_msg_history)
- [Single-message lookup](https://snowluma.github.io/en/docs/api/message/get_msg)
- [OneBot recall notices](https://github.com/botuniverse/onebot-11/blob/master/event/notice.md)
- [SnowLuma notice envelopes](https://github.com/SnowLuma/SnowLuma/blob/3bd74acb60e45fed7fa0451be11c54905dee0670/packages/onebot/src/event-converter/to-notice.ts)

HTTP transport was verified against the same official SnowLuma commit's
[HTTP event reporter](https://github.com/SnowLuma/SnowLuma/blob/3bd74acb60e45fed7fa0451be11c54905dee0670/packages/onebot/src/network/http-post-adapter.ts)
and [HTTP API documentation](https://snowluma.github.io/en/docs/api) on
2026-10-27. Local HTTP fixtures cover actions, signed ingress, account mismatch,
recalls, history, malformed/oversized payloads, timeout/cancellation and disposal
during startup. These are protocol fixtures, **not a live QQ deployment test**.

## When enabling fails

An unsuccessful enable returns a fixed diagnostic code and leaves the plugin
stopped. The Plugins page translates that code and displays its request ID. The log
module `plugin:snowluma` records the same ID, operation, phase and safe reason.
The same structured record reaches container stdout, the Logs page and the
rotated runtime file. Allowed syscall codes, HTTP status, source stack locations
and bounded cause types are retained; raw exception messages are not. Arbitrary exceptions, upstream response bodies, URLs and
credential values are never returned. Fix the indicated setting and explicitly
retry; failed startup does not leave an active adapter or replay sends.

- `invalid_plugin_configuration`: save the required fields with the selected
  transport before enabling.
- `credential_not_configured`: enter and save the access token in the plugin
  page. No environment variable is necessary. Existing deployments may still
  use an optional legacy environment reference inside the process/container.
- `event_credential_not_configured`: HTTP mode also needs the signature secret
  saved in its password field, matching SnowLuma HTTP reporting `accessToken`.
- `connection_failed` / `http_request_failed`: verify connectivity from the
  HumanEngine container, not merely a browser. Container `127.0.0.1` refers to
  that container; use the appropriate configured service address for SnowLuma.
  WebSocket mode needs the Universal forward WebSocket endpoint.
- `account_mismatch`: compare the configured account ID with the SnowLuma
  instance that answered the handshake; verification is not bypassed.
- `request_timeout`: the handshake did not complete within the transport timeout.
- `http_event_listen_failed`: the event listener port may be occupied or the
  selected bind address unavailable. Use the container listener port and an
  explicitly configured port mapping; do not blindly expose all interfaces.
- `http_action_failed` / `invalid_http_response`: check the HTTP action base URL,
  token and SnowLuma service. An HTTP success status alone is not a valid OneBot
  account handshake.

These diagnostics identify observed failure classes, not proof of a particular
network root cause. Share only the fixed code and sanitized service logs when
asking for help; never share tokens, signed event bodies or real chat content.

## Module boundaries

`src/plugins/manager.ts` owns registration, configuration transactions, enable/
disable and cleanup; `types.ts` is the SDK, `config.ts` handles schema forms and
redaction, and `adapters.ts` handles adapter registration. SnowLuma configuration,
transport implementation and plugin wiring are under `src/plugins/builtin/snowluma/`.
Typing-delay configuration, dispatch policy and plugin wiring are independent
under `src/plugins/builtin/typing-delay/`. Root-level files are compatibility
exports only, preserving existing SDK import paths and persistent identifiers.

Database secrets use the shared `src/secrets/` service; back up the database and
its separate installation encryption key together. Do not regenerate a missing
key over an existing secrets database. See [credential storage](secrets.md).

## Configuration field errors

Enter the complete endpoint, including its explicit protocol: `ws://` or `wss://`
for WebSocket, `http://` or `https://` for HTTP. A bare host and port is not an
endpoint URL; the application does not guess the transport or silently rewrite it.
Embedded credentials, URL query parameters and fragments are rejected.

The form marks the affected field before saving. API validation failures retain
`invalid_plugin_configuration` for compatibility and add a bounded `issues` array
of fixed `field`/`reason` identifiers plus `requestId`; submitted values and unknown
property names are never reflected. HTTP event fields, including the listener
port, are validated only in HTTP mode. A WebSocket save ignores hidden HTTP changes
and preserves previously saved HTTP settings and its signature secret.
