package plugins

import (
	"context"
	"errors"
	"testing"
)

func TestPackagedCodeCacheHasNoGuestStateOrMovableBinding(t *testing.T) {
	ctx := t.Context()
	h, err := NewWASMHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(context.Background())
	initialized := 0
	_, err = h.runtime.NewHostModuleBuilder("probe").NewFunctionBuilder().WithFunc(func() { initialized++ }).Export("entered").Instantiate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	artifact := lifecycleWASM(nil, []byte{0x10, 0, 0x0b})
	if err = h.EnablePackaged(ctx, "fixture", artifact); err != nil {
		t.Fatal(err)
	}
	old, err := h.BindCall("fixture")
	if err != nil {
		t.Fatal(err)
	}
	code := h.packaged["fixture"].code
	if code == nil || !h.instances["fixture"].module.Memory().WriteByte(100, 42) {
		t.Fatal("missing initial guest")
	}
	if err = h.Disable(ctx, "fixture"); err != nil || h.Loaded("fixture") {
		t.Fatal(err)
	}
	if err = h.EnablePackaged(ctx, "fixture", append([]byte(nil), artifact...)); err != nil {
		t.Fatal(err)
	}
	if h.packaged["fixture"].code != code || initialized != 2 {
		t.Fatal("recompiled identical bytes or reused a guest")
	}
	if b, ok := h.instances["fixture"].module.Memory().ReadByte(100); !ok || b != 0 {
		t.Fatal("guest memory leaked")
	}
	if _, err = old(ctx, []byte("ok")); !errors.Is(err, ErrNotLoaded) {
		t.Fatal("retired binding reached new guest", err)
	}
	if err = h.Disable(ctx, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err = h.EnablePackaged(ctx, "fixture", []byte("invalid")); err == nil {
		t.Fatal("accepted changed bytes by ID")
	}
	if err = h.EnablePackaged(ctx, "fixture", lifecycleWASM(nil, nil)); err != nil {
		t.Fatal(err)
	}
	if h.packaged["fixture"].code == code || initialized != 2 || len(h.packaged) != 1 {
		t.Fatal("old code reused for different bytes")
	}
	if err = h.Enable(ctx, "local", artifact); err != nil {
		t.Fatal(err)
	}
	if err = h.Disable(ctx, "local"); err != nil || len(h.packaged) != 1 {
		t.Fatal("local artifact retained", err)
	}
	if err = h.Close(ctx); err != nil || len(h.packaged) != 0 {
		t.Fatal("code retained after host close", err)
	}
}
