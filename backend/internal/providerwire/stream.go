package providerwire

import (
	"encoding/json"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerfault"
	"io"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

type StreamError struct {
	Upstream               providerfault.Detail `json:"-"`
	Message, Code          string
	Event, Field           string
	Frame                  int
	OutputIndex, PartIndex *int
}

func (e *StreamError) Error() string { return e.Message }
func streamFail(m string, codes ...string) {
	code := m
	if len(codes) > 0 {
		code = codes[0]
	}
	panic(&StreamError{Message: m, Code: code})
}
func invalid() { streamFail("invalid_provider_stream") }
func so(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		invalid()
	}
	return m
}
func sl(v any) []any {
	a, ok := v.([]any)
	if !ok {
		invalid()
	}
	return a
}
func ss(v any) string {
	s, ok := v.(string)
	if !ok {
		invalid()
	}
	return s
}
func si(v any) int {
	n, ok := v.(float64)
	if !ok || math.Trunc(n) != n || n < 0 || n >= 65536 {
		invalid()
	}
	return int(n)
}

// SSE deltas carry JS strings; a surrogate pair can span two frames. Keep
// code units in a growing buffer instead of re-encoding the entire prefix for
// each fragment. Only Chat needs to publish the reduced fields: Responses
// returns its validated terminal snapshot.
type streamUnits []uint16

func codeUnits(v any) streamUnits {
	switch x := v.(type) {
	case nil:
		return nil
	case streamUnits:
		return x
	default:
		units, err := jsjson.UTF16(ss(v))
		if err != nil {
			invalid()
		}
		return units
	}
}

func appendStream(m map[string]any, k string, v any, progress func()) {
	s := ss(v)
	m[k] = append(codeUnits(m[k]), codeUnits(s)...)
	if trimJS(s) != "" {
		progress()
	}
}

func finishStreamFields(m map[string]any) {
	for k, v := range m {
		if units, ok := v.(streamUnits); ok {
			m[k] = jsjson.FromUTF16(units)
		}
	}
}

// streamMismatch compares only fields which contribute to visible output or
// tool identity. Provider annotations, timing and other metadata may change
// between the streamed and terminal representations.
func streamMismatch(final, partial any, path string) string {
	if partial == nil {
		return ""
	}
	switch p := partial.(type) {
	case string, streamUnits:
		if f, ok := final.(string); ok && prefixJS(f, codeUnits(p)) {
			return ""
		}
	case []any:
		if f, ok := final.([]any); ok && len(f) >= len(p) {
			for i, v := range p {
				if field := streamMismatch(f[i], v, path); field != "" {
					return field
				}
			}
			return ""
		}
	case map[string]any:
		if f, ok := final.(map[string]any); ok {
			for _, key := range []string{"id", "call_id", "type", "name", "role"} {
				if v, exists := p[key]; exists && !reflect.DeepEqual(f[key], v) {
					return key
				}
			}
			for _, key := range []string{"arguments", "content", "summary", "text", "refusal"} {
				if field := streamMismatch(f[key], p[key], key); field != "" {
					return field
				}
			}
			return ""
		}
	default:
		if reflect.DeepEqual(final, partial) {
			return ""
		}
	}
	return path
}
func streamConflict(code, field string, index *int) {
	panic(&StreamError{Message: "invalid_provider_stream", Code: code, Field: field, OutputIndex: index})
}
func validateStreamArguments(v any) {
	defer func() {
		if recover() != nil {
			streamFail("incomplete_model_response")
		}
	}()
	x, e := parseStreamJSON(ss(v))
	if e != nil {
		streamFail("incomplete_model_response")
	}
	if _, ok := x.(map[string]any); !ok {
		streamFail("incomplete_model_response")
	}
}

type chatStream struct {
	result   map[string]any
	choices  map[int]map[string]any
	tools    map[int]map[int]map[string]any
	progress func(string)
}

