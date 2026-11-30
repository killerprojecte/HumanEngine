package providerwire

import (
	"io"
	"reflect"
	"strings"
	"testing"
)

func streamLine(content string) string {
	return `data: {"choices":[{"index":0,"delta":{"content":"` + content + `"},"finish_reason":"stop"}]}` +
		"\r\n\r\ndata: [DONE]\r\n\r\n"
}

func TestLongStreamLineAcrossReads(t *testing.T) {
	content := strings.Repeat("x", 64*1024) + "猫"
	line := streamLine(content)
	unicode := strings.Index(line, "猫")
	end := strings.Index(line, "\r")
	body := &chunkBody{chunks: [][]byte{
		[]byte{0xef}, []byte{0xbb, 0xbf}, []byte(line[:unicode+1]), []byte(line[unicode+1 : end+1]), []byte(line[end+1:]),
	}}
	var progress []string
	got, err := ReadStream(body, "openai-chat", func(kind string) { progress = append(progress, kind) })
	if err != nil {
		t.Fatal(err)
	}
	message := so(so(sl(got["choices"])[0])["message"])
	if message["content"] != content || !body.closed || !reflect.DeepEqual(progress, []string{"text"}) {
		t.Fatalf("stream content, close or progress mismatch: closed=%v progress=%v", body.closed, progress)
	}
}

func BenchmarkReadStreamLine(b *testing.B) {
	for _, tc := range []struct{ name, content string }{
		{"short", "Synthetic streaming output."},
		{"64KiB", strings.Repeat("x", 64*1024)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			wire := streamLine(tc.content)
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			for b.Loop() {
				result, err := ReadStream(io.NopCloser(strings.NewReader(wire)), "openai-chat", nil)
				if err != nil || so(so(sl(result["choices"])[0])["message"])["content"] != tc.content {
					b.Fatalf("stream parse failed: %v", err)
				}
			}
		})
	}
}
