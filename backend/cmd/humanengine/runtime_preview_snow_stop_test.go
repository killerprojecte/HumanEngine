//go:build linux && sqlite_fts5 && humanengine_icu && bundled_wasm

package main

import (
	"os"
	"syscall"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/testsupport/snowstop"
)

func TestRuntimePreviewSnowLumaPartialACKSignalDrainRestart(t *testing.T) {
	t.Run("openai-chat", func(t *testing.T) {
		args := launcherArgs(t)
		snowstop.Run(t, "127.0.0.1", "synthetic-launcher-token", false, func() snowstop.Process {
			cmd, logs, done := runtimeCommandWithPlugin(t, args, "", os.Getenv("HE_RUNTIME_PREVIEW_BINARY"))
			return snowstop.Process{Address: func() string { return runtimeAddress(t, logs, done) }, Stop: func() string {
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				waitCommandExit(t, logs, done)
				return logs.snapshot()
			}}
		})
	})
}
