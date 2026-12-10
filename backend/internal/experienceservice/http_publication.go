package experienceservice

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"

	"github.com/killerprojecte/HumanEngine/backend/internal/contract"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/profileidentity"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceevents"
)

// OwnedBy rejects borrowed scopes and services from another writer/database.
func (s *Service) OwnedBy(main *sql.DB, authority *recovery.Authority) bool {
	return s != nil && s.main == main && s.authority == authority && s.session == nil && s.bindingError == nil
}

type HTTPRequest struct {
	Operation, SceneID, ID, Status string
	ExpectedVersion                int64
	Options                        ListOptions
}

func httpFailure(err error) (int, []byte, bool) {
	if err == nil {
		return 200, []byte(`{"ok":true}`), true
	}
	switch err.Error() {
	case "experience_unavailable":
		return 404, []byte(`{"error":"Experience unavailable"}`), true
	case "experience_version_conflict", "experience_validation_ineligible", "experience_validation_failed", "experience_activation_ineligible", "experience_invalid_transition":
		return 409, []byte(`{"error":"Experience changed or is not eligible; refresh before reviewing"}`), true
	}
	return 0, nil, false
}

// PublishCurrentHTTPList projects effective status from an authority-fenced
// snapshot. Response versions always identify stored rows, not future writes.
func (s *Service) PublishCurrentHTTPList(ctx context.Context, publisher *recovery.ReadPublisher, request HTTPRequest, emit func(int, []byte) error) (handled bool, err error) {
	if !publisher.OwnedBy(s.main, s.authority) {
		return false, errors.New("experience_publication_requires_root")
	}
	if !s.ports.nativeReads {
		return false, nil
	}
	status := http.StatusOK
	var due []experienceTransition
	read := func(conn *sql.Conn) (body []byte, err error) {
		status = http.StatusOK
		due = due[:0]
		query := func(q string, args ...any) (sourceevents.Rows, error) {
			return conn.QueryContext(ctx, q, args...)
		}
		sources, err := sourceevents.BorrowReadScope(ctx.Err, query)
		if err != nil {
			return nil, err
		}
		c := &RuntimeView{owner: s, sources: sources, scope: sourceevents.RuntimeReadScope{Ready: ctx.Err, Query: query}}
		err = guarded(func() {
			scene := request.SceneID
			k := prop(c.scene(scene), "kind")
			if k != "group" && k != "private" {
				status, body = http.StatusNotFound, []byte(`{"error":"Scene unavailable"}`)
				return
			}
			settings := take(readHTTPSettings(c.values))
			result := AdminResult{Items: []AdminPolicy{}, Coverage: "complete"}
			if c.flags().Enabled {
				now := c.now()
				rows := c.values("SELECT value FROM memory_experience_policies WHERE scene=? ORDER BY id LIMIT ?", scene, 201)
				if len(rows) > 200 {
					rows = rows[:200]
					result.Coverage = "limited"
				}
				policies := make([]Policy, 0, len(rows))
				trials := make(map[string]*Trial, len(rows))
				for _, raw := range rows {
					p := *decode[Policy](raw)
					trial := c.trial(p.ID)
					expireTrial := trial != nil && contains([]string{"trial", "promoted"}, trial.Phase) && expired(trial.ExpiresAt, now)
					suspendPolicy := p.Status == "active" && (expired(p.ExpiresAt, now) || !c.supported(p, false))
					if expireTrial || suspendPolicy {
						due = append(due, experienceTransition{scene: scene, id: p.ID})
					}
					if expireTrial {
						trial.Phase, trial.Reason = "expired", "expiry"
					}
					if suspendPolicy {
						p.Status = "suspended"
						p = applyPolicyPresentationPatch(p, "status")
					}
					trials[p.ID] = trial
					if request.Options.Status == "" || p.Status == request.Options.Status {
						policies = append(policies, p)
					}
				}
				limit := 40
				if request.Options.Limit != nil {
					limit = *request.Options.Limit
				}
				if len(policies) > limit {
					policies = policies[:limit]
					result.Coverage = "limited"
				}
				lookupTrial := func(id string) *Trial { return trials[id] }
				counts := func(scene, id string) map[string]int64 {
					return collectUseCounts(take(query(adminUseCountsSQL, scene, id)))
				}
				receipt := func(id string) (any, bool) {
					rows := c.values("SELECT value FROM memory_experience_validations WHERE id=?", id)
					if len(rows) == 0 {
						return nil, false
					}
					return take(jsjson.Parse(rows[0])), true
				}
				for _, p := range policies {
					result.Items = append(result.Items, adminPolicyRow(p, now, lookupTrial, c.current, c.outcome, counts, receipt))
				}
			}
			body = take(experienceHTTPView(c.values, settings, scene, result))
		})
		return
	}
	accept := func(body []byte) error {
		handled = true
		return emit(status, body)
	}
	err = publisher.Publish(ctx, read, accept)
	if err != nil && !handled && publisher.AwaitLocalIntent(ctx, err) {
		err = publisher.Publish(ctx, read, accept)
	}
	// Never publish work from a rejected/retried snapshot or hold the
	// publisher fence while scheduling background work.
	if err == nil && len(due) != 0 && s.lifecycle != nil {
		s.lifecycle.enqueue(due)
	}
	return
}

