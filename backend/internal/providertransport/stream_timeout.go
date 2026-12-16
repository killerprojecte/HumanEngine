package providertransport

import (
	"context"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
)

// First output ends the provider and stage timers. Native SSE reads then own
// a sliding inactivity deadline and an independent limit for endless trickles.
// Only cancel this HTTP exchange: closing the body, settling the reservation
// and releasing the physical scheduler slot remain the request owner's work.
type streamWatch struct {
	cancel                context.CancelCauseFunc
	idle                  time.Duration
	idleTimer, totalTimer *time.Timer
}

type streamTimeout string

func (s streamTimeout) Error() string { return string(s) }

func (w *streamWatch) progress() {
	if w.idleTimer != nil {
		w.idleTimer.Reset(w.idle)
		return
	}
	if w.idle == 0 {
		w.idle = 30 * time.Second // Direct Client calls without a model policy.
	}
	// A short first-token target is not a reasonable inter-token deadline:
	// relays can buffer several seconds between two valid chunks.
	w.idle = max(w.idle, 5*time.Second)
	cancel := w.cancel
	w.idleTimer = time.AfterFunc(w.idle, func() { cancel(streamTimeout("provider_stream_idle_timeout")) })
	w.totalTimer = time.AfterFunc(30*time.Minute, func() { cancel(streamTimeout("provider_stream_total_timeout")) })
}

func (w *streamWatch) finish(ctx context.Context, err error) error {
	// Freeze the winning cause before disarming the timers. A callback already
	// dispatched by the runtime cannot change a completed read.
	w.cancel(nil)
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.totalTimer.Stop()
	}
	if timeout, ok := context.Cause(ctx).(streamTimeout); ok {
		if failure, ok := err.(*providerwire.StreamError); ok {
			failure.Code = timeout.Error()
			return failure
		}
		return &providerwire.StreamError{Message: "provider_stream_error", Code: timeout.Error()}
	}
	return err
}
