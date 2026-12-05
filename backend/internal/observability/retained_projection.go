package observability

import (
	"encoding/json"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

// retainedProjection is separate from JSON/human sink encoding. Fields are the
// already captured snapshot, so custom marshalers are never called twice.
// Native Event correlation fields supply flow context; Fields supplies the
// source context spread and can override it. Source always regenerates message.
func retainedProjection(e Event, fields json.RawMessage) ([]byte, string, error) {
	var context *jsjson.Object
	if len(fields) > 0 {
		value, err := jsjson.ParseBytes(fields)
		if err != nil {
			return nil, "", err
		}
		context = retainedObject(value)
	}
	row := sourceLogRow(e, context)
	encoded, err := jsjson.Marshal(row)
	if err != nil {
		return nil, "", err
	}
	return append(encoded, '\n'), retainedText(retainedGet(row, "level")), nil
}

// sourceLogRow is a pure projection shared by source retention and delivery.
// Its context is an already owned snapshot; it never invokes caller code.
func sourceLogRow(e Event, context *jsjson.Object) *jsjson.Object {
	row, _ := jsjson.NewObject(
		jsjson.Member{Key: "id", Value: e.ID},
		jsjson.Member{Key: "at", Value: e.At.UTC().Format("2006-01-02T15:04:05.000Z")},
		jsjson.Member{Key: "level", Value: e.Level},
		jsjson.Member{Key: "module", Value: e.Module},
		jsjson.Member{Key: "code", Value: e.Code},
	)
	for _, entry := range []struct{ key, value string }{
		{"requestId", e.RequestID}, {"traceId", e.TraceID}, {"sceneId", e.SceneID},
		{"turnId", e.TurnID}, {"stage", e.Stage},
	} {
		if entry.value != "" {
			row.Set(entry.key, entry.value)
		}
	}
	if e.DurationMS != 0 {
		row.Set("durationMs", e.DurationMS)
	}

	if context != nil {
		for _, member := range context.Members() {
			row.Set(member.Key, member.Value)
		}
	}
	if retainedGet(row, "role") == "thinker" {
		row.Set("role", "replyer")
	}
	if d := e.Diagnostic; d != nil {
		if d.Operation != "" {
			row.Set("operation", d.Operation)
		}
		if d.Status != "" {
			row.Set("status", d.Status)
		}
		if d.Failure != nil {
			f := d.Failure
			root, _ := jsjson.NewObject(jsjson.Member{Key: "errorCode", Value: f.Code})
			if f.Detail != "" {
				root.Set("errorMessage", f.Detail)
			}
			if f.SystemCode != "" {
				root.Set("systemCode", f.SystemCode)
			}
			if f.HTTPStatus != 0 {
				root.Set("httpStatus", float64(f.HTTPStatus))
			}
			if f.Retryable != nil {
				context, _ := jsjson.NewObject(jsjson.Member{Key: "retryable", Value: *f.Retryable})
				root.Set("errorContext", context)
			}
			row.Set("rootCause", root)
		}
		if d.Reference {
			row.Set("outcomeSummary", true)
		}
		row.Set("summary", d.Summary)
		row.Set("message", d.Summary)
	} else {
		row.Set("message", retainedReadable(row))
	}
	return row
}
