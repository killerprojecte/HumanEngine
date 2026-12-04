package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"

	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
)

const replyTracePath = "/api/reply-trace"

func (s *Server) WithReplyTraces(store *replytrace.Store) error {
	if !store.OwnedBy(s.main) {
		return errors.New("http_reply_trace_owner_invalid")
	}
	s.replyTraces = store
	return nil
}

func (s *Server) serveReplyTrace(w http.ResponseWriter, r *http.Request, available bool, id string) {
	ctx := r.Context()
	head := r.Method == http.MethodHead
	fail := func(status int, message string) {
		if head {
			w.WriteHeader(status)
		} else {
			habitError(w, status, message, id)
		}
	}
	if !available {
		fail(503, "Request failed; inspect server diagnostics")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	scene, message := q.Get("sceneId"), q.Get("messageId")
	if err != nil || len(q) != 2 || len(q["sceneId"]) != 1 || len(q["messageId"]) != 1 || scene == "" || message == "" {
		fail(400, "Invalid request")
		return
	}

	response := newPublicationResponse(w.Header(), head)
	err = s.publishProjection(ctx, func(conn *sql.Conn) ([]byte, error) {
		raw, err := s.replyTraces.ReadOn(ctx, conn, scene, message)
		if errors.Is(err, sql.ErrNoRows) {
			response.status = http.StatusNotFound
			return []byte(`{"error":"No retained decision trace for this message"}`), nil
		}
		return raw, err
	}, func(raw []byte) error {
		return response.enqueueOwnedBytes(ctx, raw)
	})
	if response.accepted {
		_ = response.drain(ctx, w)
	} else if err != nil && ctx.Err() == nil {
		fail(503, "Request failed; inspect server diagnostics")
	}
}
