package onebotwire

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

func TestEchoIndependentOfOrderedIngressAndPhysicalDrain(t *testing.T) {
	for _, dispose := range []bool{false, true} {
		name := "peer_close"
		if dispose {
			name = "dispose"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			first, release, drop := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			seen := make(chan string, 4)
			events := []string{`{"event":"message"}`, `{"event":"edit"}`, `{"event":"recall"}`}
			var connections, actions atomic.Int32
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow()
				connections.Add(1)
				for {
					_, raw, err := c.Read(ctx)
					if err != nil {
						return
					}
					var req struct{ Action, Echo string }
					if json.Unmarshal(raw, &req) != nil {
						return
					}
					if req.Action != "get_login_info" {
						actions.Add(1)
						for _, event := range events {
							if err := c.Write(ctx, websocket.MessageText, []byte(event)); err != nil {
								return
							}
						}
						select {
						case <-first:
						case <-ctx.Done():
							return
						}
					}
					data, _ := json.Marshal(map[string]string{"echo": req.Echo})
					if c.Write(ctx, websocket.MessageText, data) != nil {
						return
					}
					if req.Action != "get_login_info" {
						select {
						case <-drop:
						case <-ctx.Done():
						}
						return
					}
				}
			}))
			defer peer.Close()
			ws := NewWS(WSConfig{URL: "ws" + strings.TrimPrefix(peer.URL, "http"), Timeout: time.Second, Reconnect: 100 * time.Millisecond},
				WSCallbacks{
					Login: func(context.Context, any) error { return nil },
					Reply: func(_ context.Context, _ *jsjson.Object, _, action string) (any, error) { return action, nil },
					Receive: func(_ context.Context, text string) error {
						seen <- text
						if text == events[0] {
							close(first)
							<-release
						}
						return nil
					},
				})
			defer func() {
				unblock()
				cancel()
				if err := ws.CloseAndWait(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			if err := ws.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			got, err := ws.Action(ctx, "send", new(jsjson.Object))
			if err != nil || got != "send" {
				t.Fatalf("held callback delayed echo: %v %v", got, err)
			}
			t.Logf("ACK while ingress held: %s", time.Since(start))
			if len(seen) != 1 || <-seen != events[0] {
				t.Fatal("callback order")
			}
			if dispose {
				wait, stop := context.WithCancel(ctx)
				stop()
				if err := ws.CloseAndWait(wait); !errors.Is(err, context.Canceled) {
					t.Fatalf("early close: %v", err)
				}
				unblock()
				if err := ws.CloseAndWait(ctx); err != nil || len(seen) != 0 {
					t.Fatal("queued work escaped disposal", err)
				}
			} else {
				close(drop)
				for ws.Ready() && ctx.Err() == nil {
					time.Sleep(time.Millisecond)
				}
				if ctx.Err() != nil || ws.Connect(ctx) == nil || connections.Load() != 1 {
					t.Fatal("replacement entered before old ingress drained")
				}
				unblock()
				for _, event := range events[1:] {
					select {
					case got := <-seen:
						if got != event {
							t.Fatalf("received %s, want %s", got, event)
						}
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
				for !ws.Ready() && ctx.Err() == nil {
					time.Sleep(time.Millisecond)
				}
				if ctx.Err() != nil || connections.Load() != 2 {
					t.Fatal("did not reconnect")
				}
			}
			if actions.Load() != 1 {
				t.Fatal("action replayed")
			}
		})
	}
}

func TestIngressBackpressureHonorsCancellation(t *testing.T) {
	q := newIngress()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if !q.enqueue(ctx, strings.Repeat("x", wsFrameBytes)) {
		t.Fatal("first frame rejected")
	}
	cancel()
	if q.enqueue(ctx, "next") || q.bytes.Load() != wsFrameBytes {
		t.Fatal("byte budget or cancellation lost")
	}
	q = newIngress()
	for range cap(q.events) {
		if !q.enqueue(t.Context(), "x") {
			t.Fatal("enqueue failed")
		}
	}
	if q.enqueue(ctx, "y") || q.bytes.Load() != int64(cap(q.events)) {
		t.Fatal("count backpressure failed")
	}
}
