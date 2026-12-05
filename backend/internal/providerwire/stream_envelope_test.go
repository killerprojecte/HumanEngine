package providerwire

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestResponsesMessageEnvelopeAndSafeCauses(t *testing.T) {
	const completed = `{"type":"response.completed","response":{"id":"fixture","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"synthetic reply"}]}]}}`
	const added = "data: " + `{"type":"response.output_item.added","output_index":0,"item":{"id":"local-item","type":"message","content":[]}}` + "\n\n"
	for _, tc := range []struct {
		name, body, cause string
	}{
		{"default envelope", "event: message\ndata: " + completed + "\n\n", ""},
		{"explicit mismatched event", "event: response.created\ndata: " + completed + "\n\n", "provider_stream_event_mismatch"},
		{"missing item", "event: message\ndata: " + `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"synthetic fragment"}` + "\n\n", "provider_stream_missing_item"},
		{"wrong item ID", added + "data: " + `{"type":"response.output_text.delta","output_index":0,"item_id":"other","content_index":0,"delta":"synthetic fragment"}` + "\n\n", "provider_stream_identity_mismatch"},
		{"missing content part", added + "data: " + `{"type":"response.output_text.delta","output_index":0,"item_id":"local-item","content_index":0,"delta":"synthetic fragment"}` + "\n\n", "provider_stream_missing_part"},
		{"changed final snapshot", added + "data: " + completed + "\n\n", "provider_stream_snapshot_conflict"},
		{"EOF without terminal frame", added, "incomplete_model_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, sdk := range []bool{false, true} {
				body := io.NopCloser(strings.NewReader(tc.body))
				var out Object
				var err error
				if sdk {
					out, err = ReadOpenAIStream(&http.Response{Body: body, Header: http.Header{"Content-Type": {"text/event-stream"}}}, "openai-responses", nil)
				} else {
					out, err = ReadStream(body, "openai-responses", nil)
				}
				if tc.cause == "" {
					if err != nil || out["status"] != "completed" {
						t.Fatalf("sdk=%v: %+v, %v", sdk, out, err)
					}
					continue
				}
				var failure *StreamError
				if !errors.As(err, &failure) || failure.Code != tc.cause || strings.Contains(err.Error(), "synthetic fragment") || out != nil {
					t.Fatalf("sdk=%v: cause=%+v err=%v want=%s result=%+v", sdk, failure, err, tc.cause, out)
				}
				if tc.cause == "incomplete_model_response" && (failure.Frame != 1 || failure.Event != "response.output_item.added") {
					t.Fatalf("sdk=%v: lost the last complete SSE frame at EOF: %+v", sdk, failure)
				}
			}
		})
	}
}

func TestResponsesDoesNotCompareEvolvingMetadata(t *testing.T) {
	const prefix = "data: " + `{"type":"response.output_item.added","output_index":0,"item":{"id":"same","type":"message","role":"assistant","metadata":{"phase":1},"content":[{"type":"output_text","text":"hello","annotation":{"start_index":1}}]}}` + "\n\n"
	const terminal = "data: " + `{"type":"response.completed","response":{"id":"r","status":"completed","output":[{"id":"same","type":"message","role":"assistant","metadata":{"phase":2},"content":[{"type":"output_text","text":"hello world"}]}]}}` + "\n\n"
	if out, err := ReadStream(io.NopCloser(strings.NewReader(prefix+terminal)), "openai-responses", nil); err != nil || out["status"] != "completed" {
		t.Fatalf("irrelevant metadata must not reject valid output: result=%+v err=%v", out, err)
	}
	_, err := ReadStream(io.NopCloser(strings.NewReader(prefix+strings.Replace(terminal, "hello world", "different", 1))), "openai-responses", nil)
	var failure *StreamError
	if !errors.As(err, &failure) || failure.Field != "text" || failure.Frame != 2 || failure.Event != "response.completed" || failure.OutputIndex == nil || *failure.OutputIndex != 0 {
		t.Fatalf("visible text must still be checked with safe location: %+v", failure)
	}
}
