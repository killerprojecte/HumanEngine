package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/credentials"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/reranker"
	"github.com/killerprojecte/HumanEngine/backend/internal/socialstate"
)

const (
	rerankerSettingsPath = "/api/settings/reranker"
	rerankerProbePath    = "/api/settings/reranker/probe"
	socialStatePath      = "/api/social-state"
	socialPersonPath     = "/api/social-state/person"
	socialAnchorPath     = "/api/social-state/anchor"
)

func rerankerOrSocialPath(path string) bool {
	switch path {
	case rerankerSettingsPath, rerankerProbePath, socialStatePath, socialPersonPath, socialAnchorPath:
		return true
	default:
		return false
	}
}

func (s *Server) WithReranker(store *reranker.Store) error {
	if !store.OwnedBy(s.main, s.authority) {
		return errors.New("http_reranker_owner_invalid")
	}
	s.rerankerStore = store
	return nil
}

func (s *Server) WithSocialState(store *socialstate.Store) error {
	if !store.OwnedBy(s.main, s.authority) {
		return errors.New("http_social_state_owner_invalid")
	}
	s.socialStore = store
	return nil
}

func parseStrictJSONObject(w http.ResponseWriter, r *http.Request, id string) (*jsjson.Object, bool) {
	if !habitJSONContentType.MatchString(strings.TrimSpace(r.Header.Get("Content-Type"))) {
		habitError(w, http.StatusBadRequest, "Invalid request", id)
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64*1024+1))
	if err != nil || len(raw) == 0 || len(raw) > 64*1024 {
		habitError(w, http.StatusBadRequest, "Invalid request", id)
		return nil, false
	}
	parsed, err := jsjson.ParseBytes(raw)
	if err != nil {
		habitError(w, http.StatusBadRequest, "Invalid request", id)
		return nil, false
	}
	obj, ok := parsed.(*jsjson.Object)
	if !ok || obj == nil {
		habitError(w, http.StatusBadRequest, "Invalid request", id)
		return nil, false
	}
	return obj, true
}

