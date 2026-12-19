// Package providertransport owns native HTTP transmission, not global startup.
package providertransport

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerfault"
	"golang.org/x/text/encoding/unicode"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/credentials"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

type Provider struct {
	ImageUploadLimits *ImageUploadLimits

	ID, Protocol, BaseURL, CredentialEnv string
	CredentialConfigured                 bool
}
type Descriptor struct {
	ProviderID, ModelID, Protocol, APIModelName, Operation, Role string
	Prices                                                       map[string]float64
	OpaqueInput                                                  bool
}

// BudgetAttempt is an admitted durable reservation. All transitions report failures.
type BudgetAttempt interface {
	Body() map[string]any
	Start(context.Context) error
	Settle(context.Context, map[string]any) error
	Fail(context.Context) error
}
type BudgetGate interface {
	Prepare(context.Context, Descriptor, map[string]any) (BudgetAttempt, error)
}
type BudgetSource interface {
	Current(context.Context) (BudgetGate, error)
}

// ExplicitOff is only appropriate for a verified disabled budget configuration.
// It is not a substitute for an unavailable or restoring budget owner.
type ExplicitOff struct{}

func (ExplicitOff) Current(context.Context) (BudgetGate, error) { return nil, nil }

type CredentialResolver interface {
	Resolve(context.Context, Provider) (string, error)
}
type StoredCredentials struct {
	Reader    *recovery.ReadPublisher
	Store     *credentials.Store
	LookupEnv func(string) (string, bool)
}

func (c StoredCredentials) Resolve(ctx context.Context, p Provider) (string, error) {
	if c.Store == nil {
		return "", errors.New("credential_store_required")
	}
	secret, ok, err := c.Store.GetPublished(ctx, c.Reader, "model", p.ID)
	if err != nil {
		return "", err
	}
	if ok {
		return secret, nil
	}
	lookup := c.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if p.CredentialEnv != "" {
		v, _ := lookup(p.CredentialEnv)
		return v, nil
	}
	return "", nil
}

// ImageSerializer must honor source compression and animation policy.
type ImageSerializer interface {
	Serialize(context.Context, map[string]any, *ImageUploadLimits, *int) ([]byte, error)
}
type Client struct {
	HTTP                           *http.Client
	Credentials                    CredentialResolver
	Budgets                        BudgetSource
	Images                         ImageSerializer
	MaxOutputTokens                *int
	Counter                        CounterRegistry
	CheckUnavailableProtocolBudget bool // Probe parity on the terminal unregistered V1 path only.
}
type Request struct {
	credentialUsed    func(string)
	diagnostic        func(context.Context, *Completion, []string)
	diagnosticSecrets []string
	failureDiagnostic *upstreamDiagnostic
	hostedWebSearch   bool
	allowPlainReply   bool
	streamIdle        time.Duration
	ImageRequestLimit *int

	Provider     Provider
	Path         string
	Body         map[string]any
	Descriptor   *Descriptor
	FirstContent func()
	Measurement  func(Measurement)
}

func safe(code string) *modelservice.ModelError { return modelservice.NewError(code, nil, false) }

// Keep local transport failures distinguishable without relaying Error(), which
// may include a credential, a URL, image contents, or a plugin stack.
func requestFailure(detail string) *modelservice.ModelError {
	return safe("provider_request_failed").WithUpstream(providerfault.Detail{Message: detail})
}

