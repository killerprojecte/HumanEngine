package plugins

// WASMFailure retains the runtime's diagnostic (including its guest stack)
// separately from the public plugin operation code. It wraps only errors from
// the WASM runtime and host ABI, not a guest's returned application payload.
type WASMFailure struct {
	stage string
	cause error
}

func (e *WASMFailure) Error() string { return e.cause.Error() }
func (e *WASMFailure) Unwrap() error { return e.cause }
func (e *WASMFailure) DiagnosticDetail() string {
	return e.stage + ": " + e.cause.Error()
}

func wasmFailure(stage string, err error) error {
	if err == nil {
		return nil
	}
	return &WASMFailure{stage: stage, cause: err}
}
