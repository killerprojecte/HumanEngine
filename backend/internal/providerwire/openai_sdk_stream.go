package providerwire

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/killerprojecte/HumanEngine/backend/internal/providerfault"
	"github.com/openai/openai-go/v4/packages/ssestream"
)

type sdkStreamBody struct {
	io.Reader
	io.Closer
}

// ReadOpenAIStream uses the official SDK for SSE framing. HumanEngine's
// result reducer still owns first-content semantics and tool-call identity.
func ReadOpenAIStream(response *http.Response, protocol string, progress func(string)) (map[string]any, error) {
	return ReadOpenAIStreamWithDiagnostics(response, protocol, progress, providerfault.Projector{})
}

// ReadOpenAIStreamWithDiagnostics also strips echoes of the particular request.
func ReadOpenAIStreamWithDiagnostics(response *http.Response, protocol string, progress func(string), diagnostics providerfault.Projector) (result map[string]any, err error) {
	defer recoverStream(&result, &err)
	limit := &io.LimitedReader{R: response.Body, N: streamByteLimit + 1}
	reader := bufio.NewReaderSize(limit, 16)
	if prefix, _ := reader.Peek(3); string(prefix) == "\xef\xbb\xbf" {
		_, _ = reader.Discard(3)
	}
	copyResponse := *response
	copyResponse.Body = sdkStreamBody{reader, response.Body}
	stream := ssestream.NewDecoder(&copyResponse)
	defer stream.Close()
	reduction := newStreamReduction(protocol, progress, diagnostics)
	for stream.Next() {
		if limit.N == 0 {
			streamFail("provider_response_too_large")
		}
		event := stream.Event()
		if !utf8.Valid(event.Data) || !utf8.ValidString(event.Type) {
			streamFail("provider_stream_error", "provider_stream_invalid_utf8")
		}
		result = reduction.event(event.Type, strings.TrimSuffix(string(event.Data), "\n"))
		if result != nil {
			return result, nil
		}
	}
	if limit.N == 0 {
		streamFail("provider_response_too_large")
	}
	if stream.Err() != nil {
		reduction.terminalFailure("provider_stream_error", "provider_stream_transport_error")
	}
	reduction.terminalFailure("incomplete_model_response", "incomplete_model_response")
	return nil, nil
}