func budgetFailure(err error) error {
	code := err.Error()
	if !modelservice.IsBudgetFailureCode(code) {
		switch code {
		case "invalid_budget_category", "invalid_budget_integer", "invalid_budget_price", "invalid_budget_estimate", "invalid_budget_identity", "invalid_budget_metadata", "invalid_budget_mode", "invalid_budget_request":
			code = "budget_configuration_invalid"
		default:
			code = "budget_admission_failed"
		}
	}
	return safe(code)
}
func inlineImages(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for _, slot := range imageSlots(m) {
		if strings.HasPrefix(slot.get(), "data:image/") {
			return true
		}
	}
	return false
}
func (c *Client) Request(ctx context.Context, r Request) (result map[string]any, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, safe("request_cancelled")
	}
	if c.MaxOutputTokens != nil && (*c.MaxOutputTokens < 1 || *c.MaxOutputTokens > 1000000) {
		return nil, safe("invalid_output_cap")
	}

	base, e := providerBaseURL(r.Provider.BaseURL)
	if e != nil {
		return nil, e
	}
	if c.Credentials == nil {
		return nil, safe("credential_resolver_required")
	}
	credential, e := c.Credentials.Resolve(ctx, r.Provider)
	if e != nil {
		return nil, requestFailure("Provider credential lookup failed")
	}
	if r.credentialUsed != nil {
		r.credentialUsed(credential)
	}
	if credential == "" && (r.Provider.CredentialEnv != "" || r.Provider.CredentialConfigured) {
		return nil, safe("credential_not_configured")
	}
	if c.Budgets == nil {
		return nil, safe("budget_owner_required")
	}
	httpClient := http.Client{}
	if c.HTTP != nil {
		httpClient = *c.HTTP
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("redirect_disallowed") }
	sdk := officialOpenAI(base)
	body := r.Body
	streaming := body != nil && body["stream"] == true
	wireCtx := ctx
	watch := streamWatch{idle: r.streamIdle}
	if streaming {
		wireCtx, watch.cancel = context.WithCancelCause(ctx)
		defer watch.cancel(nil)
	}
	var responseID string
	first := false
	var attempt BudgetAttempt
	// Accounting outlives caller cancellation; failed durable transitions never become success.
	accounting := context.WithoutCancel(ctx)
	defer func() {
		if err == nil {
			return
		}
		if attempt != nil {
			if failure := attempt.Fail(accounting); failure != nil {
				err = budgetFailure(failure)
				return
			}
		}
		if failure, ok := err.(*modelservice.ModelError); ok && modelservice.IsBudgetFailureCode(failure.Code) {
			return
		}
		if ctx.Err() != nil {
			if cause, ok := context.Cause(ctx).(*modelservice.ModelError); ok {
				err = safe(cause.Code)
			} else {
				err = safe("request_cancelled")
			}
			return
		}
		var stream *providerwire.StreamError
		if errors.As(err, &stream) || first {
			code := "provider_stream_invalid"
			if first {
				code = "provider_stream_interrupted"
			}
			if stream != nil {
				err = modelservice.BuiltinStreamFailure(code, stream.Code, modelservice.StreamLocation{Event: stream.Event, Field: stream.Field, Frame: stream.Frame, OutputIndex: stream.OutputIndex, PartIndex: stream.PartIndex}).WithUpstream(withRequestID(stream.Upstream, responseID))
			} else {
				err = safe(code)
			}
		}
	}()
	requestLimit := r.ImageRequestLimit
	finalRead := finalModelReadGuard(ctx)
	for {
		gate, e := c.Budgets.Current(ctx)
		if e != nil {
			return nil, budgetFailure(e)
		}
		if gate != nil && r.hostedWebSearch {
			return nil, safe("budget_protocol_unsupported")
		}
		if gate != nil && r.Descriptor != nil {
			attempt, e = gate.Prepare(ctx, *r.Descriptor, body)
			if e != nil {
				return nil, budgetFailure(e)
			}
			body = attempt.Body()
		}
		if body != nil && r.Descriptor != nil && r.Descriptor.Operation == "complete" && c.MaxOutputTokens != nil {
			key := "max_completion_tokens"
			if r.Provider.Protocol == "openai-responses" {
				key = "max_output_tokens"
			}
			copyBody := map[string]any{}
			for k, v := range body {
				copyBody[k] = v
			}
			cap := float64(*c.MaxOutputTokens)
			if old, ok := body[key].(float64); ok && old < cap {
				cap = old
			}
			copyBody[key] = cap
			body = copyBody
		}
		var serialized []byte
		if body != nil {
			if inlineImages(body) || r.Provider.ImageUploadLimits != nil {
				images := c.Images
				if images == nil {
					images = NativeImageSerializer{}
				}
				serialized, e = images.Serialize(ctx, body, r.Provider.ImageUploadLimits, requestLimit)
			} else {
				serialized, e = providerwire.EncodeJSON(body)
			}
			if e != nil {
				return nil, requestFailure("Could not encode the model request body")
			}
		}
		var measurement *Measurement
		if serialized != nil && r.Descriptor != nil {
			m := Measure(serialized, *r.Descriptor, "native-json:"+r.Path+":v1", c.Counter)
			measurement = &m
		}
		if ctx.Err() != nil {
			return nil, safe("request_cancelled")
		}
		finalGate, e := c.Budgets.Current(ctx)
		if e != nil {
			return nil, budgetFailure(e)
		}
		if r.Descriptor != nil && attempt == nil && finalGate != nil {
			return nil, safe("budget_configuration_changed")
		}
		if attempt != nil && finalRead == nil {
			if e = attempt.Start(accounting); e != nil {
				return nil, budgetFailure(e)
			}
		}
		method := http.MethodGet
		if body != nil {
			method = http.MethodPost
		}
		accept := "application/json"
		if streaming {
			accept = "text/event-stream, application/json"
		}
		var compatibleRequest *http.Request
		if !sdk {
			compatibleRequest, e = http.NewRequestWithContext(wireCtx, method, strings.TrimSuffix(base, "/")+"/"+r.Path, bytes.NewReader(serialized))
			if e != nil {
				return nil, requestFailure("Could not construct the model HTTP request")
			}
			compatibleRequest.Header.Set("Accept", accept)
			if body != nil {
				compatibleRequest.Header.Set("Content-Type", "application/json")
			}
			if credential != "" {
				compatibleRequest.Header.Set("Authorization", "Bearer "+credential)
			}
		}
		if measurement != nil && r.Measurement != nil {
			func() { defer func() { _ = recover() }(); r.Measurement(*measurement) }()
		}
		if finalRead != nil {
			var native *nativeAttempt
			if attempt != nil {
				var ok bool
				native, ok = attempt.(*nativeAttempt)
				if !ok {
					return nil, safe("budget_protocol_unsupported")
				}
				if _, ok := native.ledger.(unsentBudgetLedger); !ok {
					return nil, safe("budget_protocol_unsupported")
				}
				if e = native.Start(accounting); e != nil {
					return nil, budgetFailure(e)
				}
			}
			if deny := checkFinalModelRead(ctx, finalRead); deny != nil {
				if native != nil {
					if err := native.releaseProvenUnsent(accounting); err != nil {
						return nil, budgetFailure(err)
					}
				}
				return nil, deny
			}
		}
		requestStarted := time.Now()
		var response *http.Response
		if sdk {
			response, e = openAIRoundTrip(wireCtx, &httpClient, method, base, r.Path, accept, credential, serialized)
		} else {
			response, e = httpClient.Do(compatibleRequest)
		}
		if e != nil {
			return nil, networkFailure(e)
		}
		id := response.Header.Get("x-request-id")
		if id == "" {
			id = response.Header.Get("request-id")
		}
		responseID = providerfault.RequestID(id, credential)
		projector := providerfault.Projector{Credential: credential, Request: body}
		if r.failureDiagnostic != nil {
			r.failureDiagnostic.responseID = responseID
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			if response.StatusCode == 413 && serialized != nil && inlineImages(body) {
				_ = response.Body.Close()
				if attempt != nil {
					if e = attempt.Fail(accounting); e != nil {
						return nil, budgetFailure(e)
					}
					attempt = nil
				}
				limit := len(serialized) / 2
				next := r
				next.Body = body
				next.ImageRequestLimit = &limit
				return nil, &imageRetry{request: next}
			}
			var upstream providerfault.Detail
			if budget := modelservice.DiagnosticReadBudget(ctx, 250*time.Millisecond); budget <= 0 {
				if response.Body != nil {
					_ = response.Body.Close()
				}
				upstream.Message = "HTTP error body omitted near request deadline"
			} else if response.Body != nil {
				// A slow/indefinite error body must not consume the entire model deadline.
				stop := time.AfterFunc(budget, func() { _ = response.Body.Close() })
				upstream = projector.Read(response.Body)
				if stop.Stop() {
					_ = response.Body.Close()
				}
			}
			return nil, modelservice.HTTPFailure(response.StatusCode, retryAfter(response.Header.Get("Retry-After"))).WithUpstream(withRequestID(upstream, responseID))
		}
		var streamErr error
		contentType := response.Header.Get("Content-Type")
		if streaming && strings.Contains(contentType, "text/event-stream") {
			progress := func(kind string) {
				watch.progress()
				if first {
					return
				}
				modelservice.ObserveFirstContent(ctx, kind, float64(time.Since(requestStarted))/float64(time.Millisecond))
				first = true
				if r.FirstContent != nil {
					r.FirstContent()
				}
			}
			if sdk {
				result, e = providerwire.ReadOpenAIStreamWithDiagnostics(response, r.Provider.Protocol, progress, projector)
			} else {
				result, e = providerwire.ReadStreamWithDiagnostics(response.Body, r.Provider.Protocol, progress, projector)
			}
			streamErr = watch.finish(wireCtx, e)
			if e != nil {
				return nil, streamErr
			}
		} else {
			if streaming {
				modelservice.ObserveTransportMode(ctx, "non_stream")
			}
			if !strings.Contains(contentType, "application/json") {
				_ = response.Body.Close()
				return nil, safe("invalid_provider_content_type").WithUpstream(withRequestID(providerfault.Detail{}, responseID))
			}
			raw, readErr := io.ReadAll(io.LimitReader(response.Body, 8*1024*1024+1))
			_ = response.Body.Close()
			if readErr != nil {
				return nil, networkFailure(readErr).WithUpstreamRequestID(responseID)
			}
			if len(raw) > 8*1024*1024 {
				return nil, safe("provider_response_too_large")
			}
			if attempt == nil && ctx.Err() != nil {
				return nil, safe("request_cancelled")
			}
			decoded, _ := unicode.UTF8.NewDecoder().Bytes(raw)
			value, decodeErr := providerwire.DecodeJSON(decoded)
			if decodeErr != nil {
				return nil, safe("invalid_provider_json").WithUpstream(withRequestID(providerfault.Detail{}, responseID))
			}
			var ok bool
			result, ok = value.(map[string]any)
			if !ok {
				return nil, safe("invalid_provider_response")
			}
		}
		if r.failureDiagnostic != nil && (result["error"] != nil || result["incomplete_details"] != nil || result["message"] != nil || result["detail"] != nil || result["errors"] != nil) {
			r.failureDiagnostic.projector = projector
			r.failureDiagnostic.envelope = result
		}
		if attempt != nil {
			usage := providerwire.NormalizeProviderUsage(result["usage"], "openai", r.Path == "embeddings")
			if e = attempt.Settle(accounting, usage); e != nil {
				return nil, budgetFailure(e)
			}
		}
		if ctx.Err() != nil {
			return nil, safe("request_cancelled")
		}
		// A timeout can win while a terminal frame is buffered. Account for
		// its validated usage above, but never publish late output or tools.
		if streamErr != nil {
			return nil, streamErr
		}
		return result, nil
	}
}

