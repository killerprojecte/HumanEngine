package plugins

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
)

func newNodeProcess(input io.WriteCloser) *nodeProcess {
	return &nodeProcess{
		stdin: input, pending: make(map[string]chan nodeReply), done: make(chan struct{}),
		writeWake: make(chan struct{}, 1), writeSlot: make(chan struct{}, 1), writerDone: make(chan struct{}),
	}
}

// Only the physical pipe write is serialized, not execution or reply waiting.
// A stalled worker must not accumulate encoded requests in the process queue.
// Wait outside lifecycle, then revalidate the exact lease before admission.
// Control frames use the same FIFO but do not compete for the invocation slot:
// a callback response or an unload must still be admissible while stdin stalls.
type nodeWriteSlot struct {
	process *nodeProcess
	ctx     context.Context
	retired <-chan struct{}
}

func (lease *nodeLease) reserveInvocation(ctx context.Context) (nodeWriteSlot, error) {
	if lease == nil {
		return nodeWriteSlot{}, ErrNotLoaded
	}
	return lease.process.reserve(ctx, lease.adapterContext.Done())
}

// Check the logical owner before the physical writer. Disable closes
// both channels, so a single select would make ErrNotLoaded nondeterministic.
func admissionError(ctx context.Context, retired <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-retired:
		return ErrNotLoaded
	default:
		return nil
	}
}

func (p *nodeProcess) reserve(ctx context.Context, retired <-chan struct{}) (nodeWriteSlot, error) {
	if err := admissionError(ctx, retired); err != nil {
		return nodeWriteSlot{}, err
	}
	select {
	case p.writeSlot <- struct{}{}:
		if err := admissionError(ctx, retired); err != nil {
			<-p.writeSlot
			return nodeWriteSlot{}, err
		}
		select {
		case <-p.writerDone:
			<-p.writeSlot
			if err := admissionError(ctx, retired); err != nil {
				return nodeWriteSlot{}, err
			}
			return nodeWriteSlot{}, errors.New("v1_host_exited")
		default:
			return nodeWriteSlot{p, ctx, retired}, nil
		}
	case <-ctx.Done():
		return nodeWriteSlot{}, ctx.Err()
	case <-retired:
		return nodeWriteSlot{}, admissionError(ctx, retired)
	case <-p.writerDone:
		if err := admissionError(ctx, retired); err != nil {
			return nodeWriteSlot{}, err
		}
		return nodeWriteSlot{}, errors.New("v1_host_exited")
	}
}

// The caller defers release. A successful admission transfers release to
// the writer (or to withdrawal of a not-yet-started frame).
func (slot *nodeWriteSlot) release() {
	if slot.process != nil {
		<-slot.process.writeSlot
		slot.process = nil
	}
}
func (slot *nodeWriteSlot) begin(message map[string]any) (*pendingNodeCall, error) {
	return slot.process.queueCall(message, slot)
}

type nodeFrame struct {
	data             []byte
	call             *pendingNodeCall
	ctxDone, retired <-chan struct{}
	invocation       bool
}

type pendingNodeCall struct {
	process    *nodeProcess
	id, plugin string
	reply      chan nodeReply
	retired    <-chan struct{}
	queued     *list.Element // guarded by process.mu until writer claims the frame
	withdrawn  bool
	cancelOnce sync.Once
	cancelErr  error
}

func (p *nodeProcess) wakeWriter() {
	select {
	case p.writeWake <- struct{}{}:
	default:
	}
}

func (p *nodeProcess) notify(message map[string]any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return p.enqueue(&nodeFrame{data: append(data, '\n')}, nil)
}

func (p *nodeProcess) begin(message map[string]any) (*pendingNodeCall, error) {
	return p.queueCall(message, nil)
}

func (p *nodeProcess) queueCall(message map[string]any, slot *nodeWriteSlot) (*pendingNodeCall, error) {
	p.mu.Lock()
	p.next++
	id := strconv.FormatUint(p.next, 10)
	p.mu.Unlock()
	message["id"] = id
	data, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	plugin, _ := message["plugin"].(string)
	c := &pendingNodeCall{process: p, id: id, plugin: plugin, reply: make(chan nodeReply, 1)}
	if err = p.enqueue(&nodeFrame{data: append(data, '\n'), call: c}, slot); err != nil {
		return nil, err
	}
	return c, nil
}

