package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
)

func TestScopedMemoryReadDiagnosticDistinguishesCancelledProfile(t *testing.T) {
	for _, tc := range []struct {
		name, path, code, operation, status, level string
		cancel                                     bool
	}{
		{"list failure", memoryPeoplePath, "memory_people.failed", "memory.people.list", "failed", "error", false},
		{"profile cancelled", memoryPeoplePath + "/profile", "memory_people.cancelled", "memory.people.profile", "cancelled", "info", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := observability.New(nil, nil)
			t.Cleanup(func() { _ = logs.Close(context.Background()) })
			s := &Server{logs: logs}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			req := httptest.NewRequest(http.MethodGet, tc.path+"?personId=not-for-the-log", nil).WithContext(ctx)
			s.serveMemoryScopedRead(httptest.NewRecorder(), req, true, "fixture-request", "memory_people.failed", func(func(int, []byte) error) (bool, error) {
				if tc.cancel {
					return false, ctx.Err()
				}
				return false, errors.New("private diagnostic details")
			})
			var rows []map[string]any
			raw := logs.RetainedJSON()
			if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 {
				t.Fatalf("log %s, err %v", raw, err)
			}
			row := rows[0]
			if row["code"] != tc.code || row["operation"] != tc.operation || row["status"] != tc.status ||
				row["level"] != tc.level || row["requestId"] != "fixture-request" || row["durationMs"] == nil {
				t.Fatalf("unexpected event: %s", raw)
			}
			if tc.cancel && row["rootCause"].(map[string]any)["errorCode"] != "request_cancelled" {
				t.Fatalf("missing cancellation cause: %s", raw)
			}
		})
	}
}
