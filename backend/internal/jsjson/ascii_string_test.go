package jsjson

import (
	"strings"
	"testing"
)

func TestASCIIStringPrefix(t *testing.T) {
	prefix := strings.Repeat("AbC0/a+1", 1024)
	for _, tc := range []struct{ input, value, wire string }{
		{`"` + prefix + `"`, prefix, `"` + prefix + `"`},
		{`"` + prefix + `\n\"\\\/"`, prefix + "\n\"\\/", `"` + prefix + `\n\"\\/"`},
		{`"` + prefix + `\ud83d\ude42\ud800é"`, prefix + "🙂\xed\xa0\x80é", `"` + prefix + `🙂\ud800é"`},
	} {
		value, err := Parse(tc.input)
		if err != nil || value != tc.value {
			t.Fatalf("prefix decode mismatch: %v", err)
		}
		checkEncoding(t, value, tc.wire)
	}
	for _, suffix := range []string{"", "\n\"", "\xff\"", `\q"`} {
		if _, err := Parse(`"` + prefix + suffix); err == nil {
			t.Fatalf("invalid suffix %q accepted", suffix)
		}
	}
}

func TestASCIIStringPrefixAllBytes(t *testing.T) {
	for length := 0; length < 33; length++ {
		wire := []byte(strings.Repeat("A", length))
		if got := plainJSONPrefix(string(wire)); got != length {
			t.Fatalf("plain length %d: got %d", length, got)
		}
		for i := range wire {
			for b := range 256 {
				wire[i] = byte(b)
				want := length
				if b < 0x20 || b >= 0x80 || b == '"' || b == '\\' {
					want = i
				}
				if got := plainJSONPrefix(string(wire)); got != want {
					t.Fatalf("length %d, index %d, byte %x: got %d, want %d", length, i, b, got, want)
				}
			}
			wire[i] = 'A'
		}
	}
}

func BenchmarkASCIIString(b *testing.B) {
	for _, tc := range []struct{ name, value string }{
		{"text", "Synthetic receive 43."},
		{"inline-384KiB", strings.Repeat("AbC0/a+1", 48*1024)},
		{"mixed-text", "Synthetic 猫 🙂 with a \"quote\""},
	} {
		b.Run(tc.name+"/parse", func(b *testing.B) {
			wire, err := Stringify(tc.value)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			for b.Loop() {
				_, _ = Parse(wire)
			}
		})
		b.Run(tc.name+"/marshal", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.value)))
			for b.Loop() {
				_, _ = Marshal(tc.value)
			}
		})
	}
}

func TestStringLengthAfterASCIIBlocks(t *testing.T) {
	for n := range 33 {
		prefix := strings.Repeat("A", n)
		for _, tc := range []struct {
			suffix        string
			units, points int
		}{
			{"", 0, 0},
			{"\x00\x7fé🙂\xed\xa0\x80", 6, 5},
			{"\xed\xa0\x80A\xed\xb0\x80", 3, 3},
			{"\xed\xa0\x80\xed\xb0\x80", 0, 0},
			{"\xc0\x80", 0, 0},
			{"é\xff", 0, 0},
		} {
			s := prefix + tc.suffix
			units, unitsErr := UTF16Len(s)
			points, pointsErr := CodePointCount(s)
			if tc.units == 0 && tc.suffix != "" {
				if units != 0 || points != 0 || unitsErr != ErrStringEncoding || pointsErr != ErrStringEncoding {
					t.Fatalf("accepted malformed suffix %q at %d", tc.suffix, n)
				}
			} else if units != n+tc.units || points != n+tc.points || unitsErr != nil || pointsErr != nil {
				t.Fatalf("unexpected length for suffix %q at %d: %d/%d (%v/%v)", tc.suffix, n, units, points, unitsErr, pointsErr)
			}
		}
	}
}
