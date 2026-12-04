# Native OpenAI SDK transport

The Go runtime uses the official OpenAI Go SDK (v4.1.0) for model discovery,
embeddings, Chat Completions, and Responses when the saved base URL is
`https://api.openai.com/v1`. OpenAI-compatible gateways with other base URLs and
plugin-provided protocols keep their existing adapters.

The SDK owns HTTP request execution and native OpenAI SSE event framing.
HumanEngine keeps the exact serialized request used for accounting and its
shared reducer for normalized results, first-content timing, usage and tool
identity. This keeps existing budget transitions, operator-configured request
deadlines and 413 image handling. SDK automatic retries are disabled so only
HumanEngine's scheduler decides when to retry. No ambient OpenAI environment
defaults are loaded; the selected provider's existing credential path is used.

The native provider registry has no built-in Anthropic Messages endpoint.
Anthropic-style usage normalization is not an Anthropic network client. Use
the official Anthropic Go SDK when implementing a first-party Messages adapter
rather than adding another handwritten HTTP/SSE client.

GPT-6.2 Astra and Sol now qualify for explicit prefix markers in automatic
mode on the official endpoint. Compatibility gateways still require an
explicit setting. The option does not establish a remote cache hit; use
provider-reported cached input, write cost and first-token latency to evaluate
it, grouping by exact model and provider.
