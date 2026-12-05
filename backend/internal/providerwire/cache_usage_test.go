package providerwire

import (
	"encoding/json"
	"testing"
)

func providerUsageFixture(t *testing.T, raw, convention string) Object {
	t.Helper()
	var input Object
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		t.Fatal(err)
	}
	return NormalizeProviderUsage(input, convention, false)
}

func TestProviderCacheReadPresenceWithoutWritePartition(t *testing.T) {
	for _, tc := range []struct {
		name, raw     string
		read          any
		fullPartition bool
	}{
		{"responses-no-field", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{}}`, nil, false},
		{"responses-explicit-zero", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":0}}`, float64(0), false},
		{"chat-without-write", `{"prompt_tokens":100,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":30}}`, float64(30), false},
		{"deepseek-paired", `{"prompt_tokens":100,"completion_tokens":2,"prompt_cache_hit_tokens":40,"prompt_cache_miss_tokens":60}`, float64(40), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := providerUsageFixture(t, tc.raw, "openai")
			value, present := got["cacheReadInputTokens"]
			if got["known"] == false || (got["cacheKnown"] == true) != tc.fullPartition ||
				present != (tc.read != nil) || value != tc.read {
				t.Fatal(got)
			}
		})
	}
}

func TestProviderCacheRateRetainsOnlyIndependentlyVerifiedPair(t *testing.T) {
	for _, tc := range []struct {
		name, convention, raw string
		input, read           any
	}{
		{"invalid-write", "openai", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":"unknown"}}`, float64(100), float64(40)},
		{"invalid-write-explicit-zero", "openai", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":"unknown"}}`, float64(100), float64(0)},
		{"invalid-read", "openai", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":null}}`, nil, nil},
		{"read-alias-conflict", "openai", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":40},"prompt_cache_hit_tokens":20}`, nil, nil},
		{"input-alias-conflict", "openai", `{"input_tokens":100,"prompt_tokens":80,"output_tokens":2,"input_tokens_details":{"cached_tokens":40}}`, nil, nil},
		{"inclusive-total-conflict", "openai", `{"input_tokens":100,"output_tokens":2,"total_tokens":80,"input_tokens_details":{"cached_tokens":40}}`, nil, nil},
		{"impossible-cache-read", "openai", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":120}}`, nil, nil},
		{"deepseek-mismatched-hit-miss", "openai", `{"prompt_tokens":100,"completion_tokens":2,"prompt_cache_hit_tokens":30,"prompt_cache_miss_tokens":50}`, nil, nil},
		{"anthropic-flawed-ttl-split", "anthropic", `{"input_tokens":60,"output_tokens":2,"cache_read_input_tokens":30,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":20}}`, float64(100), float64(30)},
		{"anthropic-no-inclusive-input", "anthropic", `{"input_tokens":60,"output_tokens":2,"cache_read_input_tokens":30}`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := providerUsageFixture(t, tc.raw, tc.convention)
			if got["known"] != false || got["cacheKnown"] == true || got["ordinaryInputTokens"] != nil ||
				got["cacheRateInputTokens"] != tc.input || got["cacheRateReadTokens"] != tc.read {
				t.Fatal(got)
			}
			if tc.name == "invalid-read" || tc.name == "read-alias-conflict" {
				if _, ok := got["cacheReadInputTokens"]; ok {
					t.Fatal("an invalid read was interpreted as a count", got)
				}
			}
		})
	}
}

func TestForeignNormalizedCacheReadRemainsOptional(t *testing.T) {
	in := Object{"inputTokens": 100, "outputTokens": 2, "totalTokens": 102, "cacheKnown": false, "cacheReadInputTokens": 0}
	for _, reported := range []bool{true, false} {
		if !reported {
			delete(in, "cacheReadInputTokens")
		}
		out, err := NormalizedUsage(in)
		v, present := out["cacheReadInputTokens"]
		if err != nil || present != reported || reported && v != float64(0) || out["cacheKnown"] != false {
			t.Fatal(out, err)
		}
	}
}