func (c *chatStream) event(d map[string]any) {
	if d["type"] == "error" || truth(d["error"]) {
		streamFail("provider_stream_error", "provider_stream_upstream_error")
	}
	if _, ok := d["choices"].([]any); !ok {
		if t, ok := d["type"].(string); ok && strings.HasPrefix(t, "response.") {
			streamFail("invalid_provider_stream", "provider_stream_protocol_mismatch")
		}
	}
	for _, k := range []string{"id", "model", "created", "system_fingerprint", "service_tier"} {
		if v, ok := d[k]; ok {
			if old, exists := c.result[k]; k == "id" && exists && !reflect.DeepEqual(old, v) {
				invalid()
			}
			c.result[k] = v
		}
	}
	if d["usage"] != nil {
		c.result["usage"] = so(d["usage"])
	}
	for _, raw := range sl(d["choices"]) {
		chunk := so(raw)
		idx := si(chunk["index"])
		choice := c.choices[idx]
		if choice == nil {
			choice = map[string]any{"index": float64(idx), "message": map[string]any{"role": "assistant"}, "finish_reason": nil}
			c.choices[idx] = choice
		}
		if choice["finish_reason"] != nil {
			invalid()
		}
		delta := so(chunk["delta"])
		message := so(choice["message"])
		if role, ok := delta["role"]; ok && role != "assistant" {
			invalid()
		}
		for _, k := range []string{"content", "reasoning_content", "reasoning", "refusal"} {
			if delta[k] != nil {
				kind := "text"
				if strings.HasPrefix(k, "reasoning") {
					kind = "reasoning"
				}
				appendStream(message, k, delta[k], func() { c.progress(kind) })
			} else if v, ok := delta[k]; k == "content" && ok && v == nil {
				if _, exists := message[k]; !exists {
					message[k] = nil
				}
			}
		}
		if raw, ok := delta["tool_calls"]; ok {
			calls := c.tools[idx]
			if calls == nil {
				calls = map[int]map[string]any{}
				c.tools[idx] = calls
			}
			for _, raw := range sl(raw) {
				part := so(raw)
				i := si(part["index"])
				call := calls[i]
				if call == nil {
					call = map[string]any{"function": map[string]any{}}
					calls[i] = call
				}
				for _, k := range []string{"id", "type"} {
					if v, ok := part[k]; ok {
						if old, exists := call[k]; exists && !reflect.DeepEqual(old, v) {
							invalid()
						}
						call[k] = ss(v)
					}
				}
				if raw, ok := part["function"]; ok {
					fn := so(raw)
					target := so(call["function"])
					if v, ok := fn["name"]; ok {
						appendStream(target, "name", v, func() {})
					}
					if v, ok := fn["arguments"]; ok {
						appendStream(target, "arguments", v, func() { c.progress("tool") })
					}
				}
			}
		}
		if chunk["finish_reason"] != nil {
			choice["finish_reason"] = ss(chunk["finish_reason"])
		}
	}
}
func sortedStreamKeys[T any](m map[int]T) []int {
	a := make([]int, 0, len(m))
	for k := range m {
		a = append(a, k)
	}
	sort.Ints(a)
	return a
}
func (c *chatStream) finish() map[string]any {
	if c.choices[0] == nil {
		streamFail("incomplete_model_response")
	}
	choices := []any{}
	for _, i := range sortedStreamKeys(c.choices) {
		choice := c.choices[i]
		if choice["finish_reason"] != "stop" && choice["finish_reason"] != "tool_calls" {
			streamFail("incomplete_model_response")
		}
		finishStreamFields(so(choice["message"]))
		calls, exists := c.tools[i]
		if exists {
			a := []any{}
			for pos, j := range sortedStreamKeys(calls) {
				call := calls[j]
				finishStreamFields(so(call["function"]))
				if j != pos || !truth(call["id"]) || call["type"] != "function" || !truth(so(call["function"])["name"]) {
					invalid()
				}
				validateStreamArguments(so(call["function"])["arguments"])
				a = append(a, call)
			}
			so(choice["message"])["tool_calls"] = a
		}
		if choice["finish_reason"] == "tool_calls" && len(calls) == 0 {
			streamFail("incomplete_model_response")
		}
		choices = append(choices, choice)
	}
	c.result["object"] = "chat.completion"
	c.result["choices"] = choices
	return c.result
}

