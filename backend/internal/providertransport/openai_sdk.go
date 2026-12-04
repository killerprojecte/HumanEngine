package providertransport

import (
	"context"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

func officialOpenAI(base string) bool {
	return strings.TrimSuffix(base, "/") == "https://api.openai.com/v1"
}

// The SDK owns the request. Preserve the serialized body measured before the
// call and let the runtime own retry, durable budget settlement, and projection.
func openAIRoundTrip(ctx context.Context, client *http.Client, method, base, path, accept, credential string, body []byte) (*http.Response, error) {
	options := []option.RequestOption{
		option.WithBaseURL(strings.TrimSuffix(base, "/") + "/"),
		option.WithAPIKey(credential),
		option.WithHTTPClient(client),
		option.WithMaxRetries(0),
		option.WithHeader("Accept", accept),
		option.WithMiddleware(statusOnlyOpenAIError),
	}
	if body != nil {
		options = append(options, option.WithRequestBody("application/json", body))
	}
	// NewClient imports environment defaults. A configured provider is scoped
	// to its saved URL and credential, not OPENAI_* from the host process.
	sdk := openai.Client{Options: options}
	var response *http.Response
	err := sdk.Execute(ctx, method, path, nil, &response)
	// The SDK may reject an error body as malformed. HTTP status and Retry-After
	// still belong to the same policy as compatible providers.
	if response != nil && response.StatusCode >= 400 {
		return response, nil
	}
	return response, err
}

func statusOnlyOpenAIError(request *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	response, err := next(request)
	if response != nil && response.StatusCode >= 400 && response.Body != nil {
		// Same error boundary as the compatibility client: the application
		// has no use for the upstream body, which may contain prompt text.
		_ = response.Body.Close()
		response.Body = http.NoBody
	}
	return response, err
}
