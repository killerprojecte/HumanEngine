package botruntime

import (
	"math"
	"sync/atomic"
)

// Block width controls structural sharing only, never message admission. Each
// immutable record retains its once-parsed source timestamp beside the body.
const messageBlockWidth = 32

type recordRetention struct{ discarded atomic.Bool }
type messageRecord struct {
	retention    *recordRetention
	body         *Object
	receivedAt   float64
	displayMedia *displayMediaScene
}
type messageBlock struct {
	previous *messageBlock
	rows     []*Object
	records  []*messageRecord
	count    int
}

func appendRecord(root *messageBlock, record *messageRecord) *messageBlock {
	if record.retention == nil {
		record.retention = &recordRetention{}
	}
	if root == nil {
		return &messageBlock{rows: []*Object{record.body}, records: []*messageRecord{record}, count: 1}
	}
	if len(root.rows) < messageBlockWidth {
		return &messageBlock{root.previous, appendRecordValue(root.rows, record.body), appendRecordValue(root.records, record), root.count + 1}
	}
	return &messageBlock{root, []*Object{record.body}, []*messageRecord{record}, root.count + 1}
}
func appendRecordValue[T any](previous []T, next T) []T {
	out := make([]T, len(previous)+1)
	copy(out, previous)
	out[len(previous)] = next
	return out
}

// packMessageBlocks freezes a freshly rebuilt history in one pass. In contrast
// to appendRecord, no intermediate version of a partially filled block is visible.
func packMessageBlocks(rows []*Object, records []*messageRecord) *messageBlock {
	var root *messageBlock
	for start := 0; start < len(rows); start += messageBlockWidth {
		end := min(start+messageBlockWidth, len(rows))
		root = &messageBlock{root, rows[start:end:end], records[start:end:end], end}
	}
	return root
}

func bodyRows(root *messageBlock) []*Object {
	if root == nil {
		return []*Object{}
	}
	r := make([]*Object, root.count)
	at := len(r)
	for b := root; b != nil; b = b.previous {
		at -= len(b.rows)
		copy(r[at:], b.rows)
	}
	return r
}
func bodyRecords(root *messageBlock) []*messageRecord {
	if root == nil {
		return []*messageRecord{}
	}
	r := make([]*messageRecord, root.count)
	at := len(r)
	for b := root; b != nil; b = b.previous {
		at -= len(b.records)
		copy(r[at:], b.records)
	}
	return r
}
func (r *Runtime) appendMessageLocked(s *sceneState, m *Object) {
	r.appendBoundMessageLocked(s, m, nil)
}

func (r *Runtime) appendBoundMessageLocked(s *sceneState, m *Object, managed *displayMediaScene) *messageRecord {
	record := &messageRecord{body: m, receivedAt: r.date(str(get(m, "receivedAt"))), retention: &recordRetention{}, displayMedia: managed}
	s.parsedBodies++
	s.byID[idOf(m)] = record
	s.byBody[m] = record
	s.available[idOf(m)] = get(m, "status") == "available"
	s.messages = append(s.messages, m)
	s.history = appendRecord(s.history, record)
	s.earliest = math.Min(s.earliest, record.receivedAt)
	if !math.IsNaN(record.receivedAt) {
		s.historyIDs.Set(idOf(m), record.receivedAt)
		s.historyEarliest = math.Min(s.historyEarliest, record.receivedAt)
	}
	return record
}
func (r *Runtime) replaceRecordLocked(s *sceneState, old, next *Object) {
	previous := s.byBody[old]
	at := previous.receivedAt
	if get(old, "receivedAt") != get(next, "receivedAt") {
		at = r.date(str(get(next, "receivedAt")))
		s.parsedBodies++
	}
	record := &messageRecord{body: next, receivedAt: at, retention: previous.retention, displayMedia: previous.displayMedia}
	delete(s.byBody, old)
	s.byBody[next] = record
	s.byID[idOf(next)] = record
	s.available[idOf(next)] = get(next, "status") == "available"
	s.historyDirty = true
}
func (r *Runtime) rebuildMessagesLocked(s *sceneState) {
	byID := map[string]*messageRecord{}
	byBody := map[*Object]*messageRecord{}
	available := map[string]bool{}
	rows := append([]*Object(nil), s.messages...)
	records := make([]*messageRecord, len(rows))
	s.earliest = math.Inf(1)
	for i, m := range rows {
		record := s.byBody[m]
		if record == nil {
			panic("message_record_missing")
		}
		byID[idOf(m)] = record
		byBody[m] = record
		available[idOf(m)] = get(m, "status") == "available"
		records[i] = record
		s.earliest = math.Min(s.earliest, record.receivedAt)
	}
	s.history = packMessageBlocks(rows, records)
	s.byID, s.byBody, s.available = byID, byBody, available
}