type responsesStream struct {
	items    map[int]map[string]any
	lengths  map[string]int
	id       any
	hasID    bool
	progress func(string)
}

func (r *responsesStream) record(index int, path string, value any, kind string) {
	switch value.(type) {
	case string, streamUnits:
	default:
		return
	}
	units := codeUnits(value)
	key := strconv.Itoa(index) + ":" + path
	old := r.lengths[key]
	if len(units) <= old {
		return
	}
	r.lengths[key] = len(units)
	if trimJS(jsjson.FromUTF16(units[old:])) != "" {
		r.progress(kind)
	}
}

func (r *responsesStream) observeField(index int, itemType any, k string, i int, field string, value any) {
	kind := "text"
	if itemType == "reasoning" {
		kind = "reasoning"
	} else if itemType != "message" {
		return
	}
	r.record(index, k+":"+strconv.Itoa(i)+":"+field, value, kind)
}

func (r *responsesStream) observePart(index int, itemType any, k string, i int, part map[string]any) {
	for _, field := range []string{"text", "refusal"} {
		if part[field] != nil {
			r.observeField(index, itemType, k, i, field, part[field])
		}
	}
}

func (r *responsesStream) observe(index int, item map[string]any) {
	if item["type"] == "function_call" {
		r.record(index, "arguments", item["arguments"], "tool")
		return
	}
	for _, k := range []string{"content", "summary"} {
		parts, _ := item[k].([]any)
		for i, raw := range parts {
			part, _ := raw.(map[string]any)
			r.observePart(index, item["type"], k, i, part)
		}
	}
}
func (r *responsesStream) event(d map[string]any) map[string]any {
	if _, ok := d["type"]; !ok {
		if _, ok := d["choices"].([]any); ok {
			streamFail("invalid_provider_stream", "provider_stream_protocol_mismatch")
		}
		if truth(d["error"]) {
			streamFail("provider_stream_error", "provider_stream_upstream_error")
		}
	}
	t := ss(d["type"])
	if t == "error" || t == "response.failed" || t == "response.incomplete" {
		streamFail("provider_stream_error", "provider_stream_upstream_error")
	}
	if t == "response.created" || t == "response.in_progress" || t == "response.completed" {
		res := so(d["response"])
		if r.hasID && !reflect.DeepEqual(r.id, res["id"]) {
			streamConflict("provider_stream_identity_mismatch", "response.id", nil)
		}
		r.id = res["id"]
		_, r.hasID = res["id"]
		if t != "response.completed" {
			return nil
		}
		if res["status"] != "completed" || truth(res["error"]) || truth(res["incomplete_details"]) {
			streamFail("incomplete_model_response")
		}
		output := sl(res["output"])
		for i, partial := range r.items {
			if i >= len(output) {
				streamConflict("provider_stream_snapshot_conflict", "output", &i)
			}
			if field := streamMismatch(output[i], partial, "output"); field != "" {
				streamConflict("provider_stream_snapshot_conflict", field, &i)
			}
		}
		for i, raw := range output {
			item := so(raw)
			if item["type"] == "function_call" {
				validateStreamArguments(item["arguments"])
			}
			if status, ok := item["status"]; ok && status != "completed" {
				streamFail("incomplete_model_response")
			}
			r.observe(i, item)
		}
		return res
	}
	if t == "response.output_item.added" || t == "response.output_item.done" {
		i := si(d["output_index"])
		item := so(d["item"])
		if prev := r.items[i]; prev != nil {
			if strings.HasSuffix(t, ".added") {
				streamConflict("provider_stream_snapshot_conflict", "output_index", &i)
			}
			if field := streamMismatch(item, prev, "output"); field != "" {
				streamConflict("provider_stream_snapshot_conflict", field, &i)
			}
		}
		r.items[i] = item
		r.observe(i, item)
		return nil
	}
	fields := map[string][3]string{"response.output_text.delta": {"content", "text", "content_index"}, "response.refusal.delta": {"content", "refusal", "content_index"}, "response.reasoning_summary_text.delta": {"summary", "text", "summary_index"}, "response.reasoning_text.delta": {"content", "text", "content_index"}, "response.function_call_arguments.delta": {"", "arguments", ""}}
	field, ok := fields[t]
	done := false
	if strings.HasSuffix(t, ".done") {
		field, ok = fields[strings.TrimSuffix(t, ".done")+".delta"]
		done = ok
	}
	added := t == "response.content_part.added" || t == "response.reasoning_summary_part.added"
	partDone := t == "response.content_part.done" || t == "response.reasoning_summary_part.done"
	if !ok && !added && !partDone {
		return nil
	}
	i := si(d["output_index"])
	item := r.items[i]
	if item == nil {
		streamFail("invalid_provider_stream", "provider_stream_missing_item")
	}
	if id, ok := d["item_id"]; ok && !reflect.DeepEqual(item["id"], id) {
		streamConflict("provider_stream_identity_mismatch", "item_id", &i)
	}
	if added || partDone {
		k, indexKey := "content", "content_index"
		if strings.Contains(t, "summary") {
			k, indexKey = "summary", "summary_index"
		}
		parts := []any{}
		if v, exists := item[k]; exists {
			parts = sl(v)
		}
		idx := si(d[indexKey])
		if partDone {
			if idx >= len(parts) {
				streamConflict("provider_stream_missing_part", indexKey, &i)
			}
			if field := streamMismatch(d["part"], parts[idx], k); field != "" {
				streamConflict("provider_stream_snapshot_conflict", field, &i)
			}
			parts[idx] = so(d["part"])
		} else {
			if idx != len(parts) {
				streamFail("invalid_provider_stream", "provider_stream_missing_part")
			}
			parts = append(parts, so(d["part"]))
		}
		item[k] = parts
		r.observePart(i, item["type"], k, idx, so(parts[idx]))
	} else {
		target := item
		var idx int
		if field[2] != "" {
			parts := sl(item[field[0]])
			idx = si(d[field[2]])
			if idx >= len(parts) {
				streamFail("invalid_provider_stream", "provider_stream_missing_part")
			}
			target = so(parts[idx])
		}
		if done {
			v := d[field[1]]
			partial, exists := target[field[1]]
			if !exists {
				partial = streamUndefined{}
			}
			if key := streamMismatch(v, partial, field[1]); key != "" {
				streamConflict("provider_stream_snapshot_conflict", key, &i)
			}
			target[field[1]] = ss(v)
		} else {
			appendStream(target, field[1], d["delta"], func() {})
		}
		if field[2] != "" {
			r.observeField(i, item["type"], field[0], idx, field[1], target[field[1]])
		} else if item["type"] == "function_call" {
			r.record(i, "arguments", target["arguments"], "tool")
		}
	}
	return nil
}