func (s *Server) serveRerankerAndSocial(w http.ResponseWriter, r *http.Request, available bool, path, id string) {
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
		fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
		return
	}

	switch path {
	case rerankerSettingsPath:
		if s.rerankerStore == nil {
			fail(http.StatusServiceUnavailable, "This API has not yet migrated to the Go preview")
			return
		}
		if r.Method == http.MethodGet || head {
			response := newPublicationResponse(w.Header(), head)
			err := s.publishProjection(ctx, func(conn *sql.Conn) ([]byte, error) {
				cfg, e := reranker.ReadConfigOn(ctx, conn)
				if e != nil {
					return nil, e
				}
				return json.Marshal(cfg)
			}, func(raw []byte) error {
				return response.enqueueOwnedBytes(ctx, raw)
			})
			if response.accepted {
				_ = response.drain(ctx, w)
			} else if err != nil && ctx.Err() == nil {
				fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
			}
			return
		}
		if r.Method != http.MethodPut {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		obj, ok := parseStrictJSONObject(w, r, id)
		if !ok {
			return
		}
		in, ok := decodeRerankerUpdate(obj)
		if !ok {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		saved, err := s.rerankerStore.Save(ctx, in)
		if err != nil {
			var coded *reranker.CodedError
			if errors.As(err, &coded) || errors.Is(err, credentials.ErrInvalidSecret) || strings.HasPrefix(err.Error(), "reranker_invalid_") {
				fail(http.StatusBadRequest, "Invalid request")
				return
			}
			if s.logs != nil {
				_ = s.logs.Emit(observability.Event{Level: "error", Module: "http", Code: "reranker.save_failed", Diagnostic: observability.Failed("Reranker configuration write failed", "reranker.save", "reranker.save_failed", err), RequestID: id})
			}
			fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
			return
		}
		wire, _ := json.Marshal(saved)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wire)
		return

	case rerankerProbePath:
		if s.rerankerStore == nil {
			fail(http.StatusServiceUnavailable, "This API has not yet migrated to the Go preview")
			return
		}
		if r.Method != http.MethodPost {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		obj, ok := parseStrictJSONObject(w, r, id)
		if !ok {
			return
		}
		endpoint, model, apiKey, timeoutMS, valid := decodeRerankerProbe(obj)
		if !valid {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		report, err := s.rerankerStore.Probe(ctx, endpoint, model, apiKey, timeoutMS)
		if err != nil {
			fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
			return
		}
		wire, _ := json.Marshal(report)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wire)
		return

	case socialStatePath:
		if s.socialStore == nil {
			fail(http.StatusServiceUnavailable, "This API has not yet migrated to the Go preview")
			return
		}
		if r.Method != http.MethodGet && !head {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		sceneID := q.Get("sceneId")
		if err != nil || len(q) != 1 || len(q["sceneId"]) != 1 || strings.TrimSpace(sceneID) == "" {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		response := newPublicationResponse(w.Header(), head)
		err = s.publishProjection(ctx, func(conn *sql.Conn) ([]byte, error) {
			st, _, e := socialstate.ReadOn(ctx, conn, sceneID)
			if e != nil {
				return nil, e
			}
			return json.Marshal(st)
		}, func(raw []byte) error {
			return response.enqueueOwnedBytes(ctx, raw)
		})
		if response.accepted {
			_ = response.drain(ctx, w)
		} else if err != nil && ctx.Err() == nil {
			if errors.Is(err, socialstate.ErrInvalidInput) {
				fail(http.StatusBadRequest, "Invalid request")
			} else {
				fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
			}
		}
		return

	case socialPersonPath:
		if s.socialStore == nil {
			fail(http.StatusServiceUnavailable, "This API has not yet migrated to the Go preview")
			return
		}
		if r.Method != http.MethodPut {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		obj, ok := parseStrictJSONObject(w, r, id)
		if !ok {
			return
		}
		patch, valid := decodeSocialPersonPatch(obj)
		if !valid {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		updated, err := s.socialStore.AdminPatchPerson(ctx, patch)
		if err != nil {
			if errors.Is(err, socialstate.ErrInvalidInput) {
				fail(http.StatusBadRequest, "Invalid request")
				return
			}
			fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
			return
		}
		wire, _ := json.Marshal(updated)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wire)
		return

	case socialAnchorPath:
		if s.socialStore == nil {
			fail(http.StatusServiceUnavailable, "This API has not yet migrated to the Go preview")
			return
		}
		if r.Method != http.MethodDelete {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		sceneID := q.Get("sceneId")
		loopID := q.Get("loopId")
		if err != nil || strings.TrimSpace(sceneID) == "" || len(q["sceneId"]) != 1 || (len(q) > 1 && (len(q) != 2 || len(q["loopId"]) != 1)) {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		updated, err := s.socialStore.ClearAnchor(ctx, sceneID, loopID)
		if err != nil {
			if errors.Is(err, socialstate.ErrInvalidInput) {
				fail(http.StatusBadRequest, "Invalid request")
				return
			}
			fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
			return
		}
		wire, _ := json.Marshal(updated)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wire)
		return
	}
}

func finiteIntField(v any) (int, bool) {
	n, ok := v.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) || n < -1e9 || n > 1e9 {
		return 0, false
	}
	return int(n), true
}

func decodeRerankerUpdate(obj *jsjson.Object) (reranker.UpdateInput, bool) {
	var out reranker.UpdateInput
	for _, m := range obj.Members() {
		switch m.Key {
		case "enabled", "endpoint", "model", "topN", "timeoutMs", "scoreWeight", "apiKey", "clearApiKey":
		default:
			return out, false
		}
	}
	enabled, ok := fieldValue(obj, "enabled").(bool)
	if !ok {
		return out, false
	}
	endpoint, ok := fieldValue(obj, "endpoint").(string)
	if !ok {
		return out, false
	}
	model, ok := fieldValue(obj, "model").(string)
	if !ok {
		return out, false
	}
	topN, ok := finiteIntField(fieldValue(obj, "topN"))
	if !ok {
		return out, false
	}
	timeoutMS, ok := finiteIntField(fieldValue(obj, "timeoutMs"))
	if !ok {
		return out, false
	}
	weight, ok := fieldValue(obj, "scoreWeight").(float64)
	if !ok || math.IsNaN(weight) || math.IsInf(weight, 0) {
		return out, false
	}
	out = reranker.UpdateInput{
		Enabled:     enabled,
		Endpoint:    endpoint,
		Model:       model,
		TopN:        topN,
		TimeoutMS:   timeoutMS,
		ScoreWeight: weight,
	}
	clearKey := false
	if rawClear, present := obj.Get("clearApiKey"); present {
		b, ok := rawClear.(bool)
		if !ok {
			return out, false
		}
		clearKey = b
	}
	if rawKey, present := obj.Get("apiKey"); present && rawKey != nil {
		k, ok := rawKey.(string)
		if !ok {
			return out, false
		}
		if clearKey && strings.TrimSpace(k) != "" {
			return out, false
		}
		if strings.TrimSpace(k) != "" {
			out.APIKey = &credentials.Mutation{Action: "set", Value: strings.TrimSpace(k)}
		}
	}
	if clearKey {
		out.APIKey = &credentials.Mutation{Action: "clear"}
	}
	return out, true
}

func decodeRerankerProbe(obj *jsjson.Object) (endpoint, model string, apiKey *string, timeoutMS int, ok bool) {
	for _, m := range obj.Members() {
		switch m.Key {
		case "endpoint", "model", "apiKey", "timeoutMs":
		default:
			return "", "", nil, 0, false
		}
	}
	if raw, present := obj.Get("endpoint"); present && raw != nil {
		s, valid := raw.(string)
		if !valid {
			return "", "", nil, 0, false
		}
		endpoint = s
	}
	if raw, present := obj.Get("model"); present && raw != nil {
		s, valid := raw.(string)
		if !valid {
			return "", "", nil, 0, false
		}
		model = s
	}
	if raw, present := obj.Get("apiKey"); present && raw != nil {
		s, valid := raw.(string)
		if !valid {
			return "", "", nil, 0, false
		}
		if strings.TrimSpace(s) != "" {
			trimmed := strings.TrimSpace(s)
			apiKey = &trimmed
		}
	}
	if raw, present := obj.Get("timeoutMs"); present && raw != nil {
		n, valid := finiteIntField(raw)
		if !valid {
			return "", "", nil, 0, false
		}
		timeoutMS = n
	}
	return endpoint, model, apiKey, timeoutMS, true
}

func decodeSocialPersonPatch(obj *jsjson.Object) (socialstate.PersonPatch, bool) {
	var patch socialstate.PersonPatch
	for _, m := range obj.Members() {
		switch m.Key {
		case "sceneId", "personId", "displayName", "familiarity", "warmth", "recentTone":
		default:
			return patch, false
		}
	}
	sceneID, ok1 := fieldValue(obj, "sceneId").(string)
	personID, ok2 := fieldValue(obj, "personId").(string)
	if !ok1 || !ok2 || strings.TrimSpace(sceneID) == "" || strings.TrimSpace(personID) == "" {
		return patch, false
	}
	patch.SceneID = sceneID
	patch.PersonID = personID
	if raw, present := obj.Get("displayName"); present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return patch, false
		}
		patch.DisplayName = &s
	}
	if raw, present := obj.Get("familiarity"); present && raw != nil {
		f, ok := raw.(float64)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			return patch, false
		}
		patch.Familiarity = &f
	}
	if raw, present := obj.Get("warmth"); present && raw != nil {
		w, ok := raw.(float64)
		if !ok || math.IsNaN(w) || math.IsInf(w, 0) {
			return patch, false
		}
		patch.Warmth = &w
	}
	if raw, present := obj.Get("recentTone"); present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return patch, false
		}
		patch.RecentTone = &s
	}
	return patch, true
}

func fieldValue(o *jsjson.Object, key string) any {
	v, _ := o.Get(key)
	return v
}
