package experienceservice

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/mattn/go-sqlite3"
)

type experienceTransition struct{ scene, id string }

// HTTPListLifecycle commits changes discovered by a published GET, outside
// its request context. The stored policy/trial is the source of truth: a
// later GET can discover still-due work after a restart. Idle instances do
// not poll the writer or scan unrelated scenes.
type HTTPListLifecycle struct {
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}
	mu     sync.Mutex
	due    map[experienceTransition]struct{}
}

// StartHTTPListLifecycle is called once during application composition before
// publishing the service. The application joins it before closing storage.
func (s *Service) StartHTTPListLifecycle(report func(error)) *HTTPListLifecycle {
	ctx, cancel := context.WithCancel(context.Background())
	w := &HTTPListLifecycle{cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), due: make(map[experienceTransition]struct{})}
	s.lifecycle = w
	go w.run(ctx, s, report)
	return w
}

func (w *HTTPListLifecycle) enqueue(due []experienceTransition) {
	w.mu.Lock()
	for _, item := range due {
		w.due[item] = struct{}{}
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *HTTPListLifecycle) run(ctx context.Context, s *Service, report func(error)) {
	defer close(w.done)
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		}
		w.mu.Lock()
		batch := w.due
		w.due = make(map[experienceTransition]struct{})
		w.mu.Unlock()
		for item := range batch {
			if ctx.Err() != nil {
				return
			}
			err := s.run(ctx, func(c *call) {
				if !c.enabled(Context{SceneID: item.scene}) {
					return
				}
				p := c.policy(item.id)
				if p == nil || p.SceneID != item.scene {
					return
				}
				c.expire(*p)
				c.suspendInvalidActive(*p)
			})
			if err == nil {
				delete(batch, item)
				continue
			}
			if ctx.Err() != nil {
				return
			}
			report(err)
			var native sqlite3.Error
			if !errors.As(err, &native) || (native.Code != sqlite3.ErrBusy && native.Code != sqlite3.ErrLocked) {
				delete(batch, item)
			}
		}
		if len(batch) == 0 {
			continue
		}
		// Re-read on retry; another writer may already have applied the transition.
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		w.mu.Lock()
		maps.Copy(w.due, batch)
		w.mu.Unlock()
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

func (w *HTTPListLifecycle) CloseAndWait(ctx context.Context) error {
	w.cancel()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