const streamByteLimit = 8 * 1024 * 1024

type streamReduction struct {
	protocol    string
	frames      int
	lastEvent   string
	diagnostics providerfault.Projector
	chat        chatStream
	responses   responsesStream
}

func newStreamReduction(protocol string, progress func(string), diagnostics providerfault.Projector) streamReduction {
	if progress == nil {
		progress = func(string) {}
	}
	reduction := streamReduction{protocol: protocol, diagnostics: diagnostics}
	if protocol == "openai-chat" {
		reduction.chat = chatStream{map[string]any{}, map[int]map[string]any{}, map[int]map[int]map[string]any{}, progress}
	} else {
		reduction.responses = responsesStream{items: map[int]map[string]any{}, lengths: map[string]int{}, progress: progress}
	}
	return reduction
}

func (s *streamReduction) event(name, payload string) map[string]any {
	s.frames++
	var data Object
	defer func() {
		if cause := recover(); cause != nil {
			if e, ok := cause.(*StreamError); ok {
				e.Frame = s.frames
				// Keep explicit provider failure text even when a proxy omits
				// the matching payload type in a named error/failed event.
				explicitFailure := name == "response.failed" || name == "response.incomplete"
				if e.Code == "provider_stream_upstream_error" || e.Code == "incomplete_model_response" || (e.Code == "provider_stream_event_mismatch" && explicitFailure) {
					if name == "error" && data == nil && len(payload) <= 16<<10 {
						e.Upstream = s.diagnostics.Payload([]byte(payload))
					} else {
						e.Upstream = s.diagnostics.Envelope(data)
					}
				}

				e.Event = safeStreamEvent(data["type"])
				if explicitFailure && e.Event == "" {
					e.Event = name
				}
				if name == "error" || e.Event == "error" || (s.protocol == "openai-chat" && truth(data["error"])) {
					e.Event = "error"
				} else if s.protocol == "openai-chat" {
					e.Event = "chat.chunk"
				}
				if e.OutputIndex == nil {
					e.OutputIndex = diagnosticIndex(data["output_index"])
				}
				e.PartIndex = diagnosticIndex(data["content_index"])
				if e.PartIndex == nil {
					e.PartIndex = diagnosticIndex(data["summary_index"])
				}
			}
			panic(cause)
		}
	}()
	if name == "error" {
		// Preserve event position metadata without trusting other fields.
		if len(payload) <= 16<<10 {
			_ = json.Unmarshal([]byte(payload), &data)
		}
		streamFail("provider_stream_error", "provider_stream_upstream_error")
	}
	if payload == "[DONE]" {
		if s.protocol != "openai-chat" {
			streamFail("incomplete_model_response")
		}
		return s.chat.finish()
	}
	raw, err := parseStreamJSON(payload)
	if err != nil {
		streamFail("invalid_provider_stream", "provider_stream_invalid_json")
	}
	parsed := so(raw)
	data = parsed
	s.lastEvent = safeStreamEvent(parsed["type"])
	if s.protocol == "openai-chat" {
		s.lastEvent = "chat.chunk"
	}
	if s.protocol == "openai-chat" {
		s.chat.event(parsed)
		return nil
	}
	// Some gateways explicitly use the default SSE "message" envelope.
	// The payload still must identify the Responses event; explicit named
	// events cannot claim a different payload type.
	payloadType, _ := parsed["type"].(string)
	defaultEnvelope := name == "message" && (strings.HasPrefix(payloadType, "response.") || payloadType == "error")
	if name != "" && !defaultEnvelope && payloadType != name {
		streamFail("invalid_provider_stream", "provider_stream_event_mismatch")
	}
	return s.responses.event(parsed)
}

