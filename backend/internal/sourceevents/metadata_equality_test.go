package sourceevents

import (
	"errors"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

func TestParsedMetadataMatchesCanonicalJSON(t *testing.T) {
	when := "2026-10-28T12:00:00Z"
	copied := strings.Clone(when)
	equivalent := "2026-10-28T13:00:00+01:00"
	base := Metadata{Identity: fixtureIdentity(), Ref: Ref{EventID: "event", Revision: 1}, BodyHash: strings.Repeat("a", 64), ObservedAt: when, OccurredAt: &when}
	base.Identity.SenderID = jsjson.FromUTF16([]uint16{0xd800})
	cases := []Metadata{base}
	for _, change := range []func(*Metadata){
		func(m *Metadata) { m.OccurredAt = &copied },
		func(m *Metadata) { m.OccurredAt = &equivalent },
		func(m *Metadata) { m.OccurredAt = nil },
		func(m *Metadata) { m.Identity.SenderID = "�" },
		func(m *Metadata) { m.Identity.SenderID = jsjson.FromUTF16([]uint16{0xdc00}) },
		func(m *Metadata) { m.Ref.Revision = maxSafe },
		func(m *Metadata) { m.Ref.DeletionEpoch = 1 },
		func(m *Metadata) { m.BodyHash = strings.Repeat("b", 64) },
		func(m *Metadata) { m.ObservedAt = equivalent },
	} {
		m := base
		change(&m)
		cases = append(cases, m)
	}
	for i, a := range cases {
		wireA, e := jsjson.Stringify(a.Value())
		if !a.Valid() || e != nil {
			t.Fatalf("case %d: %v", i, e)
		}
		for j, b := range cases {
			wireB, e := jsjson.Stringify(b.Value())
			if e != nil || sameParsedMetadata(a, b) != (wireA == wireB) {
				t.Fatalf("canonical metadata comparison %d/%d err=%v", i, j, e)
			}
		}
	}
}

func TestReadRejectsChangedCurrentRevisionMetadata(t *testing.T) {
	f := newFixture(t, Options{})
	ctx := t.Context()
	change := ingress()
	when := "2026-10-28T12:00:00Z"
	change.OccurredAt = &when
	first, e := f.store.Observe(ctx, change)
	if e != nil || first.Ref == nil {
		t.Fatal(first, e)
	}
	check := func(corrupt bool) {
		t.Helper()
		e := f.store.Read(ctx, func(v *View) error {
			for _, read := range []func(Ref, Identity) (Eligibility, error){v.Current, v.Historical} {
				result, err := read(*first.Ref, change.Identity)
				if corrupt && !errors.Is(err, ErrCorrupt) || !corrupt && (err != nil || !result.Eligible) {
					t.Fatalf("corrupt=%t result=%v err=%v", corrupt, result, err)
				}
			}
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
	}
	check(false)
	for _, stamp := range []any{nil, "2026-10-28T13:00:00+01:00", when} {
		if _, err := f.main.Exec(`UPDATE source_event_revisions SET value=json_set(value,'$.occurredAt',?)`, stamp); err != nil {
			t.Fatal(err)
		}
		check(stamp != when)
	}
}
