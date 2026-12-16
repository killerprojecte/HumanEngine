package observability

import (
	"errors"
	"fmt"
	"testing"

	"github.com/mattn/go-sqlite3"
)

func TestSQLiteDiagnosticKeepsActionableCode(t *testing.T) {
	for cause, code := range map[sqlite3.ErrNo]string{
		sqlite3.ErrBusy:     "database_busy",
		sqlite3.ErrLocked:   "database_locked",
		sqlite3.ErrFull:     "database_storage_full",
		sqlite3.ErrCorrupt:  "database_corrupt",
		sqlite3.ErrReadonly: "database_read_only",
		sqlite3.ErrIoErr:    "database_io_error",
	} {
		err := errors.Join(errors.New("do not reveal this path or SQL"), fmt.Errorf("also private: %w", sqlite3.Error{Code: cause}))
		f := Classify("memory_view.failed", err)
		if f.Code != code || f.Detail != "" || f.Retryable != nil {
			t.Fatalf("code %d classified as %+v", cause, f)
		}
	}
}