func (s *streamReduction) terminalFailure(message, code string) {
	panic(&StreamError{Message: message, Code: code, Frame: s.frames, Event: s.lastEvent})
}

func recoverStream(result *map[string]any, err *error) {
	if p := recover(); p != nil {
		*result = nil
		if e, ok := p.(*StreamError); ok {
			*err = e
		} else {
			*err = &StreamError{Message: "provider_stream_error", Code: "provider_stream_transport_error"}
		}
	}
}

// ReadStream consumes SSE and closes the response body. Limits match the source protocol.
func ReadStream(body io.ReadCloser, protocol string, progress func(string)) (map[string]any, error) {
	return ReadStreamWithDiagnostics(body, protocol, progress, providerfault.Projector{})
}

// ReadStreamWithDiagnostics also strips echoes of the particular request.
func ReadStreamWithDiagnostics(body io.ReadCloser, protocol string, progress func(string), diagnostics providerfault.Projector) (result map[string]any, err error) {
	defer recoverStream(&result, &err)
	if body == nil {
		streamFail("incomplete_model_response")
	}
	defer body.Close()
	reduction := newStreamReduction(protocol, progress, diagnostics)
	var line strings.Builder
	data := []string{}
	eventName := ""
	skipLF := false
	bytesRead := 0
	firstDecoded := true
	pending := []byte{}
	buf := make([]byte, 32768)
	dispatch := func() {
		if len(data) == 0 {
			eventName = ""
			return
		}
		payload := strings.Join(data, "\n")
		data = nil
		event := eventName
		eventName = ""
		result = reduction.event(event, payload)
	}
	consume := func() {
		current := line.String()
		line.Reset()
		if current == "" {
			dispatch()
			return
		}
		if strings.HasPrefix(current, ":") {
			return
		}
		field, value, found := strings.Cut(current, ":")
		if !found {
			value = ""
		}
		value = strings.TrimPrefix(value, " ")
		if field == "data" {
			data = append(data, value)
		} else if field == "event" {
			eventName = value
		}
	}
	for result == nil {
		n, readErr := body.Read(buf)
		if n > 0 {
			bytesRead += n
			if bytesRead > streamByteLimit {
				streamFail("provider_response_too_large")
			}
			pending = append(pending, buf[:n]...)
			end := len(pending)
			for end > 0 && !utf8.Valid(pending[:end]) {
				if len(pending)-end >= 3 {
					streamFail("provider_stream_error", "provider_stream_invalid_utf8")
				}
				end--
			}
			if end < len(pending) && utf8.FullRune(pending[end:]) {
				streamFail("provider_stream_error", "provider_stream_invalid_utf8")
			}
			text := string(pending[:end])
			if firstDecoded && text != "" {
				text = strings.TrimPrefix(text, "\ufeff")
				firstDecoded = false
			}
			pending = append(pending[:0], pending[end:]...)
			for _, ch := range text {
				if skipLF && ch == '\n' {
					skipLF = false
					continue
				}
				skipLF = false
				if ch == '\r' || ch == '\n' {
					skipLF = ch == '\r'
					consume()
					if result != nil {
						break
					}
				} else {
					line.WriteRune(ch)
				}
			}
		}
		if result != nil {
			return result, nil
		}
		if readErr != nil {
			if readErr == io.EOF {
				if len(pending) > 0 {
					streamFail("provider_stream_error", "provider_stream_invalid_utf8")
				}
				reduction.terminalFailure("incomplete_model_response", "incomplete_model_response")
			}
			reduction.terminalFailure("provider_stream_error", "provider_stream_transport_error")
		}
	}
	return result, nil
}
func trimJS(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r == '\u0009' || r == '\u000b' || r == '\u000c' || r == '\u0020' || r == '\u00a0' || r == '\ufeff' || r == '\u000a' || r == '\u000d' || r == '\u2028' || r == '\u2029' || r == '\u1680' || r >= '\u2000' && r <= '\u200a' || r == '\u202f' || r == '\u205f' || r == '\u3000'
	})
}
func prefixJS(s string, p streamUnits) bool {
	a, e := jsjson.UTF16(s)
	return e == nil && len(a) >= len(p) && slices.Equal(a[:len(p)], p)
}
func parseStreamJSON(s string) (any, error) {
	v, e := jsjson.Parse(s)
	if e != nil {
		return nil, e
	}
	return streamPlainValue(v), nil
}
func streamPlainValue(v any) any {
	switch x := v.(type) {
	case *jsjson.Object:
		m := map[string]any{}
		for _, p := range x.Members() {
			m[p.Key] = streamPlainValue(p.Value)
		}
		return m
	case []any:
		a := make([]any, len(x))
		for i, v := range x {
			a[i] = streamPlainValue(v)
		}
		return a
	}
	return v
}

type streamUndefined struct{}

func diagnosticIndex(value any) *int {
	n, ok := value.(float64)
	if !ok || n < 0 || n >= 65536 || math.Trunc(n) != n {
		return nil
	}
	i := int(n)
	return &i
}

func safeStreamEvent(value any) string {
	s, _ := value.(string)
	switch s {
	case "error", "response.created", "response.in_progress", "response.completed", "response.failed", "response.incomplete",
		"response.output_item.added", "response.output_item.done", "response.content_part.added", "response.content_part.done",
		"response.output_text.delta", "response.output_text.done", "response.refusal.delta", "response.refusal.done",
		"response.function_call_arguments.delta", "response.function_call_arguments.done",
		"response.reasoning_text.delta", "response.reasoning_text.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
		"response.reasoning_summary_text.delta", "response.reasoning_summary_text.done":
		return s
	default:
		return ""
	}
}
