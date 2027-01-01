// Package reranker implements an SSRF-safe cross-encoder reranking client and
// recovery-authority-backed configuration store.
package reranker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/pinnedhop"
	"github.com/killerprojecte/HumanEngine/backend/internal/publicip"
	whatwg "github.com/nlnwa/whatwg-url/url"
)

const (
	maxHeaderBytes   = 16 * 1024
	maxResponseBytes = 256 * 1024
	maxDocuments     = 32
	maxDocRunes      = 1200
)

// Fixed diagnostic codes; raw transport errors are never echoed to HTTP callers.
const (
	CodeOK                   = "ok"
	CodeDisabled             = "reranker_disabled"
	CodeInvalidURL           = "reranker_invalid_url"
	CodeAddressNotPublic     = "reranker_address_not_public"
	CodeRedirectNotSupported = "reranker_redirect_not_supported"
	CodeTimeout              = "reranker_timeout"
	CodeCancelled            = "reranker_cancelled"
	CodeUpstreamStatus       = "reranker_upstream_status"
	CodeInvalidResponse      = "reranker_invalid_response"
	CodeRequestFailed        = "reranker_request_failed"
)

type CodedError struct {
	Code   string
	Status int
}

func (e *CodedError) Error() string { return e.Code }

func ErrorCode(err error) (string, int) {
	if err == nil {
		return CodeOK, http.StatusOK
	}
	var coded *CodedError
	if errors.As(err, &coded) && coded != nil {
		return coded.Code, coded.Status
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeTimeout, 0
	}
	if errors.Is(err, context.Canceled) {
		return CodeCancelled, 0
	}
	return CodeRequestFailed, 0
}

// Client executes single-hop, DNS-pinned HTTP/1.1 POST requests to a public
// cross-encoder rerank endpoint (Cohere / Jina / vLLM / BGE / SiliconFlow compatible).
type Client struct {
	Lookup func(context.Context, string) ([]netip.Addr, error)
	Dial   func(context.Context, string, string) (net.Conn, error)
	TLS    *tls.Config
}

type ScoreRequest struct {
	Endpoint  string
	APIKey    string
	Model     string
	Query     string
	Documents []string
	TopN      int
	TimeoutMS int
}

type ProbeReport struct {
	OK        bool   `json:"ok"`
	Status    int    `json:"status"`
	Code      string `json:"code"`
	LatencyMS int64  `json:"latencyMs"`
}