// Keep the raw references in the private response path only. In particular,
// a successful JSON result must never trigger request-text redaction work.
type upstreamDiagnostic struct {
	responseID string
	projector  providerfault.Projector
	envelope   map[string]any
}

func (d upstreamDiagnostic) detail() providerfault.Detail {
	return withRequestID(d.projector.Envelope(d.envelope), d.responseID)
}

func withRequestID(detail providerfault.Detail, id string) providerfault.Detail {
	detail.RequestID = id
	return detail
}
func retryAfter(value string) *float64 {
	return modelservice.ParseRetryAfter(&value, float64(time.Now().UnixMilli()))
}
func networkFailure(err error) *modelservice.ModelError {
	code := ""
	switch {
	case errors.Is(err, syscall.ECONNRESET):
		code = "ECONNRESET"
	case errors.Is(err, syscall.ECONNREFUSED):
		code = "ECONNREFUSED"
	case errors.Is(err, syscall.ETIMEDOUT):
		code = "ETIMEDOUT"
	case errors.Is(err, syscall.ENETUNREACH):
		code = "ENETUNREACH"
	case errors.Is(err, syscall.EHOSTUNREACH):
		code = "EHOSTUNREACH"
	case errors.Is(err, syscall.EPIPE):
		code = "EPIPE"
	default:
		var dns *net.DNSError
		if errors.As(err, &dns) && dns.IsTemporary {
			code = "EAI_AGAIN"
		}
	}
	f := modelservice.BuiltinNetworkFailure(code, "", nil)
	var detail string
	var dns *net.DNSError
	var certificate x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var tlsRecord tls.RecordHeaderError
	var timeout net.Error
	switch {
	case errors.As(err, &certificate):
		detail = "TLS certificate authority is not trusted"
	case errors.As(err, &hostname):
		detail = "TLS certificate hostname mismatch"
	case errors.As(err, &invalid):
		detail = "TLS certificate validation failed"
	case errors.As(err, &tlsRecord):
		detail = "TLS handshake did not receive a TLS record"
	case errors.As(err, &dns):
		if dns.IsNotFound {
			detail = "DNS hostname not found"
		} else {
			detail = "DNS lookup failed"
		}
	case errors.As(err, &timeout) && timeout.Timeout():
		detail = "Network operation timed out"
	case errors.Is(err, io.ErrUnexpectedEOF):
		detail = "Unexpected end of response body"
	case errors.Is(err, io.EOF):
		detail = "Connection closed before a response was received"
	}
	return f.WithUpstream(providerfault.Detail{Message: detail})
}

type imageRetry struct{ request Request }

func (*imageRetry) Error() string { return "native_image_retry" }
