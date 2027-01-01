package providertransport

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

func TestOperationRouterNewConfigurationDoesNotRetireAcceptedCall(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	old := diagnosticModels(t, func(w http.ResponseWriter, r *http.Request) { close(entered); <-release; diagnosticResponse(w) })
	var newerCalls atomic.Int32
	newer := diagnosticModels(t, func(w http.ResponseWriter, r *http.Request) { newerCalls.Add(1); diagnosticResponse(w) })
	var current atomic.Pointer[NativeModels]
	current.Store(old)
	parent := &NativeModels{Router: func(context.Context) (*NativeModels, error) { return current.Load(), nil }}
	oldReturned := make(chan error, 1)
	go func() {
		result, err := parent.Complete(context.Background(), diagnosticRequest())
		if result != nil {
			result.Release()
		}
		oldReturned <- err
	}()
	<-entered
	current.Store(newer)
	result, err := parent.Complete(context.Background(), diagnosticRequest())
	if err != nil {
		t.Fatal(err)
	}
	result.Release()
	if newerCalls.Load() != 1 {
		t.Fatal("new operation used retired configuration")
	}
	select {
	case err := <-oldReturned:
		t.Fatalf("configuration change retired accepted request: %v", err)
	default:
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err = parent.CloseAndWait(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal("old physical owner escaped parent drain", err)
	}
	unblock()
	if err = <-oldReturned; err != nil {
		t.Fatal(err)
	}
	if err = parent.CloseAndWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = parent.Complete(context.Background(), diagnosticRequest()); err == nil {
		t.Fatal("closed dispatcher accepted request")
	}
}

