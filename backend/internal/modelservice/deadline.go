package modelservice

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/scheduler"
)

type Timer = scheduler.Timer
type Clock interface {
	Now() float64
	AfterFunc(delayMS float64, callback func()) Timer
}
type progressKey struct{}

// progressDeadline retains parent cancellation when meaningful native content
// stops both provider and role timers. Dispose removes timers but does not abort
// contexts captured by an executor or an opaque continuation owner.
type progressDeadline struct {
	context.Context
	cancel           context.CancelCauseFunc
	mu               sync.Mutex
	timer            Timer
	stopped          bool
	disposed         bool
	stopParent       func() bool
	parent           context.Context
	diagnosticsUntil time.Time
}

// StartProbeDeadline mirrors the administrative operation's outer deadline;
// native meaningful first content stops it through the same progress chain.
func (p *Policy) StartProbeDeadline(ctx context.Context, ms float64) (context.Context, func()) {
	deadline := newDeadline(ctx, ms, "probe_timeout", p.clock)
	return deadline.Context, deadline.Close
}

func newDeadline(parent context.Context, ms float64, code string, clock Clock) *progressDeadline {
	return newDeadlineWithTimeout(parent, ms, code, clock, nil)
}

// onTimeout runs under mu only when this timer wins cancellation. Role result
// settlement uses the same lock, so the first settled outcome cannot be replaced
// by a later parent abort or by a nondeterministic select of ready channels.
func newDeadlineWithTimeout(parent context.Context, ms float64, code string, clock Clock, onTimeout func(error)) *progressDeadline {
	ctx, cancel := context.WithCancelCause(parent)
	d := &progressDeadline{Context: ctx, cancel: cancel, parent: parent, diagnosticsUntil: time.Now().Add(time.Duration(ms * float64(time.Millisecond)))}
	d.Context = context.WithValue(ctx, progressKey{}, d)
	d.mu.Lock()
	d.timer = clock.AfterFunc(ms, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.stopped && !d.disposed {
			cause := NewError(code, nil, false)
			d.cancel(cause)
			// Context cause preserves the first cancellation, including a parent
			// cancellation that won while this timer was entering its callback.
			if context.Cause(d.Context) == cause && onTimeout != nil {
				onTimeout(cause)
			}
		}
	})
	d.mu.Unlock()
	d.stopParent = context.AfterFunc(parent, d.Dispose)
	if parent.Err() != nil {
		d.Dispose()
	}
	return d
}

// DiagnosticReadBudget is only used after receipt of HTTP rejection headers.
// A short role/attempt deadline (or time already spent connecting) must not
// be consumed by an optional slow error body and mask the actual HTTP status.
// Leave half of even the nearest deadline for settlement. A stopped progress
// timer can only shorten diagnostics; it never changes the real policy.
func DiagnosticReadBudget(ctx context.Context, limit time.Duration) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)/2)
	}
	for d, ok := ctx.Value(progressKey{}).(*progressDeadline); ok; d, ok = d.parent.Value(progressKey{}).(*progressDeadline) {
		limit = min(limit, time.Until(d.diagnosticsUntil)/2)
	}
	if limit < 5*time.Millisecond {
		return 0
	}
	return limit
}
func (d *progressDeadline) Progress() {
	d.mu.Lock()
	if d.disposed || d.Err() != nil {
		d.mu.Unlock()
		return
	}
	d.stopped = true
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.mu.Unlock()
	if p, ok := d.parent.Value(progressKey{}).(*progressDeadline); ok {
		p.Progress()
	}
}
func (d *progressDeadline) disposeLocked() {
	d.disposed = true
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
}
func (d *progressDeadline) Dispose() {
	d.mu.Lock()
	d.disposeLocked()
	d.mu.Unlock()
	// stopParent is assigned once during construction. Parent callbacks only
	// dispose the timer; callers detach their callback separately with Close.
}
func (d *progressDeadline) Close() {
	d.Dispose()
	if d.stopParent != nil {
		d.stopParent()
	}
}
func waitRetry(ctx context.Context, ms float64, clock Clock) error {
	if ctx.Err() != nil {
		return cancelled(context.Cause(ctx))
	}
	if math.IsNaN(ms) || math.IsInf(ms, 0) {
		ms = 10000
	} else {
		ms = math.Min(10000, math.Max(0, ms))
	}
	done := make(chan struct{})
	timer := clock.AfterFunc(ms, func() { close(done) })
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return cancelled(context.Cause(ctx))
	}
	return nil
}
