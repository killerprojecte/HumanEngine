package httpapi

import (
	"errors"
	"net/http"

	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func (s *Server) WithMemoryAdminRead(publisher *recovery.ReadPublisher) error {
	if s.memoryDelete == nil {
		return errors.New("http_memory_admin_read_owner_invalid")
	}
	owner, err := s.memoryDelete.BindAdminRead(publisher)
	if err != nil {
		return err
	}
	s.memoryAdminRead = owner
	return nil
}

func (s *Server) serveMemoryAdminRead(w http.ResponseWriter, r *http.Request, available bool, requestID string, page bool) {
	ctx := r.Context()
	head := r.Method == http.MethodHead
	response := newPublicationResponse(w.Header(), head)
	fail := func(err error) {
		if s.logs != nil {
			_ = s.logs.Emit(observability.Event{Level: "error", Module: "http", Code: "memory_admin_read.failed", Diagnostic: observability.Failed("Memory administration read failed", "memory.admin.read", "memory_admin_read_failed", err), RequestID: requestID})
		}
		if !response.accepted && ctx.Err() == nil {
			if head {
				w.WriteHeader(http.StatusServiceUnavailable)
			} else {
				habitError(w, http.StatusServiceUnavailable, "Request failed; inspect server diagnostics", requestID)
			}
		}
	}
	if !available {
		fail(nil)
		return
	}
	enqueue := func(body []byte) error {
		response.header.Set("Cache-Control", "no-store")
		response.header.Set("X-Content-Type-Options", "nosniff")
		return response.enqueue(ctx, body)
	}
	var readStarted bool
	var err error
	if page {
		query := memoryPageQuery(honoQueryValues(r.URL.RawQuery))
		readStarted, err = s.memoryAdminRead.PublishPage(ctx, query, func(invalid bool, body []byte) error {
			if invalid {
				response.status = http.StatusBadRequest
			}
			return enqueue(body)
		})
	} else {
		readStarted, err = s.memoryAdminRead.PublishList(ctx, enqueue)
	}
	if response.accepted {
		err = errors.Join(err, response.drain(ctx, w))
	}
	if err != nil {
		// Source handler errors inside an authenticated ready read preserve
		// the normal response headers, even when the snapshot was rejected.
		if readStarted && !response.accepted {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
		}
		fail(err)
	}
}
