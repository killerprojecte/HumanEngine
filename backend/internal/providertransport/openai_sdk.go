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
	var upstream *http.Response
	options := []option.RequestOption{
		option.WithBaseURL(strings.TrimSuffix(base, "/") + "/"),
		option.WithAPIKey(credential),
		option.WithHTTPClient(client),
		option.WithMaxRetries(0),
		option.WithHeader("Accept", accept),
		option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
			response, err := next(req)
			if err == nil && response != nil && response.StatusCode >= 400 {
				upstream = response
				sdkResponse := *response
				sdkResponse.Body = http.NoBody
				return &sdkResponse, nil
			}
			return response, err
		}),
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
	if upstream != nil {
		return upstream, nil
	}
	return response, err
}