// PublishHTTP commits a mutation once, then rechecks its exact witness before
// immutable response acceptance. emit must enqueue owned bytes, never do I/O.
// A failure after COMMIT is an unknown response outcome, never a retry signal.
func (s *Service) PublishHTTP(ctx context.Context, request HTTPRequest, emit func(int, []byte) error) error {
	if !s.OwnedBy(s.main, s.authority) || emit == nil {
		return errors.New("experience_publication_requires_root")
	}
	var witness *recovery.ReadWitness
	status := 200
	var body []byte
	var projectionError error
	err := s.TransactionWithSession(ctx, func(bound *Service, ws *recovery.WriteSession) error {
		var e error
		witness, e = ws.CaptureReadWitness(func() error {
			return guarded(func() {
				scene := take(ws.Query("SELECT value FROM scenes WHERE id=?", take(jsjson.UTF8Text(request.SceneID))))
				real := false
				if scene.Next() {
					var raw string
					check(scene.Scan(&raw))
					o, ok := take(jsjson.Parse(raw)).(*jsjson.Object)
					if ok {
						k, _ := o.Get("kind")
						real = k == "group" || k == "private"
					}
				}
				check(scene.Err())
				check(scene.Close())
				if !real {
					status = 404
					body = []byte(`{"error":"Scene unavailable"}`)
				} else {
					_ = take(httpSettings(ws))
					scope := Context{SceneID: request.SceneID}
					var operationError error
					switch request.Operation {
					case "list":
						result := take(bound.AdminList(ctx, scope, request.Options))
						body, projectionError = bound.httpView(ws, request.SceneID, result)
					case "validate":
						_, operationError = bound.Validate(ctx, scope, request.ID, request.ExpectedVersion)
					case "review":
						_, operationError = bound.Review(ctx, scope, request.ID, request.ExpectedVersion, request.Status, "administrator_review")
					case "delete":
						operationError = bound.Delete(ctx, scope, request.ID, request.ExpectedVersion)
					default:
						fail("experience_http_operation_invalid")
					}
					if request.Operation != "list" {
						var handled bool
						status, body, handled = httpFailure(operationError)
						if !handled {
							check(operationError)
						}
					}
				}
			})
		})
		return e
	})
	if err != nil {
		return err
	}
	return s.authority.Publish(ctx, s.main, func(c *sql.Conn) ([]byte, error) {
		if e := witness.Verify(ctx, c); e != nil {
			return nil, e
		}
		if projectionError != nil {
			return nil, projectionError
		}
		return body, nil
	}, func(b []byte) error { return emit(status, b) })
}

func (s *Service) httpView(ws *recovery.WriteSession, scene string, result AdminResult) ([]byte, error) {
	settings, err := httpSettings(ws)
	if err != nil {
		return nil, err
	}
	return experienceHTTPView((store{ws}).values, settings, scene, result)
}

