package assertionauthority

import (
	"database/sql"
	"errors"
	"math"
	"testing"
)

type parentReadProbe struct {
	readPort
	calls      int
	gate, fail error
}

func (p *parentReadProbe) AssertReady() error { return p.gate }
func (p *parentReadProbe) Revision(id string, v float64, scope string) (*Object, error) {
	p.calls++
	if p.fail != nil {
		return nil, p.fail
	}
	o := new(Object)
	_ = o.Set("version", v)
	_ = o.Set("scope", scope)
	return o, nil
}

func TestParentSlotBoundAndReadiness(t *testing.T) {
	p := new(parentReadProbe)
	m, _ := newSnapshotPorts(p, nil)
	for i := range 65 * 12 {
		v := float64(i%65 + 1)
		row, err := m.Revision("parent", v, "scene:s")
		if err != nil || get(row, "version") != v || len(m.revisions) > 64 {
			t.Fatalf("revision %v: %v", v, err)
		}
	}
	if p.calls >= 65*6 {
		t.Fatalf("65-key cycle caused %d raw reads", p.calls)
	}
	row, err := m.Revision("parent", 65, "scene:t")
	if err != nil || get(row, "scope") != "scene:t" {
		t.Fatalf("cross-scope input: %v", err)
	}
	p.gate = sql.ErrTxDone
	if _, err = m.Revision("parent", 65, "scene:t"); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("escaped memo hit: %v", err)
	}
	p.gate = nil
	p.fail = errors.New("synthetic_read_error")
	if _, err = m.Revision("parent", 66, "scene:t"); !errors.Is(err, p.fail) {
		t.Fatal(err)
	}
	p.fail = nil
	if row, err = m.Revision("parent", 66, "scene:t"); err != nil || get(row, "version") != float64(66) {
		t.Fatalf("retained failed read: %v", err)
	}
	for range 130 {
		if _, err = m.Revision("parent", math.NaN(), "scene:t"); err != nil || len(m.revisions) > 64 {
			t.Fatalf("unbounded non-reflexive key: %v", err)
		}
	}
}
