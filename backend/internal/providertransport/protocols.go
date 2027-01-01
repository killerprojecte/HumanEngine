package providertransport

import "github.com/killerprojecte/HumanEngine/backend/internal/plugins"

// Protocols lists native builtin model protocols in deterministic order.
func (m *NativeModels) Protocols() []plugins.ModelProtocolMetadata {
	return []plugins.ModelProtocolMetadata{
		{ID: "openai-chat", Label: "OpenAI Chat Completions", Operations: []string{"complete", "embeddings", "listModels"}},
		{ID: "openai-responses", Label: "OpenAI Responses", Operations: []string{"complete", "embeddings", "listModels"}},
	}
}
