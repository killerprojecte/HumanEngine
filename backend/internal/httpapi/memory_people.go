package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

const memoryPeoplePath = "/api/memory-people"

func peopleReadPath(method, path string) bool {
	return (method == http.MethodGet || method == http.MethodHead) &&
		(path == memoryPeoplePath || path == memoryPeoplePath+"/profile")
}

func peopleQuery(query url.Values, profile bool) *memoryservice.PeopleQuery {
	want := 1
	if profile {
		want++
	}
	for _, name := range []string{"page", "limit"} {
		if profile && query.Has(name) {
			want++
		}
	}
	if len(query) != want {
		return nil
	}
	identifier := func(key string) string {
		if values := query[key]; len(values) == 1 {
			return memoryReadID(values[0])
		}
		return ""
	}
	scene := identifier("sceneId")
	if scene == "" {
		return nil
	}
	person := ""
	if profile {
		person = identifier("personId")
		if person == "" {
			return nil
		}
	}
	out := &memoryservice.PeopleQuery{SceneID: scene, PersonID: person}
	if !profile || (!query.Has("page") && !query.Has("limit")) {
		return out
	}
	parse := func(name string, defaultValue, maxValue int64) (int64, bool) {
		if !query.Has(name) {
			return defaultValue, true
		}
		values := query[name]
		if len(values) != 1 || values[0] == "" || values[0][0] < '1' || values[0][0] > '9' {
			return 0, false
		}
		n, err := strconv.ParseInt(values[0], 10, 64)
		return n, err == nil && n >= 1 && n <= maxValue
	}
	page, ok := parse("page", 1, 9007199254740991)
	if !ok {
		return nil
	}
	limit, ok := parse("limit", 20, 100)
	if !ok {
		return nil
	}
	out.Page, out.Limit = page, int(limit)
	return out
}

func memoryReadID(value string) string {
	if n, err := jsjson.CodePointCount(value); err == nil && n >= 1 && n <= 2048 {
		return value
	}
	return ""
}

func (s *Server) serveMemoryPeople(w http.ResponseWriter, r *http.Request, available bool, requestID string, profile bool) {
	s.serveMemoryScopedRead(w, r, available, requestID, "memory_people.failed", func(emit func(int, []byte) error) (bool, error) {
		return s.memoryAdminRead.PublishPeople(r.Context(), peopleQuery(honoQueryValues(r.URL.RawQuery), profile), emit)
	})
}

func (s *Server) serveMemoryScopedRead(w http.ResponseWriter, r *http.Request, available bool, requestID, code string, read func(func(int, []byte) error) (bool, error)) {
	ctx := r.Context()
	begin := time.Now()
	response := newPublicationResponse(w.Header(), r.Method == http.MethodHead)
	applyReadHeaders := func(h http.Header) {
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
	}
	var started bool
	var err error
	if available {
		started, err = read(func(status int, body []byte) error {
			response.status = status
			applyReadHeaders(response.header)
			return response.enqueue(ctx, body)
		})
		if response.accepted {
			err = errors.Join(err, response.drain(ctx, w))
		}
		if err == nil {
			return
		}
	}
	if s.logs != nil {
		operation := strings.TrimSuffix(code, ".failed") + ".read"
		if code == "memory_people.failed" {
			operation = "memory.people.list"
			if r.URL.Path == memoryPeoplePath+"/profile" {
				operation = "memory.people.profile"
			}
		}
		event := observability.Event{
			Level: "error", Module: "http", Code: code, RequestID: requestID,
			DurationMS: float64(time.Since(begin)) / float64(time.Millisecond),
			Diagnostic: scopedReadDiagnostic(operation, code, err),
		}
		if errors.Is(ctx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
			event.Level = "info"
			event.Code = strings.TrimSuffix(code, ".failed") + ".cancelled"
			event.Diagnostic.Summary = "Scoped memory read cancelled"
			event.Diagnostic.Status = "cancelled"
		}
		_ = s.logs.Emit(event)
	}
	if !response.accepted && ctx.Err() == nil {
		if started {
			applyReadHeaders(w.Header())
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			habitError(w, http.StatusServiceUnavailable, "Request failed; inspect server diagnostics", requestID)
		}
	}
}

// Keep the endpoint code and request ID, but report a separate actionable
// cause without copying an error string or internal authority identifiers.
func scopedReadDiagnostic(operation, code string, err error) *observability.Diagnostic {
	d := observability.Failed("Scoped memory read failed", operation, code, err)
	if d.Failure.Code == code && errors.Is(err, recovery.ErrPublicationHeadChanged) {
		d.Failure.Code = "recovery_authority_head_changed"
	}
	return d
}
