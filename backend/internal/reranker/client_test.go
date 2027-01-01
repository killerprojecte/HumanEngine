package reranker

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"testing"
)

func TestClientBlocksPrivateLoopbackMetadataAndRedirects(t *testing.T) {
	for _, tc := range []struct {
		name     string
		endpoint string
		dns      []string
		status   int
		wantCode string
	}{
		{"loopback-literal", "http://127.0.0.1:8000/v1/rerank", nil, 200, CodeAddressNotPublic},
		{"rfc1918-literal", "https://10.0.0.8/v1/rerank", nil, 200, CodeAddressNotPublic},
		{"link-local-metadata", "http://169.254.169.254/latest/meta-data", nil, 200, CodeAddressNotPublic},
		{"azure-wireserver", "http://168.63.129.16/rerank", nil, 200, CodeAddressNotPublic},
		{"mixed-dns-rebinding", "https://rerank.example.com/v1/rerank", []string{"8.8.8.8", "127.0.0.1"}, 200, CodeAddressNotPublic},
		{"ipv4-mapped-ipv6", "https://rerank.example.com/v1/rerank", []string{"::ffff:8.8.8.8"}, 200, CodeAddressNotPublic},
		{"credential-in-url", "https://user:secret@rerank.example.com/v1/rerank", []string{"8.8.8.8"}, 200, CodeInvalidURL},
		{"query-in-url", "https://rerank.example.com/v1/rerank?leak=1", []string{"8.8.8.8"}, 200, CodeInvalidURL},
		{"file-scheme", "file:///etc/passwd", nil, 200, CodeInvalidURL},
		{"redirect-rejected", "http://rerank.example.com/v1/rerank", []string{"8.8.8.8"}, 302, CodeRedirectNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialed := false
			client := &Client{
				Lookup: func(_ context.Context, _ string) ([]netip.Addr, error) {
					out := make([]netip.Addr, 0, len(tc.dns))
					for _, raw := range tc.dns {
						out = append(out, netip.MustParseAddr(raw))
					}
					return out, nil
				},
				Dial: func(_ context.Context, network, address string) (net.Conn, error) {
					dialed = true
					if address != "8.8.8.8:80" {
						t.Fatalf("unexpected pinned dial target %s %s", network, address)
					}
					cConn, sConn := net.Pipe()
					go func() {
						defer sConn.Close()
						_, _ = http.ReadRequest(bufio.NewReader(sConn))
						if tc.status == 302 {
							fmt.Fprint(sConn, "HTTP/1.1 302 Found\r\nLocation: http://127.0.0.1/admin\r\nContent-Length: 0\r\n\r\n")
						}
					}()
					return cConn, nil
				},
			}
			report := client.Probe(context.Background(), tc.endpoint, "sk-test", "bge-reranker", 1500)
			if report.OK || report.Code != tc.wantCode {
				t.Fatalf("probe = %+v, want code %q", report, tc.wantCode)
			}
			if tc.wantCode != CodeRedirectNotSupported && dialed {
				t.Fatalf("SSRF guard allowed socket dial for %s", tc.name)
			}
		})
	}
}

func TestClientParsesPinnedPublicScoresAndNormalizesLogits(t *testing.T) {
	client := &Client{
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != "rerank.example.com" {
				t.Fatalf("unexpected host %q", host)
			}
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		},
		Dial: func(_ context.Context, network, address string) (net.Conn, error) {
			if network != "tcp4" || address != "8.8.8.8:80" {
				t.Fatalf("unexpected dial %s %s", network, address)
			}
			cConn, sConn := net.Pipe()
			go func() {
				defer sConn.Close()
				req, err := http.ReadRequest(bufio.NewReader(sConn))
				if err != nil || req.Header.Get("Authorization") != "Bearer sk-live" {
					t.Errorf("invalid request: %v", err)
					return
				}
				body := `{"results":[{"index":1,"relevance_score":0.92},{"index":0,"relevance_score":-2.0}]}`
				fmt.Fprintf(sConn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
			}()
			return cConn, nil
		},
	}
	scores, status, err := client.Score(context.Background(), ScoreRequest{
		Endpoint:  "http://rerank.example.com/v1/rerank",
		APIKey:    "sk-live",
		Model:     "BAAI/bge-reranker-v2-m3",
		Query:     "猫过敏",
		Documents: []string{"喜欢喝咖啡", "对猫咪严重过敏"},
		TopN:      2,
		TimeoutMS: 2000,
	})
	if err != nil || status != 200 || len(scores) != 2 {
		t.Fatalf("scores=%v status=%d err=%v", scores, status, err)
	}
	if scores[1] != 0.92 || scores[0] <= 0 || scores[0] >= 0.2 {
		t.Fatalf("unexpected normalized scores: %v", scores)
	}
}
