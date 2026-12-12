package providerwire

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func fragmentWire(protocol string, size int) string {
	const total = 8192
	fragment := strings.Repeat("z", size)
	if protocol == "openai-chat" {
		return strings.Repeat(`data: {"choices":[{"index":0,"delta":{"content":"`+fragment+`"}}]}`+"\n\n", total/size) +
			`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	}
	return `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","content":[{"type":"output_text","text":""}]}}` + "\n\n" +
		strings.Repeat(`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"`+fragment+`"}`+"\n\n", total/size) +
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"` + strings.Repeat("z", total) + `"}]}]}}` + "\n\n"
}

func BenchmarkFragmentedStream(b *testing.B) {
	for _, protocol := range []string{"openai-chat", "openai-responses"} {
		for _, size := range []int{4, 64} {
			b.Run(fmt.Sprintf("%s/%d", protocol, size), func(b *testing.B) {
				payload := fragmentWire(protocol, size)
				want := strings.Repeat("z", 8192)
				b.ReportAllocs()
				for b.Loop() {
					out, err := ReadStream(io.NopCloser(strings.NewReader(payload)), protocol, nil)
					if err != nil || out == nil {
						b.Fatal(err)
					}
					var text any
					if protocol == "openai-chat" {
						text = so(so(sl(out["choices"])[0])["message"])["content"]
					} else {
						text = so(sl(so(sl(out["output"])[0])["content"])[0])["text"]
					}
					if text != want {
						b.Fatal("fragmented content mismatch")
					}
				}
			})
		}
	}
}

func TestResponsesFragmentedProgressAndSnapshots(t *testing.T) {
	const wire = `data: {"type":"response.output_item.added","output_index":0,"item":{"id":"m","type":"message","content":[{"type":"output_text","text":"a"},{"type":"refusal","refusal":""}]}}

data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"\ud83d"}

data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"\ude00"}

data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":" "}

data: {"type":"response.refusal.delta","output_index":0,"content_index":1,"delta":"no"}

data: {"type":"response.output_text.done","output_index":0,"content_index":0,"text":"a😀 b"}

data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"f","call_id":"g","name":"test","arguments":"{"}}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"\"x\":"}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"1}"}

data: {"type":"response.output_item.added","output_index":2,"item":{"type":"reasoning","summary":[{"text":""}]}}

data: {"type":"response.reasoning_summary_text.delta","output_index":2,"summary_index":0,"delta":"yes"}

data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"m","type":"message","content":[{"type":"output_text","text":"a😀 b"},{"type":"refusal","refusal":"no"}]},{"type":"function_call","id":"f","call_id":"g","name":"test","arguments":"{\"x\":1}"},{"type":"reasoning","summary":[{"text":"yes"}]}]}}

`
	for _, sdk := range []bool{false, true} {
		for _, tc := range []struct{ from, to, field string }{
			{"", "", ""},
			{"a😀 b", "a🤖 b", "text"},
			{`"refusal":"no"`, `"refusal":"yes"`, "refusal"},
			{`"arguments":"{\"x\":1}"`, `"arguments":"{\"y\":1}"`, "arguments"},
			{`"text":"yes"`, `"text":"abc"`, "text"},
		} {
			body := io.NopCloser(strings.NewReader(strings.Replace(wire, tc.from, tc.to, 1)))
			var progress []string
			record := func(s string) { progress = append(progress, s) }
			var out Object
			var err error
			if sdk {
				out, err = ReadOpenAIStream(&http.Response{Body: body, Header: http.Header{"Content-Type": {"text/event-stream"}}}, "openai-responses", record)
			} else {
				out, err = ReadStream(body, "openai-responses", record)
			}
			if tc.field != "" {
				if e, ok := err.(*StreamError); !ok || out != nil || e.Code != "provider_stream_snapshot_conflict" || e.Field != tc.field {
					t.Fatalf("sdk=%t field=%s mismatch accepted: %+v", sdk, tc.field, err)
				}
			} else if err != nil || out == nil || strings.Join(progress, ",") != "text,text,text,text,text,tool,tool,tool,reasoning" {
				t.Fatalf("sdk=%t invalid terminal/progress: %+v %v", sdk, err, progress)
			}
		}
	}
}

func TestChatFragmentedToolCalls(t *testing.T) {
	const wire = `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"a__","arguments":"{\"v\":\"\ud83d"}},{"index":1,"id":"b","type":"function","function":{"name":"b__","arguments":"{"}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"name":"second","arguments":"}"}},{"index":0,"function":{"name":"first","arguments":"\ude00\"}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	out, err := ReadStream(io.NopCloser(strings.NewReader(wire)), "openai-chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := sl(so(so(sl(out["choices"])[0])["message"])["tool_calls"])
	a, b := so(so(calls[0])["function"]), so(so(calls[1])["function"])
	if len(calls) != 2 || so(calls[0])["id"] != "a" || so(calls[1])["id"] != "b" || a["name"] != "a__first" || a["arguments"] != `{"v":"😀"}` || b["name"] != "b__second" || b["arguments"] != "{}" {
		t.Fatalf("fragmented tools: %#v", calls)
	}
}
