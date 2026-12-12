package onebotwire

import (
	"context"
	"sync/atomic"
)

const wsFrameBytes = 8 * 1024 * 1024

// One producer, one consumer. Buffer a burst of small events, but not a full
// burst of maximum-size media frames. Beyond the existing frame-size budget
// apply transport backpressure, never truncate, reorder or drop a recall.
// There can also be one frame in the reader and one executing in Receive.
type wsIngress struct {
	events chan string
	bytes  atomic.Int64
	space  chan struct{}
	done   chan struct{}
}

func newIngress() *wsIngress {
	return &wsIngress{events: make(chan string, 64), space: make(chan struct{}, 1), done: make(chan struct{})}
}

func (q *wsIngress) enqueue(ctx context.Context, text string) bool {
	n := int64(len(text))
	// A single binary frame may expand upon UTF-8 replacement decoding.
	for used := q.bytes.Load(); used != 0 && used+n > wsFrameBytes; used = q.bytes.Load() {
		select {
		case <-q.space:
		case <-ctx.Done():
			return false
		}
	}
	q.bytes.Add(n)
	select {
	case q.events <- text:
		return true
	case <-ctx.Done():
		q.bytes.Add(-n)
		return false
	}
}

func (q *wsIngress) run(w *WS) {
	defer close(q.done)
	for text := range q.events {
		q.bytes.Add(-int64(len(text)))
		select {
		case q.space <- struct{}{}:
		default:
		}
		if w.life.Err() != nil {
			return
		}
		if err := w.callbacks.Receive(w.life, text); err != nil {
			w.report("invalid_event_or_callback_failed", err)
		}
	}
}
