package externaladapter

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

const projectedRecall = `{"type":"recall","peer":{"kind":"group","id":"fixture-group"},"message":"fixture-message"}`
const projectedMessage = `{"type":"message","peer":{"kind":"group","id":"fixture-group"},"message":"fixture-message","sender":"sender","sentAt":"2026-12-15T00:00:00Z","text":"ordinary fixture"}`

func TestExternalRecallLifetimeIsAdmittedAndBounded(t *testing.T) {
	type receiptKey struct{}
	for _, scenario := range []string{"peer-cancel-before-admission", "transport-stop-before-admission", "accepted-recall", "ordinary-message", "genuine-recall-error"} {
		t.Run(scenario, func(t *testing.T) {
			wait, abortPeer := context.WithCancel(context.WithValue(t.Context(), receiptKey{}, "synthetic-correlation"))
			defer abortPeer()
			life, stop := context.WithCancel(t.Context())
			defer stop()
			visits := 0
			s := &httpSession{life: life, profile: httpProfile{scope: scope{adapter: "synthetic-adapter", account: "synthetic-account"}},
				call: func(context.Context, context.Context, []byte) ([]byte, error) {
					if scenario == "ordinary-message" {
						return []byte(projectedMessage), nil
					}
					if scenario == "peer-cancel-before-admission" {
						abortPeer()
					}
					if scenario == "transport-stop-before-admission" {
						stop()
					}
					return []byte(projectedRecall), nil
				},
				source: sourcePorts{recall: func(ctx context.Context, scene dispatch.SceneRef, id string) error {
					visits++
					if scenario != "accepted-recall" && scenario != "genuine-recall-error" {
						t.Fatalf("unadmitted recall: %s", scenario)
					}
					if ctx.Value(receiptKey{}) != "synthetic-correlation" || id != messageID(scene, "fixture-message") {
						t.Fatal("lost admitted context")
					}
					deadline, ok := ctx.Deadline()
					if remaining := time.Until(deadline); !ok || remaining <= 0 || remaining > 30*time.Second {
						t.Fatal("missing owner deadline", deadline)
					}
					abortPeer()
					stop()
					if ctx.Err() != nil {
						t.Fatal("admitted recall inherits a disconnected owner", ctx.Err())
					}
					if scenario == "genuine-recall-error" {
						return errors.New("synthetic_write_failure")
					}
					return nil
				}, ingest: func(ctx context.Context, _ *botruntime.Adapter, _ dispatch.SceneRef, _ *jsjson.Object) error {
					visits++
					if scenario != "ordinary-message" {
						t.Fatal("unexpected ordinary ingest")
					}
					abortPeer()
					if !errors.Is(ctx.Err(), context.Canceled) {
						t.Fatal("ordinary ingress lost caller cancellation", ctx.Err())
					}
					return ctx.Err()
				}},
			}
			code := s.receiveEvent(wait, []byte("{}"))
			expect, n := http.StatusServiceUnavailable, 1
			switch scenario {
			case "peer-cancel-before-admission":
				expect, n = http.StatusUnprocessableEntity, 0
			case "transport-stop-before-admission":
				n = 0
			case "accepted-recall":
				expect = http.StatusNoContent
			}
			if code != expect || visits != n {
				t.Fatalf("status=%d visits=%d, want %d/%d", code, visits, expect, n)
			}
		})
	}
}

// A synthetic handler invocation exercises the actual transport work counter.
// Its recall callback has no filesystem, database, socket, or plugin owner.
func TestExternalAcceptedRecallTransportDrain(t *testing.T) {
	life, stop := context.WithCancel(t.Context())
	defer stop()
	peer, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	seen := make(chan context.Context, 1)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	s := &httpSession{
		life:    life,
		profile: httpProfile{scope: scope{adapter: "synthetic", account: "synthetic"}, key: []byte("local-test-key")},
		call:    func(context.Context, context.Context, []byte) ([]byte, error) { return []byte(projectedRecall), nil },
		source: sourcePorts{recall: func(ctx context.Context, _ dispatch.SceneRef, _ string) error {
			seen <- ctx
			<-release
			return ctx.Err()
		}},
	}
	raw := []byte("{}")
	req := httptest.NewRequest(http.MethodPost, "/event", bytes.NewReader(raw)).WithContext(peer)
	req.Header.Set(signatureHeader, hex.EncodeToString(sign(s.profile.key, "event", raw)))
	response := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		s.receive(w, req)
		response <- w.Code
	}()
	var accepted context.Context
	select {
	case accepted = <-seen:
	case <-time.After(time.Second):
		t.Fatal("synthetic operation not admitted")
	}
	disconnect()
	stop()
	s.work.Seal()
	short, expire := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer expire()
	if e := s.work.Wait(short); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("released transport work before recall physically returned", e)
	}
	if accepted.Err() != nil {
		t.Fatal("accepted task lost owner context", accepted.Err())
	}
	close(release)
	select {
	case code := <-response:
		if code != http.StatusNoContent {
			t.Fatal(code)
		}
	case <-time.After(time.Second):
		t.Fatal("admitted callback did not return")
	}
	if e := s.work.Wait(t.Context()); e != nil {
		t.Fatal(e)
	}
}