func ValidateEndpoint(raw string) (*whatwg.Url, *url.URL, string, error) {
	trimmed := strings.TrimSpace(raw)
	text, err := jsjson.UTF8Text(trimmed)
	if err != nil || text == "" {
		return nil, nil, "", &CodedError{Code: CodeInvalidURL}
	}
	units, err := jsjson.UTF16Len(text)
	if err != nil || units > 2048 {
		return nil, nil, "", &CodedError{Code: CodeInvalidURL}
	}
	u, err := whatwg.Parse(text)
	if err != nil || (u.Protocol() != "https:" && u.Protocol() != "http:") ||
		u.Username() != "" || u.Password() != "" || u.Search() != "" || u.Hash() != "" {
		return nil, nil, "", &CodedError{Code: CodeInvalidURL}
	}
	rawPath := u.Pathname()
	unescaped, err := url.PathUnescape(rawPath)
	if err != nil {
		return nil, nil, "", &CodedError{Code: CodeInvalidURL}
	}
	reqURL := &url.URL{Path: unescaped, RawPath: rawPath}
	if reqURL.EscapedPath() != rawPath {
		return nil, nil, "", &CodedError{Code: CodeInvalidURL}
	}
	hostname := strings.Trim(u.Hostname(), "[]")
	if hostname == "" {
		return nil, nil, "", &CodedError{Code: CodeInvalidURL}
	}
	return u, reqURL, hostname, nil
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

func (c *Client) resolvePublicIP(ctx context.Context, hostname string) (netip.Addr, error) {
	if ip, err := netip.ParseAddr(hostname); err == nil {
		return selectPublicAddress([]netip.Addr{ip})
	}
	dnsCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	lookup := c.Lookup
	if lookup == nil {
		lookup = func(qctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(qctx, "ip", host)
		}
	}
	addrs, err := lookup(dnsCtx, hostname)
	if err != nil {
		if ctx.Err() != nil {
			return netip.Addr{}, &CodedError{Code: CodeCancelled}
		}
		if dnsCtx.Err() != nil {
			return netip.Addr{}, &CodedError{Code: CodeTimeout}
		}
		return netip.Addr{}, &CodedError{Code: CodeRequestFailed}
	}
	return selectPublicAddress(addrs)
}

func selectPublicAddress(addresses []netip.Addr) (netip.Addr, error) {
	var chosen netip.Addr
	for _, addr := range addresses {
		if !addr.IsValid() || addr.Is4In6() || !publicip.Allowed(addr) {
			return netip.Addr{}, &CodedError{Code: CodeAddressNotPublic}
		}
		if !chosen.IsValid() || (addr.Is4() && !chosen.Is4()) {
			chosen = addr
		}
	}
	if !chosen.IsValid() {
		return netip.Addr{}, &CodedError{Code: CodeAddressNotPublic}
	}
	return chosen, nil
}

// Score sends bounded, already-authorized document texts to the configured public
// cross-encoder endpoint and returns normalized [0,1] scores aligned by document index.
func (c *Client) Score(ctx context.Context, req ScoreRequest) ([]float64, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, &CodedError{Code: CodeCancelled}
	}
	if len(req.Documents) == 0 {
		return nil, http.StatusOK, nil
	}
	u, reqURL, hostname, err := ValidateEndpoint(req.Endpoint)
	if err != nil {
		return nil, 0, err
	}
	timeout := time.Duration(req.TimeoutMS) * time.Millisecond
	if timeout < 200*time.Millisecond || timeout > 15*time.Second {
		timeout = 2500 * time.Millisecond
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	docs := req.Documents
	if len(docs) > maxDocuments {
		docs = docs[:maxDocuments]
	}
	trimmedDocs := make([]string, len(docs))
	for i, d := range docs {
		trimmedDocs[i] = truncateRunes(d, maxDocRunes)
	}
	topN := req.TopN
	if topN <= 0 || topN > len(trimmedDocs) {
		topN = len(trimmedDocs)
	}
	payload := map[string]any{
		"model":     strings.TrimSpace(req.Model),
		"query":     truncateRunes(req.Query, maxDocRunes),
		"documents": trimmedDocs,
		"top_n":     topN,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, &CodedError{Code: CodeRequestFailed}
	}

	ip, err := c.resolvePublicIP(callCtx, hostname)
	if err != nil {
		return nil, 0, err
	}
	secure := u.Protocol() == "https:"
	family := 6
	if ip.Is4() {
		family = 4
	}
	port := u.Port()
	if port == "" {
		if secure {
			port = "443"
		} else {
			port = "80"
		}
	}
	conn, _, finish, err := pinnedhop.Open(callCtx, c.Dial, c.TLS, family, ip.String(), port, hostname, secure)
	if err != nil {
		return nil, 0, classifyTransportErr(ctx, callCtx)
	}
	defer finish()

	httpReq := &http.Request{
		Method:        http.MethodPost,
		Host:          u.Host(),
		URL:           reqURL,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        make(http.Header, 4),
		Body:          io.NopCloser(bytes.NewReader(bodyBytes)),
		ContentLength: int64(len(bodyBytes)),
		Close:         true,
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "HumanEngine-Reranker/2.0")
	if key := strings.TrimSpace(req.APIKey); key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	if err := httpReq.Write(conn); err != nil {
		return nil, 0, classifyTransportErr(ctx, callCtx)
	}

	limit := &io.LimitedReader{R: conn, N: maxHeaderBytes}
	reader := bufio.NewReader(limit)
	var resp *http.Response
	for {
		resp, err = http.ReadResponse(reader, httpReq)
		if err != nil {
			return nil, 0, classifyTransportErr(ctx, callCtx)
		}
		if resp.StatusCode < 100 || resp.StatusCode >= 200 || resp.StatusCode == http.StatusSwitchingProtocols {
			break
		}
		limit.N = maxHeaderBytes - int64(reader.Buffered())
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, resp.StatusCode, &CodedError{Code: CodeRedirectNotSupported, Status: resp.StatusCode}
	case resp.StatusCode != http.StatusOK:
		return nil, resp.StatusCode, &CodedError{Code: CodeUpstreamStatus, Status: resp.StatusCode}
	}
	if resp.ContentLength > maxResponseBytes {
		return nil, resp.StatusCode, &CodedError{Code: CodeInvalidResponse, Status: resp.StatusCode}
	}
	limit.N = math.MaxInt64
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || callCtx.Err() != nil {
		return nil, resp.StatusCode, classifyTransportErr(ctx, callCtx)
	}
	if len(rawResp) == 0 || len(rawResp) > maxResponseBytes {
		return nil, resp.StatusCode, &CodedError{Code: CodeInvalidResponse, Status: resp.StatusCode}
	}
	scores, err := parseRerankScores(rawResp, len(trimmedDocs))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return scores, http.StatusOK, nil
}

func classifyTransportErr(parent, call context.Context) error {
	if parent.Err() != nil {
		return &CodedError{Code: CodeCancelled}
	}
	if errors.Is(call.Err(), context.DeadlineExceeded) {
		return &CodedError{Code: CodeTimeout}
	}
	return &CodedError{Code: CodeRequestFailed}
}

func normalizeRelevanceScore(v float64) (float64, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	if v >= 0 && v <= 1 {
		return v, true
	}
	// Unbounded cross-encoder logits map smoothly into (0, 1) via logistic sigmoid.
	s := 1.0 / (1.0 + math.Exp(-v))
	if math.IsNaN(s) || math.IsInf(s, 0) {
		return 0, false
	}
	return s, true
}

func parseRerankScores(raw []byte, count int) ([]float64, error) {
	var envelope struct {
		Results []struct {
			Index          *int     `json:"index"`
			RelevanceScore *float64 `json:"relevance_score"`
			Score          *float64 `json:"score"`
		} `json:"results"`
		Data []struct {
			Index          *int     `json:"index"`
			RelevanceScore *float64 `json:"relevance_score"`
			Score          *float64 `json:"score"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, &CodedError{Code: CodeInvalidResponse}
	}
	items := envelope.Results
	if len(items) == 0 {
		items = envelope.Data
	}
	if len(items) == 0 {
		return nil, &CodedError{Code: CodeInvalidResponse}
	}
	out := make([]float64, count)
	matched := 0
	for _, item := range items {
		if item.Index == nil || *item.Index < 0 || *item.Index >= count {
			return nil, &CodedError{Code: CodeInvalidResponse}
		}
		rawScore := item.RelevanceScore
		if rawScore == nil {
			rawScore = item.Score
		}
		if rawScore == nil {
			return nil, &CodedError{Code: CodeInvalidResponse}
		}
		norm, ok := normalizeRelevanceScore(*rawScore)
		if !ok {
			return nil, &CodedError{Code: CodeInvalidResponse}
		}
		out[*item.Index] = norm
		matched++
	}
	if matched == 0 {
		return nil, &CodedError{Code: CodeInvalidResponse}
	}
	return out, nil
}

func (c *Client) Probe(ctx context.Context, endpoint, apiKey, model string, timeoutMS int) ProbeReport {
	start := time.Now()
	_, status, err := c.Score(ctx, ScoreRequest{
		Endpoint:  endpoint,
		APIKey:    apiKey,
		Model:     model,
		Query:     "health probe",
		Documents: []string{"health probe document"},
		TopN:      1,
		TimeoutMS: timeoutMS,
	})
	latency := time.Since(start).Milliseconds()
	if latency < 0 {
		latency = 0
	}
	code, codedStatus := ErrorCode(err)
	if status == 0 {
		status = codedStatus
	}
	return ProbeReport{
		OK:        err == nil,
		Status:    status,
		Code:      code,
		LatencyMS: latency,
	}
}
