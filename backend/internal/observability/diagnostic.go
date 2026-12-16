package observability

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"os"
	"syscall"

	"github.com/mattn/go-sqlite3"
)

// Diagnostic describes an operation at the boundary where its outcome is known.
// Summary, Operation and Code are application-owned labels, not error strings.
// A reference is an outcome summary, not another copy of the causal error.
type Diagnostic struct {
	Summary   string
	Operation string
	Status    string
	Failure   *Failure
	Reference bool
}

type Failure struct {
	Code       string `json:"errorCode"`
	Detail     string `json:"errorMessage,omitempty"`
	SystemCode string `json:"systemCode,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Retryable  *bool
}

// Classify keeps the safe, actionable identity of wrapped errors without using
// Error(), which can contain URLs, credentials, SQL or provider response bodies.
func Classify(code string, err error) *Failure {
	f := &Failure{Code: code}
	var errno syscall.Errno
	var localDB sqlite3.Error
	var dns *net.DNSError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		f.Code = "request_cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		f.Code = "deadline_exceeded"
	case errors.Is(err, sql.ErrNoRows):
		f.Code = "record_not_found"
	case errors.Is(err, sql.ErrTxDone):
		f.Code = "database_transaction_closed"
	case errors.Is(err, sql.ErrConnDone):
		f.Code = "database_connection_closed"
	case errors.As(err, &localDB):
		switch localDB.Code {
		case sqlite3.ErrBusy:
			f.Code = "database_busy"
		case sqlite3.ErrLocked:
			f.Code = "database_locked"
		case sqlite3.ErrFull:
			f.Code = "database_storage_full"
		case sqlite3.ErrCorrupt, sqlite3.ErrNotADB:
			f.Code = "database_corrupt"
		case sqlite3.ErrReadonly:
			f.Code = "database_read_only"
		case sqlite3.ErrIoErr:
			f.Code = "database_io_error"
		}
	case errors.Is(err, os.ErrPermission):
		f.Code = "permission_denied"
	case errors.Is(err, os.ErrNotExist):
		f.Code = "file_not_found"
	case errors.As(err, &dns):
		f.Code = "dns_lookup_failed"
		if dns.IsTimeout {
			f.Code = "dns_lookup_timeout"
		}
	case errors.As(err, &errno):
		switch errno {
		case syscall.ECONNREFUSED:
			f.SystemCode = "ECONNREFUSED"
		case syscall.ECONNRESET:
			f.SystemCode = "ECONNRESET"
		case syscall.ETIMEDOUT:
			f.SystemCode = "ETIMEDOUT"
		case syscall.EADDRINUSE:
			f.SystemCode = "EADDRINUSE"
		case syscall.EPIPE:
			f.SystemCode = "EPIPE"
		case syscall.ENOSPC:
			f.SystemCode = "ENOSPC"
			f.Code = "storage_full"
		}
	case errors.As(err, &network) && network.Timeout():
		f.Code = "network_timeout"
	case errors.Is(err, io.ErrUnexpectedEOF):
		f.Code = "unexpected_eof"
	}
	return f
}

func Failed(summary, operation, code string, err error) *Diagnostic {
	return &Diagnostic{Summary: summary, Operation: operation, Status: "failed", Failure: Classify(code, err)}
}
