// Package mediatasks owns the physical lifetime of admitted media work.
// Admission policy and scheduling belong to the producer, not this registry.
package mediatasks

import (
	"context"
	"errors"
	"slices"
	"sync"
)

var ErrClosed = errors.New("media_tasks_closed")
var ErrRunRequired = errors.New("media_task_run_required")

// ErrPanicked diagnoses a failed callback without exposing its potentially
// sensitive panic payload. Producers observe this through Task.Wait.
var ErrPanicked = errors.New("media_task_panicked")

// Owner must be shared by all media producers belonging to one engine. Its zero
// value is ready to use. Do not copy an Owner after first use.
type Owner struct {
	mu      sync.Mutex
	index   map[messageKey][]*Task
	closed  bool
	drained chan struct{}
}

// Scene and message IDs are opaque; neither may act as a key delimiter.
type messageKey struct{ scene, message string }

// Task completes only after run and its deferred cleanup return. A producer must
// not detach work from run: scheduler waiting, processing, and cleanup all belong
// inside that callback. The callback must cooperate with context cancellation.
type Task struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func New() *Owner                     { return &Owner{} }
func (t *Task) Done() <-chan struct{} { return t.done }
func (t *Task) Wait(ctx context.Context) error {
	select {
	case <-t.done:
		return t.err
	default:
	}
	select {
	case <-t.done:
		return t.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Accept registers before launching run. Multiple media items in a single
// message can overlap. Each retains its own cancellation and completion.
// No media parsing, personalization policy, fetching, or scheduling occurs here.
func (o *Owner) Accept(sceneID, messageID string, run func(context.Context) error) (*Task, error) {
	if run == nil {
		return nil, ErrRunRequired
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil, ErrClosed
	}
	if o.index == nil {
		o.index = make(map[messageKey][]*Task)
	}
	ctx, cancel := context.WithCancel(context.Background())
	task := &Task{cancel: cancel, done: make(chan struct{})}
	key := messageKey{sceneID, messageID}
	o.index[key] = append(o.index[key], task)
	go func() {
		defer func() {
			if recover() != nil {
				task.err = ErrPanicked
			}
			cancel()
			o.mu.Lock()
			tasks := o.index[key]
			if len(tasks) == 1 {
				delete(o.index, key)
			} else {
				i := slices.Index(tasks, task)
				o.index[key] = slices.Delete(tasks, i, i+1)
			}
			close(task.done)
			if o.closed && len(o.index) == 0 {
				close(o.drained)
			}
			o.mu.Unlock()
		}()
		task.err = run(ctx)
	}()
	return task, nil
}

// CancelMessage aborts all work admitted for this message before edit/recall.
// Never propagate cancellation through arbitrary context trees under the lock.
func (o *Owner) CancelMessage(sceneID, messageID string) {
	o.mu.Lock()
	tasks := slices.Clone(o.index[messageKey{sceneID, messageID}])
	o.mu.Unlock()
	cancelTasks(tasks)
}

func (o *Owner) CancelScene(sceneID string) {
	o.mu.Lock()
	var tasks []*Task
	for key, group := range o.index {
		if key.scene == sceneID {
			tasks = append(tasks, group...)
		}
	}
	o.mu.Unlock()
	cancelTasks(tasks)
}

func cancelTasks(tasks []*Task) {
	for _, task := range tasks {
		task.cancel()
	}
}

// Close seals admission and signals every physical job. It is idempotent and
// does not wait for callbacks or cleanup.
func (o *Owner) Close() {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return
	}
	o.closed = true
	o.drained = make(chan struct{})
	var tasks []*Task
	for _, group := range o.index {
		tasks = append(tasks, group...)
	}
	if len(o.index) == 0 {
		close(o.drained)
	}
	o.mu.Unlock()
	cancelTasks(tasks)
}

// CloseAndWait joins all physical jobs, including overlapping media tasks.
// A timeout does not release ownership; later calls resume waiting for cleanup.
// Callback errors belong to Task.Wait, not shutdown. No callback runs under mu.
func (o *Owner) CloseAndWait(ctx context.Context) error {
	o.Close()
	o.mu.Lock()
	drained := o.drained
	o.mu.Unlock()
	select {
	case <-drained:
		return nil
	default:
	}
	select {
	case <-drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
