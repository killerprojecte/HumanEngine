package jsjson

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// ParseObjectFields returns selected top-level values without materializing
// the rest. Validate strict UTF-8 JSON comprehensively before skipping any
// field. Alternate legacy JSON/WTF-8 uses the ordinary parser.
func ParseObjectFields(text string, keep func(string) bool) (*Object, error) {
	p := parser{text: text}
	p.space()
	if p.pos >= len(text) || text[p.pos] != '{' || !utf8.ValidString(text) || !json.Valid([]byte(text)) {
		v, err := Parse(text)
		if err != nil {
			return nil, err
		}
		o, ok := v.(*Object)
		if !ok {
			return nil, errors.New("assertion_record_object_required")
		}
		projected := new(Object)
		for _, field := range o.members {
			if keep(field.Key) {
				projected.set(field.Key, field.Value)
			}
		}
		return projected, nil
	}
	p.pos++
	p.space()
	o := new(Object)
	if p.take('}') {
		return o, nil
	}
	for {
		start := p.pos + 1
		end := start + plainJSONPrefix(text[start:])
		var key string
		if end < len(text) && text[end] == '"' {
			key = text[start:end]
			p.pos = end + 1
		} else {
			var err error
			key, err = p.string()
			if err != nil {
				return nil, err
			}
		}
		p.space()
		p.pos++ // colon, already validated
		p.space()
		if keep(key) {
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			// Keep the same no-retention property as ordinary Parse.
			o.set(strings.Clone(key), v)
		} else {
			p.skipValidatedValue()
		}
		p.space()
		if p.take('}') {
			return o, nil
		}
		p.pos++ // comma
		p.space()
	}
}

// The following methods are only used after the entire JSON document passed
// the syntax check; they locate boundaries without decoding unused strings.
func (p *parser) skipValidatedValue() {
	switch p.text[p.pos] {
	case '"':
		p.skipValidatedString()
	case '{', '[':
		depth := 1
		p.pos++
		for depth != 0 {
			switch p.text[p.pos] {
			case '"':
				p.skipValidatedString()
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
			p.pos++
		}
	default:
		for p.pos < len(p.text) {
			switch p.text[p.pos] {
			case ',', ']', '}', ' ', '\t', '\r', '\n':
				return
			}
			p.pos++
		}
	}
}

func (p *parser) skipValidatedString() {
	p.pos++
	for {
		switch p.text[p.pos] {
		case '"':
			p.pos++
			return
		case '\\':
			p.pos++
		}
		p.pos++
	}
}
