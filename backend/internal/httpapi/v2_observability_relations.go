package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/messagerelations"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelcalls"
	"github.com/killerprojecte/HumanEngine/backend/internal/observabilitystore"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
	"github.com/killerprojecte/HumanEngine/backend/internal/socialstate"
)

const (
	logEventsPath        = "/api/logs/events"
	turnInspectorPath    = "/api/turn-inspector"
	entitiesResolvePath  = "/api/entities/resolve"
	messageRelationsPath = "/api/messages/relations"
)

func v2ObservabilityOrRelationsPath(path string) bool {
	switch path {
	case logEventsPath, turnInspectorPath, entitiesResolvePath, messageRelationsPath:
		return true
	default:
		return false
	}
}

func (s *Server) WithV2ObservabilityAndRelations(events *observabilitystore.Store, relations *messagerelations.Store) error {
	if events != nil && !events.OwnedBy(s.main) {
		return errors.New("http_observability_events_owner_invalid")
	}
	if relations != nil && !relations.OwnedBy(s.main) {
		return errors.New("http_message_relations_owner_invalid")
	}
	s.eventStore = events
	s.messageRelations = relations
	return nil
}

type resolvedScene struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	AdapterID       string `json:"adapterId"`
	PlatformSceneID string `json:"platformSceneId"`
}

type resolvedPerson struct {
	SceneID        string   `json:"sceneId"`
	PersonID       string   `json:"personId"`
	DisplayName    string   `json:"displayName"`
	PlatformUserID string   `json:"platformUserId,omitempty"`
	AvatarURL      string   `json:"avatarUrl,omitempty"`
	Familiarity    *float64 `json:"familiarity,omitempty"`
	Warmth         *float64 `json:"warmth,omitempty"`
	RecentTone     string   `json:"recentTone,omitempty"`
}

type entitiesResolveResponse struct {
	Scenes   map[string]resolvedScene        `json:"scenes"`
	People   map[string]resolvedPerson       `json:"people"`
	Messages map[string]messagerelations.Row `json:"messages"`
}

type turnInspectorResponse struct {
	TurnID     string                      `json:"turnId"`
	SceneID    string                      `json:"sceneId"`
	Scene      *resolvedScene              `json:"scene,omitempty"`
	Trace      *replytrace.Trace           `json:"trace,omitempty"`
	Messages   []messagerelations.Row      `json:"messages"`
	ModelCalls []modelcalls.Row            `json:"modelCalls"`
	Events     []observabilitystore.Record `json:"events"`
	Bonds      []socialstate.PersonBond    `json:"bonds,omitempty"`
}

func readSceneSummaryOn(ctx context.Context, conn *sql.Conn, sceneID string) *resolvedScene {
	if strings.TrimSpace(sceneID) == "" {
		return nil
	}
	var raw string
	if err := conn.QueryRowContext(ctx, "SELECT value FROM scenes WHERE id=?", sceneID).Scan(&raw); err != nil {
		return nil
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return nil
	}
	str := func(k string) string { v, _ := parsed[k].(string); return v }
	return &resolvedScene{
		ID:              sceneID,
		Name:            str("name"),
		Kind:            str("kind"),
		AdapterID:       str("adapterId"),
		PlatformSceneID: str("platformSceneId"),
	}
}

func readPersonSummaryOn(ctx context.Context, conn *sql.Conn, sceneID, personID string) *resolvedPerson {
	if sceneID == "" || personID == "" {
		return nil
	}
	out := &resolvedPerson{SceneID: sceneID, PersonID: personID}
	found := false
	var name, plat, avatar string
	if err := conn.QueryRowContext(ctx, `
		SELECT display_name, platform_user_id, avatar_url
		FROM scene_member_profiles
		WHERE scene_id=? AND person_id=?
	`, sceneID, personID).Scan(&name, &plat, &avatar); err == nil {
		out.DisplayName = name
		out.PlatformUserID = plat
		out.AvatarURL = avatar
		found = true
	}
	if out.DisplayName == "" {
		var raw string
		if err := conn.QueryRowContext(ctx, "SELECT value FROM config WHERE key=?", "identity:"+sceneID+":"+personID).Scan(&raw); err == nil {
			var parsed map[string]any
			if json.Unmarshal([]byte(raw), &parsed) == nil {
				out.DisplayName, _ = parsed["senderDisplayName"].(string)
				if out.PlatformUserID == "" {
					out.PlatformUserID, _ = parsed["senderPlatformId"].(string)
				}
				if out.AvatarURL == "" {
					out.AvatarURL, _ = parsed["senderAvatarUrl"].(string)
				}
				found = true
			}
		}
	}
	var bondName, tone string
	var fam, warmth float64
	if err := conn.QueryRowContext(ctx, `
		SELECT display_name, familiarity, warmth, recent_tone
		FROM social_person_bonds
		WHERE scene_id=? AND person_id=?
	`, sceneID, personID).Scan(&bondName, &fam, &warmth, &tone); err == nil {
		if out.DisplayName == "" && bondName != "" {
			out.DisplayName = bondName
		}
		out.Familiarity = &fam
		out.Warmth = &warmth
		out.RecentTone = tone
		found = true
	}
	if !found {
		return nil
	}
	return out
}

