package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// Hold the physical stdin.Write, not just a guest callback. A real JS worker
// can ignore an abort and still leave the control process's pipe writable.
type pausedPipe struct {
	frames chan []byte
	resume chan struct{}
	once   sync.Once
}

func (p *pausedPipe) Write(b []byte) (int, error) {
	p.frames <- b
	<-p.resume
	return len(b), nil
}
func (p *pausedPipe) Close() error {
	p.once.Do(func() { close(p.resume) })
	return nil
}

func blockedNodePipe(t *testing.T) (*nodeProcess, *pausedPipe) {
	t.Helper()
	w := &pausedPipe{frames: make(chan []byte, 8), resume: make(chan struct{})}
	p := newNodeProcess(w)
	go p.writeLoop()
	t.Cleanup(func() {
		p.stopWrites(io.ErrClosedPipe, false)
		_ = w.Close()
		select {
		case <-p.writerDone:
		case <-time.After(3 * time.Second):
			t.Error("writer did not drain")
		}
	})
	return p, w
}

func (w *pausedPipe) frame(t *testing.T, want string) string {
	t.Helper()
	select {
	case b := <-w.frames:
		var m struct{ Op, ID, InvocationID, Plugin string }
		if err := json.Unmarshal(b, &m); err != nil || m.Op != want || m.Plugin != "fixture:1" {
			t.Fatalf("bad frame: op=%q plugin=%q, err=%v", m.Op, m.Plugin, err)
		}
		if want == "cancel_invoke" {
			return m.InvocationID
		}
		return m.ID
	case <-time.After(3 * time.Second):
		t.Fatalf("missing %s frame", want)
		return ""
	}
}

func TestNodePipeWithdrawsQueuedInvocationsBeforeWrite(t *testing.T) {
	p, w := blockedNodePipe(t)
	if err := p.notify(map[string]any{"op": "adapter_response", "plugin": "fixture:1"}); err != nil {
		t.Fatal(err)
	}
	w.frame(t, "adapter_response")
	data := strings.Repeat("a", 64<<10)
	for range 128 {
		ctx, cancel := context.WithCancel(t.Context())
		slot, err := p.reserve(ctx, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		c, err := slot.begin(map[string]any{"op": "invoke", "plugin": "fixture:1", "args": data})
		cancel()
		if err != nil {
			slot.release()
			t.Fatal(err)
		}
		if _, err = c.wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err = c.cancelInvocation(); err != nil || !c.unsent() {
			t.Fatal("stale queued action", err)
		}
	}
	p.mu.Lock()
	count, waiters := p.writeQueue.Len(), len(p.pending)
	p.mu.Unlock()
	if count != 0 || waiters != 0 || len(p.writeSlot) != 0 {
		t.Fatal("cancelled payloads retained", count, waiters)
	}
	t.Logf("128x64KiB cancelled while pipe held: queued=%d, pending=%d", count, waiters)
	lease, cancel := context.WithCancel(t.Context())
	slot, err := p.reserve(t.Context(), lease.Done())
	if err != nil {
		t.Fatal(err)
	}
	defer slot.release()
	call, err := slot.begin(map[string]any{"op": "invoke_adapter", "plugin": "fixture:1"})
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = call.wait(t.Context()); !errors.Is(err, ErrNotLoaded) || !call.unsent() {
		t.Fatal("retired queued invocation", err)
	}
	if err = p.control(map[string]any{"op": "retire", "plugin": "fixture:1"}); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	w.frame(t, "retire")
}

func TestNodePipeStartedInvocationCancelsWithoutWaitingForControlAck(t *testing.T) {
	p, w := blockedNodePipe(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { _, err := p.call(ctx, map[string]any{"op": "invoke", "plugin": "fixture:1"}); finished <- err }()
	id := w.frame(t, "invoke")
	cancel()
	if err := awaitRPC(t, finished); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled call hung or succeeded", err)
	}
	if len(p.writeSlot) != 1 {
		t.Fatal("physical write not retained")
	}
	stopped, retire := context.WithCancel(t.Context())
	retire()
	if _, err := p.reserve(t.Context(), stopped.Done()); !errors.Is(err, ErrNotLoaded) {
		t.Fatal("blocked generation admitted", err)
	}
	if err := p.control(map[string]any{"op": "release_continuation", "plugin": "fixture:1", "invocationId": id}); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	count, waiters := p.writeQueue.Len(), len(p.pending)
	p.mu.Unlock()
	if count != 2 || waiters != 0 {
		t.Fatal("lost control or retained ack listener", count, waiters)
	}
	_ = w.Close()
	if target := w.frame(t, "cancel_invoke"); target != id {
		t.Fatalf("cancelled %s, want %s", target, id)
	}
	w.frame(t, "release_continuation")
}

func TestNodePipeStopJoinsActualWriter(t *testing.T) {
	p, w := blockedNodePipe(t)
	if err := p.notify(map[string]any{"op": "adapter_response", "plugin": "fixture:1"}); err != nil {
		t.Fatal(err)
	}
	w.frame(t, "adapter_response")
	p.stopWrites(io.ErrClosedPipe, false)
	select {
	case <-p.writerDone:
		t.Fatal("writer exited while Write still blocked")
	default:
	}
	if err := p.notify(map[string]any{"op": "adapter_response"}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("accepted after shutdown", err)
	}
	_ = w.Close()
	awaitRPC(t, p.writerDone)
}

func TestNodePipeAdmissionPrefersCancelledThenRetiredOwner(t *testing.T) {
	p := newNodeProcess(nil)
	close(p.writerDone)
	retired := make(chan struct{})
	close(retired)
	for range 100 {
		slot, err := p.reserve(t.Context(), retired)
		if err != ErrNotLoaded || slot.process != nil || len(p.writeSlot) != 0 {
			t.Fatalf("retired owner: %v %v slots=%d", slot.process != nil, err, len(p.writeSlot))
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if slot, err := p.reserve(ctx, retired); err != context.Canceled || slot.process != nil {
		t.Fatalf("already cancelled owner: %v %v", slot.process != nil, err)
	}
}