func (p *nodeProcess) enqueue(frame *nodeFrame, slot *nodeWriteSlot) error {
	if slot != nil {
		if err := slot.ctx.Err(); err != nil {
			return err
		}
		select {
		case <-slot.retired:
			return ErrNotLoaded
		default:
		}
		frame.ctxDone, frame.retired = slot.ctx.Done(), slot.retired
		frame.call.retired = slot.retired
		frame.invocation = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.writeErr != nil {
		return p.writeErr
	}
	if slot != nil {
		slot.process = nil
	}
	e := p.writeQueue.PushBack(frame)
	if c := frame.call; c != nil {
		c.queued = e
		p.pending[c.id] = c.reply
	}
	p.wakeWriter()
	return nil
}

// Lifecycle and turn cleanup rely on FIFO admission, not completion of a
// round trip behind a stalled write. Node may still acknowledge the control;
// there is no waiter or goroutine to retain on the Go side.
func (p *nodeProcess) control(message map[string]any) error {
	c, err := p.begin(message)
	if err == nil {
		c.remove()
	}
	return err
}

func (p *nodeProcess) dequeueLocked(e *list.Element) *nodeFrame {
	f := p.writeQueue.Remove(e).(*nodeFrame)
	if f.call != nil {
		f.call.queued = nil
	}
	return f
}

func (p *nodeProcess) discardLocked(e *list.Element) {
	f := p.dequeueLocked(e)
	if f.invocation {
		<-p.writeSlot
	}
	if f.call != nil {
		f.call.withdrawn = true
	}
}

// Only invocation frames can be withdrawn. Lifecycle and native responses
// must retain their queue position even if their caller stops waiting.
func (c *pendingNodeCall) withdraw() bool {
	p := c.process
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.queued != nil && c.queued.Value.(*nodeFrame).invocation {
		p.discardLocked(c.queued)
	}
	return c.withdrawn
}

func (c *pendingNodeCall) unsent() bool {
	c.process.mu.Lock()
	defer c.process.mu.Unlock()
	return c.withdrawn
}

func (c *pendingNodeCall) cancelInvocation() error {
	c.cancelOnce.Do(func() {
		if !c.withdraw() {
			c.cancelErr = c.process.control(map[string]any{"op": "cancel_invoke", "plugin": c.plugin, "invocationId": c.id})
		}
	})
	return c.cancelErr
}

func (p *nodeProcess) stopWrites(err error, pipeFailed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.writeErr != nil {
		return
	}
	p.writeErr = err
	for p.writeQueue.Len() > 0 {
		p.discardLocked(p.writeQueue.Front())
	}
	if pipeFailed {
		for _, reply := range p.pending {
			select {
			case reply <- nodeReply{Failed: true, Error: "v1_host_pipe_failed"}:
			default:
			}
		}
	}
	p.wakeWriter()
}

func (p *nodeProcess) writeLoop() {
	defer close(p.writerDone)
	for {
		p.mu.Lock()
		if p.writeErr != nil {
			p.mu.Unlock()
			return
		}
		e := p.writeQueue.Front()
		if e == nil {
			p.mu.Unlock()
			<-p.writeWake
			continue
		}
		frame := e.Value.(*nodeFrame)
		if frame.invocation {
			select {
			case <-frame.ctxDone:
				p.discardLocked(e)
				p.mu.Unlock()
				continue
			case <-frame.retired:
				p.discardLocked(e)
				frame.call.reply <- nodeReply{Failed: true, Error: "plugin_not_loaded"}
				p.mu.Unlock()
				continue
			default:
			}
		}
		p.dequeueLocked(e)
		p.mu.Unlock()
		n, err := p.stdin.Write(frame.data)
		if frame.invocation {
			<-p.writeSlot
		}
		if n != len(frame.data) && err == nil {
			err = io.ErrShortWrite
		}
		if err != nil {
			p.stopWrites(err, true)
			_ = p.stdin.Close()
			return
		}
	}
}
