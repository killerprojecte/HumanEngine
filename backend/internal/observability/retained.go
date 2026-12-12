package observability

import "slices"

// Retention limits are source product policy, independent of asynchronous sink
// admission. Oversized records still go to sinks; only the retained view omits them.
const retainedRecordLimit = 500
const retainedByteLimit = 4 * 1024 * 1024

type retainedRecord struct {
	json  []byte
	level string
}
type retainedLogs struct {
	rows               []retainedRecord
	bytes              int
	evicted, oversized uint64
}

func (r *retainedLogs) add(data []byte, level string) {
	if len(data) > retainedByteLimit {
		r.oversized++
		return
	}
	r.rows = append(r.rows, retainedRecord{append([]byte(nil), data...), level})
	r.bytes += len(data)
	for len(r.rows) > retainedRecordLimit || r.bytes > retainedByteLimit {
		r.bytes -= len(r.rows[0].json)
		r.rows[0] = retainedRecord{}
		r.rows = r.rows[1:]
		r.evicted++
	}
}

type RetentionStatus struct {
	Records      int
	Bytes        int
	RecentErrors int
	Evicted      uint64
	Oversized    uint64
}

func (l *Logger) Retention() RetentionStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.retained.status()
}
func (r *retainedLogs) status() RetentionStatus {
	result := RetentionStatus{Records: len(r.rows), Bytes: r.bytes, Evicted: r.evicted, Oversized: r.oversized}
	for _, row := range r.rows {
		if row.level == "error" {
			result.RecentErrors++
		}
	}
	return result
}

// RetainedJSON returns an owned, newest-first snapshot of the retained Log
// projection. It does not read sinks or generate notices: Store.logs.toReversed()
// is a pure retained read, unlike Store.loggingStatus.
func (l *Logger) RetainedJSON() []byte {
	return l.RecentJSON(0)
}

func (l *Logger) RecentJSON(limit int) []byte {
	l.mu.Lock()
	rows := l.retained.snapshot(limit)
	l.mu.Unlock()
	return retainedJSON(rows)
}

// add owns each immutable payload. Copy just the newest row headers under
// the producer lock: eviction clears slots, never the captured byte slices.
// A non-positive limit is the original full snapshot.
func (r *retainedLogs) snapshot(limit int) []retainedRecord {
	rows := r.rows
	if limit > 0 && limit < len(rows) {
		rows = rows[len(rows)-limit:]
	}
	return slices.Clone(rows)
}

func retainedJSON(rows []retainedRecord) []byte {
	size := len(rows) + 2
	for _, row := range rows {
		size += len(row.json)
	}
	result := make([]byte, 0, size)
	result = append(result, '[')
	for i := len(rows) - 1; i >= 0; i-- {
		if i != len(rows)-1 {
			result = append(result, ',')
		}
		data := rows[i].json
		// Ordinary retained records include the sink newline for byte accounting;
		// source-only degraded notices do not.
		if len(data) > 0 && data[len(data)-1] == '\n' {
			data = data[:len(data)-1]
		}
		result = append(result, data...)
	}
	return append(result, ']')
}
