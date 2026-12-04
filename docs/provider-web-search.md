# Model-provider web search

The Planner's configured model route determines the public web search backend.
When it contains a model that supports hosted search on the official OpenAI
endpoint, the first such model handles searches and the bundled Web Search tool
is not available to Planner. This also works when ordinary calls use Chat
Completions: the isolated search still uses Responses on the same provider.
Other Planner and Replyer operations keep their configured
model order. If no eligible model exists, the installed search plugin remains
available as before. Plugins can identify an equivalent public search read tool
with the registration field `"capability": "web_search"`.

No request is sent unless Planner requests a search. The OpenAI Go SDK sends a
separate Responses request containing the public search phrase, not the scene
transcript, memory, rules, or other tool results. It uses the configured
credential, `store: false`, and only the hosted `web_search` tool. There is one
attempt per turn: no retry, alternate search model, or plugin fallback after an
error/timeout. Search results are untrusted; only provider citations are
projected into the Planner results and the selected Replyer evidence.

The tool log records `billableSearchRequests` when OpenAI reports it; a missing
count is not zero. The provider bills search requests separately from model
tokens. The experimental budget ledger currently accounts for tokens only, so
with budget enforcement enabled the native search is unavailable rather than
incurring an untracked search fee or falling back to the plugin.

See [OpenAI web search](https://developers.openai.com/api/docs/guides/tools-web-search)
and [tool pricing](https://developers.openai.com/api/docs/pricing#tools).
