package providerwire

import (
	"bytes"
	"testing"
)

func TestGPT62NativePromptCacheWire(t *testing.T) {
	for _, protocol := range []string{"openai-chat", "openai-responses"} {
		t.Run(protocol, func(t *testing.T) {
			for _, tc := range []struct {
				model, base, mode string
				want              bool
			}{
				{"gpt-6.2-astra", "https://api.openai.com/v1", "auto", true},
				{"gpt-6.2-sol", "https://api.openai.com/v1/", "auto", true},
				// Check syntax only, not availability of this synthetic snapshot.
				{"gpt-6.2-sol-2020-01-01", "https://api.openai.com:443/v1", "auto", true},
				{"gpt-6.2-other", "https://api.openai.com/v1", "auto", false},
				{"gpt-6.2-sol", "https://api.openai.com.fixture.invalid/v1", "auto", false},
				{"gpt-6.2-sol", "https://api.openai.com/v1", "off", false},
			} {
				active := SupportsOpenAIPromptBreakpoints(protocol, tc.base, tc.model, tc.mode)
				request, err := BuildRequest(protocol, tc.model, []Object{
					{"role": "system", "content": "Static planner", "promptCacheBreakpoint": true},
					{"role": "user", "content": "Changing turn state"},
				}, nil, active, true, NoReplyerSend)
				if err != nil {
					t.Fatal(err)
				}
				wire, err := EncodeJSON(request)
				if err != nil || active != tc.want ||
					bytes.Contains(wire, []byte(`"prompt_cache_breakpoint":{"mode":"explicit"}`)) != tc.want ||
					bytes.Contains(wire, []byte(`"prompt_cache_options"`)) != tc.want {
					t.Errorf("model=%s base=%s mode=%s: %s %v, want cache=%t", tc.model, tc.base, tc.mode, wire, err, tc.want)
				}
			}
		})
	}
}
