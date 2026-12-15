package jsjson

import "testing"

func TestParseObjectFieldsProjection(t *testing.T) {
	keep := func(k string) bool { return k == "id" || k == "scope" }
	for _, raw := range []string{
		`{"scope": {"nested": ["\"}",{"a":"}["},false]}, "skip":[{},{"ignored":["x","\"",42]}], "id":"first","\u0069d":"last"}`,
		`{"id":"\ud800","skip":"\udc00","scope":"ok"}`,
		"{\"scope\":\"x\",\"id\":\"\xed\xa0\x80\",\"never\":{}}",
		`{"scope":null,"never":1e999,"id":1e999}`,
	} {
		v, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		want := v.(*Object)
		got, err := ParseObjectFields(raw, keep)
		if err != nil {
			t.Fatal(err)
		}
		if got.Len() != 2 {
			t.Fatalf("projected unexpected fields: %v", got.Keys())
		}
		for _, key := range []string{"id", "scope"} {
			w, _ := want.Get(key)
			g, _ := got.Get(key)
			ws, we := Stringify(w)
			gs, ge := Stringify(g)
			if we != ge || ws != gs {
				t.Fatalf("wrong projection for %s: %q vs %q", key, ws, gs)
			}
		}
	}
	for _, bad := range []string{`[]`, `{"id":"valid","skip":[1,2,]}`, "{\"id\":\"ok\",\"skip\":\"\xff\"}"} {
		if _, err := ParseObjectFields(bad, keep); err == nil {
			t.Fatalf("accepted invalid object %q", bad)
		}
	}
}

func BenchmarkFullAndProjectedRecord(b *testing.B) {
	const raw = `{"id":"case-3","scope":{"kind":"scene","sceneId":"fixture-s","personId":"p"},"learnedAt":"2026-01-02T00:00:00Z","status":"active","kind":"experience","origin":"learned","sources":[{"sceneId":"fixture-s","messageId":"recent-123","senderId":"p","eventRef":{"eventId":"source-fixture","revision":1,"deletionEpoch":0}},{"sceneId":"fixture-s","messageId":"recent-456","senderId":"q"}],"confidence":0.85,"content":"Synthetic discussion and observations for measuring the selection path."}`
	keep := func(k string) bool { return k == "id" || k == "scope" || k == "learnedAt" || k == "internalUse" }
	for _, pair := range []struct {
		name string
		fn   func() error
	}{
		{"full", func() error { _, e := Parse(raw); return e }},
		{"projection", func() error { _, e := ParseObjectFields(raw, keep); return e }},
	} {
		b.Run(pair.name, func(b *testing.B) {
			for b.Loop() {
				if e := pair.fn(); e != nil {
					b.Fatal(e)
				}
			}
		})
	}
}

func FuzzParseObjectFieldsMatchesParse(f *testing.F) {
	for _, seed := range []string{
		`{"skip":[{},"} ] \"",2147483647,true,null],"id":"a","\u0069d":"b","scope":{"personId":"p"}}`,
		`{"learnedAt":"2026-01-01","id":"\ud800","skip":"\udc00","internalUse":false}`,
		`{"id":1e999,"scope":{"id":null},"x":[1e-999]}`,
		`{"id":"a","bad":[1,]}`, `[]`, "", "{\"id\":\"\xed\xa0\x80\",\"scope\":null}",
	} {
		f.Add(seed)
	}
	keep := func(k string) bool { return k == "id" || k == "scope" || k == "learnedAt" || k == "internalUse" }
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 8192 {
			t.Skip()
		}
		value, err := Parse(text)
		got, projErr := ParseObjectFields(text, keep)
		full, object := value.(*Object)
		if err != nil || !object {
			if projErr == nil {
				t.Fatalf("accepted non-object: %q", text)
			}
			return
		}
		if projErr != nil {
			t.Fatal(projErr)
		}
		want := new(Object)
		for _, field := range full.Members() {
			if keep(field.Key) {
				want.set(field.Key, field.Value)
			}
		}
		w, we := Stringify(want)
		g, ge := Stringify(got)
		if we != ge || w != g {
			t.Fatalf("projection differs: %q != %q", w, g)
		}
	})
}