func parseOptionalInt64(q url.Values, key string) (*int64, bool) {
	vals, ok := q[key]
	if !ok {
		return nil, true
	}
	if len(vals) != 1 || strings.TrimSpace(vals[0]) == "" {
		return nil, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(vals[0]), 10, 64)
	if err != nil || v < 0 {
		return nil, false
	}
	return &v, true
}

func (s *Server) serveV2ObservabilityAndRelations(w http.ResponseWriter, r *http.Request, available bool, path, id string) {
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
	case logEventsPath:
		if r.Method != http.MethodGet && !head {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		q := r.URL.Query()
		afterSeq, ok1 := parseOptionalInt64(q, "afterSeq")
		beforeSeq, ok2 := parseOptionalInt64(q, "beforeSeq")
		if !ok1 || !ok2 {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		limit := 100
		if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
			n, err := strconv.Atoi(rawLimit)
			if err != nil || n < 1 || n > 200 {
				fail(http.StatusBadRequest, "Invalid request")
				return
			}
			limit = n
		}
		filter := observabilitystore.Filter{
			AfterSeq:  afterSeq,
			BeforeSeq: beforeSeq,
			SceneID:   strings.TrimSpace(q.Get("sceneId")),
			TurnID:    strings.TrimSpace(q.Get("turnId")),
			BatchID:   strings.TrimSpace(q.Get("batchId")),
			Level:     strings.TrimSpace(q.Get("level")),
			Module:    strings.TrimSpace(q.Get("module")),
			Query:     strings.TrimSpace(q.Get("q")),
			Limit:     limit,
		}
		response := newPublicationResponse(w.Header(), head)
		err := s.publishProjection(ctx, func(conn *sql.Conn) ([]byte, error) {
			page, e := observabilitystore.QueryOn(ctx, conn, filter)
			if e != nil {
				return nil, e
			}
			return json.Marshal(page)
		}, func(raw []byte) error {
			return response.enqueueOwnedBytes(ctx, raw)
		})
		if response.accepted {
			_ = response.drain(ctx, w)
		} else if err != nil && ctx.Err() == nil {
			fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
		}
		return

	case messageRelationsPath:
		if r.Method != http.MethodGet && !head {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		q := r.URL.Query()
		sceneID := strings.TrimSpace(q.Get("sceneId"))
		messageID := strings.TrimSpace(q.Get("messageId"))
		if sceneID == "" || messageID == "" {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		response := newPublicationResponse(w.Header(), head)
		err := s.publishProjection(ctx, func(conn *sql.Conn) ([]byte, error) {
			nb, e := messagerelations.ReadNeighborhoodOn(ctx, conn, sceneID, messageID)
			if e != nil {
				return nil, e
			}
			return json.Marshal(nb)
		}, func(raw []byte) error {
			return response.enqueueOwnedBytes(ctx, raw)
		})
		if response.accepted {
			_ = response.drain(ctx, w)
		} else if err != nil && ctx.Err() == nil {
			fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
		}
		return

	case turnInspectorPath:
		if r.Method != http.MethodGet && !head {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		q := r.URL.Query()
		reqTurnID := strings.TrimSpace(q.Get("turnId"))
		reqSceneID := strings.TrimSpace(q.Get("sceneId"))
		reqMessageID := strings.TrimSpace(q.Get("messageId"))
		if reqTurnID == "" && (reqSceneID == "" || reqMessageID == "") {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		response := newPublicationResponse(w.Header(), head)
		err := s.publishProjection(ctx, func(conn *sql.Conn) ([]byte, error) {
			turnID := reqTurnID
			sceneID := reqSceneID
			messageID := reqMessageID
			var traceObj *replytrace.Trace
			if s.replyTraces != nil {
				if sceneID != "" && messageID != "" {
					if raw, e := s.replyTraces.ReadOn(ctx, conn, sceneID, messageID); e == nil && len(raw) > 0 {
						var tr replytrace.Trace
						if json.Unmarshal(raw, &tr) == nil {
							traceObj = &tr
							if turnID == "" {
								turnID = tr.TurnID
							}
							if sceneID == "" {
								sceneID = tr.SceneID
							}
						}
					}
				}
				if traceObj == nil && turnID != "" {
					if raw, e := s.replyTraces.ReadTurnOn(ctx, conn, turnID); e == nil && len(raw) > 0 {
						var tr replytrace.Trace
						if json.Unmarshal(raw, &tr) == nil {
							traceObj = &tr
							if sceneID == "" {
								sceneID = tr.SceneID
							}
						}
					}
				}
			}
			if turnID == "" && sceneID != "" && messageID != "" {
				nb, _ := messagerelations.ReadNeighborhoodOn(ctx, conn, sceneID, messageID)
				if nb.TurnID != "" {
					turnID = nb.TurnID
					if traceObj == nil && s.replyTraces != nil {
						if raw, e := s.replyTraces.ReadTurnOn(ctx, conn, turnID); e == nil && len(raw) > 0 {
							var tr replytrace.Trace
							if json.Unmarshal(raw, &tr) == nil {
								traceObj = &tr
							}
						}
					}
				}
			}

			out := turnInspectorResponse{
				TurnID:     turnID,
				SceneID:    sceneID,
				Trace:      traceObj,
				Messages:   []messagerelations.Row{},
				ModelCalls: []modelcalls.Row{},
				Events:     []observabilitystore.Record{},
			}
			if turnID != "" {
				out.Messages, _ = messagerelations.ReadByTurnOn(ctx, conn, turnID)
				if s.modelCalls != nil {
					tCopy := turnID
					mcPage, e := s.modelCalls.QueryOn(ctx, conn, modelcalls.Query{Limit: 100, TurnID: &tCopy})
					if e == nil {
						for i := len(mcPage.Items) - 1; i >= 0; i-- {
							out.ModelCalls = append(out.ModelCalls, mcPage.Items[i])
							if out.SceneID == "" && mcPage.Items[i].SceneID != "" {
								out.SceneID = mcPage.Items[i].SceneID
							}
						}
					}
				}
				var zero int64 = 0
				evPage, e := observabilitystore.QueryOn(ctx, conn, observabilitystore.Filter{AfterSeq: &zero, TurnID: turnID, Limit: 200})
				if e == nil {
					out.Events = evPage.Items
					for _, ev := range evPage.Items {
						if out.SceneID == "" && ev.SceneID != "" {
							out.SceneID = ev.SceneID
							break
						}
					}
				}
			}
			if out.SceneID != "" {
				out.Scene = readSceneSummaryOn(ctx, conn, out.SceneID)
				if st, ok, e := socialstate.ReadOn(ctx, conn, out.SceneID); e == nil && ok {
					out.Bonds = st.People
				}
			}
			if traceObj == nil && len(out.Messages) == 0 && len(out.ModelCalls) == 0 && len(out.Events) == 0 {
				response.status = http.StatusNotFound
				return []byte(`{"error":"No retained turn data found"}`), nil
			}
			return json.Marshal(out)
		}, func(raw []byte) error {
			return response.enqueueOwnedBytes(ctx, raw)
		})
		if response.accepted {
			_ = response.drain(ctx, w)
		} else if err != nil && ctx.Err() == nil {
			fail(http.StatusServiceUnavailable, "Request failed; inspect server diagnostics")
		}
		return

	case entitiesResolvePath:
		if r.Method != http.MethodPost {
			fail(http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		var req struct {
			SceneIDs []string `json:"sceneIds"`
			People   []struct {
				SceneID  string `json:"sceneId"`
				PersonID string `json:"personId"`
			} `json:"people"`
			Messages []struct {
				SceneID   string `json:"sceneId"`
				MessageID string `json:"messageId"`
			} `json:"messages"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || len(req.SceneIDs) > 128 || len(req.People) > 256 || len(req.Messages) > 256 {
			fail(http.StatusBadRequest, "Invalid request")
			return
		}
		response := newPublicationResponse(w.Header(), false)
		err := s.publishProjection(ctx, func(conn *sql.Conn) ([]byte, error) {
			res := entitiesResolveResponse{
				Scenes:   map[string]resolvedScene{},
				People:   map[string]resolvedPerson{},
				Messages: map[string]messagerelations.Row{},
			}
			sceneSet := map[string]bool{}
			for _, id := range req.SceneIDs {
				if c := strings.TrimSpace(id); c != "" {
					sceneSet[c] = true
				}
			}
			for _, p := range req.People {
				if c := strings.TrimSpace(p.SceneID); c != "" {
					sceneSet[c] = true
				}
			}
			for _, m := range req.Messages {
				if c := strings.TrimSpace(m.SceneID); c != "" {
					sceneSet[c] = true
				}
			}
			for sid := range sceneSet {
				if summary := readSceneSummaryOn(ctx, conn, sid); summary != nil {
					res.Scenes[sid] = *summary
				}
			}
			for _, p := range req.People {
				sid, pid := strings.TrimSpace(p.SceneID), strings.TrimSpace(p.PersonID)
				if sid == "" || pid == "" {
					continue
				}
				key := sid + "|" + pid
				if _, seen := res.People[key]; seen {
					continue
				}
				if summary := readPersonSummaryOn(ctx, conn, sid, pid); summary != nil {
					res.People[key] = *summary
				}
			}
			for _, m := range req.Messages {
				sid, mid := strings.TrimSpace(m.SceneID), strings.TrimSpace(m.MessageID)
				if sid == "" || mid == "" {
					continue
				}
				key := sid + "|" + mid
				if _, seen := res.Messages[key]; seen {
					continue
				}
				nb, e := messagerelations.ReadNeighborhoodOn(ctx, conn, sid, mid)
				if e == nil && nb.Item != nil {
					res.Messages[key] = *nb.Item
				}
			}
			return json.Marshal(res)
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
}
