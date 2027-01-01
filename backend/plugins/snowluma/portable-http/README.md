# External SnowLuma forward preview

This is an opt-in proof for a **disposable installation**, not a replacement
for the bundled SnowLuma adapter. Do not select it on an existing installation:
it deliberately uses the same plugin/adapter ID and credential names to exercise
canonical identity, but does not yet implement legacy environment credentials or full OneBot
message-part parity. It supports signed HTTP events with HTTP actions, and
forward WebSocket with actions and events on the same connection. Use a
`ws://` or `wss://` URL. The saved HTTP listener and signing credential remain
available when switching back to HTTP.

Remote group and friend history use the existing bounded history window.
Standard group events can omit the group name. The forward package opts in to
an asynchronous group-info action so the message is acknowledged before the
name resolves. It fills only a numeric discovery placeholder, never an
operator's chosen name, and does not request names for already-named groups.
Single-message lookups validate the exact requested conversation, so an equal
platform message ID in another conversation cannot supply a history image.
History reads do not ingest or replay messages.

Outgoing image parts can use scene-visible originals selected from the managed
sticker library. The guest chooses the wire segment; the host resolves and
encodes the original, then rechecks it at transmission. Raw image paths and
bytes never cross into the guest.

Incoming text, account-scoped mentions (including `@all`) and still images keep
their order in live messages and remote history. Outbound quoted replies
preserve the order of text, mentions and resolved images. An image may be inline or
resolved from an opaque token with an authenticated OneBot `get_image` call.
This preview reads inline bytes from that response; it does not download a
returned URL or open a local path. The browser uses the host's authenticated
message media route and a recalled message no longer serves its image.

From `backend`, use the pinned Go toolchain and run:

```sh
make wasm-snowluma-http-preview
```

This generates `snowluma-http.v2.json` and `snowluma-http.wasm` under
`plugins/snowluma/dist/portable-http/`. Keep both files together; the generated
manifest identifies the exact artifact bytes. Neither output belongs in source
Git. Select the generated manifest in the unbundled preview using the existing
`HUMANENGINE_PLUGINS` entry list and a disposable plugin directory and database.

The package owns login-response checking and OneBot event, action and ACK
projection. HumanEngine supplies the versioned OneBot transport,
scoped credentials, runtime registrations and durable message/recall ownership.
No SnowLuma implementation package is linked into the unbundled Go host.

### Optional incoming red bags

OneBot `redbag` segments are retained as structured message parts containing only display text and, for exclusive packets, the scoped recipientIds and claimable flag. Both LumaQwQ array and CQ grap_uin/grapUin are supported. Only packets explicitly assigned to the current account may be claimed when recipient information is present or the exclusive channel/type is recognized. Configure the optional `priority-planner` model route to use a fast text-and-tools model for participation and reply planning of newly admitted eligible red bags. Unconfigured or empty priority routes use the ordinary Planner, retained history is not a trigger, and the Replyer remains independent. The adapter discovers the optional `grab_red_bag` action on the first incoming red bag by sending an empty, invalid request. Only the known validation response enables `redbag.claim`; unsupported or unavailable endpoints retain ordinary functionality without exposing the tool. WebSocket reconnects re-probe on the next incoming red bag. HTTP installations can re-enable the plugin to retry discovery. The model selects a scoped live message ID; no wallet metadata, raw target overrides, payment orders, password-list actions, or wallet agreement changes are exposed. Claim attempts are reserved once per installation lifetime; a missing response is not a confirmed claim. A claim-only noReply plan proceeds through the normal Replyer stage after a confirmed claim by default, using the actual receipt to thank the sender. The model can explicitly set replyOnSuccess=false for an intentional silent claim; unsuccessful claims alone do not produce chat replies.