func experienceHTTPView(values func(string, ...any) []string, settings map[string]any, scene string, result AdminResult) (body []byte, err error) {
	err = guarded(func() {
		name := func(person string) (string, bool) {
			rows := values("SELECT value FROM config WHERE key=?", "identity:"+scene+":"+person)
			if len(rows) == 0 {
				return "", false
			}
			v := take(jsjson.Parse(rows[0]))
			if v == nil {
				fail("experience_identity_null")
			}
			o, ok := v.(*jsjson.Object)
			if !ok {
				return "", false
			}
			v, _ = o.Get("senderDisplayName")
			n, yes, e := profileidentity.DisplayName(v)
			check(e)
			return n, yes
		}
		named := func(o *jsjson.Object, key, person string) {
			if n, ok := name(person); ok {
				check(o.Set(key, n))
			}
		}
		items := []any{}
		for _, row := range result.Items {
			material := row.presentation
			if material == nil {
				material = captureAdminPresentation(row)
			}
			o := cloneReferenceValue(material.policy).(*jsjson.Object)
			check(o.Set("trialEligible", row.TrialEligible))
			check(o.Set("expired", row.Expired))
			if person, present := row.Condition.value().Get("personId"); present {
				named(o, "personName", take(profileidentity.StringValue(person)))
			}

			if t := row.Trial; t != nil {
				trial := object("version", float64(t.Version), "policyVersion", float64(t.PolicyVersion), "evidencePolicyVersion", float64(t.EvidencePolicyVersion), "phase", t.Phase, "createdAt", t.CreatedAt, "expiresAt", t.ExpiresAt, "positiveCount", float64(len(t.Positives)), "instruction", object("id", t.Instruction.ID, "version", float64(t.Instruction.Version)))
				named(trial, "requesterName", t.RequesterID)
				if t.Reason != "" {
					check(trial.Set("reason", t.Reason))
				}
				check(o.Set("trial", trial))
			}
			sources := []any{}
			for i, source := range row.Sources {
				rawSource := material.sources[i]
				v := keepPresentation(rawSource, "observedAt", "code")
				if original, ok := getValue(rawSource, "source").(*jsjson.Object); ok {
					for _, key := range []string{"messageId", "senderId"} {
						if value, yes := original.Get(key); yes {
							check(v.Set(key, cloneReferenceValue(value)))
						}
					}
				}
				named(v, "senderName", source.Source.SenderID)
				sources = append(sources, v)
			}
			check(o.Set("sources", sources))
			if material.validationPresent {
				check(o.Set("validation", cloneReferenceValue(material.validation)))
			}

			check(o.Set("uses", object("exposed", float64(row.Uses["exposed"]), "applied", float64(row.Uses["applied"]), "declined", float64(row.Uses["declined"]))))
			check(validateHTTPView(o))
			items = append(items, o)
		}
		body = take(jsjson.Marshal(object("enabled", settings["memoryExperienceEnabled"], "sceneId", scene, "items", items, "coverage", result.Coverage)))
	})
	return
}

var httpSchemasOnce sync.Once
var httpSchemas *contract.Schemas
var httpSchemasError error

func parseHTTPSettings(raw []byte) (map[string]any, error) {
	httpSchemasOnce.Do(func() { httpSchemas, httpSchemasError = contract.SharedSchemas() })
	if httpSchemasError != nil {
		return nil, httpSchemasError
	}
	return httpSchemas.Parse("Settings", raw)
}

func httpSettings(ws *recovery.WriteSession) (map[string]any, error) {
	return readHTTPSettings((store{ws}).values)
}

func readHTTPSettings(values func(string, ...any) []string) (settings map[string]any, err error) {
	err = guarded(func() {
		rows := values("SELECT value FROM config WHERE key='settings'")
		raw := contract.DefaultSettingsInput()
		if len(rows) > 0 {
			raw = []byte(rows[0])
		}
		settings = take(parseHTTPSettings(raw))
	})
	return
}
