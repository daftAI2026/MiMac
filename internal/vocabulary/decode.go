// [INPUT] Untrusted document or proposal bytes.
// [OUTPUT] Strict v1 decoding with required fields and legacy defaults.
// [POS] Shared wire format guard.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"strings"
)

// The typed decoder rejects unknown names, case variants and wrong types.
// The token pass additionally requires every field, excludes null except for
// activeProject, and distinguishes omitted entry.enabled from explicit false.
func decode(data []byte, dst any) error {
	d := jsontext.NewDecoder(bytes.NewReader(data))
	doc, isDoc := dst.(*Document)
	var legacy []int
	fields := make(map[string]bool)
	entry, rootFields := 0, 0
	for {
		t, err := d.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil || d.StackDepth() > 8 {
			return fmt.Errorf("%w: JSON at line %d", ErrInvalid, 1+bytes.Count(data[:d.InputOffset()], []byte{'\n'}))
		}
		depth := d.StackDepth()
		kind, n := d.StackIndex(depth)
		switch t.Kind() {
		case '{':
			if depth != 1 && depth != 3 {
				return ErrInvalid
			}
			if depth == 3 {
				clear(fields)
			}
		case '"':
			if kind == '{' && n%2 == 1 {
				if depth == 1 {
					rootFields++
				} else {
					fields[t.String()] = true
				}
			}
		case 'n':
			if d.StackPointer() != "/activeProject" {
				return ErrInvalid
			}
		case '}':
			if depth == 2 {
				if isDoc && strings.HasPrefix(string(d.StackPointer()), "/entries/") {
					if !fields["enabled"] {
						legacy = append(legacy, entry)
						fields["enabled"] = true
					}
					if len(fields) != 10 {
						return fmt.Errorf("%w: missing entry field at index %d", ErrInvalid, entry)
					}
					entry++
				} else if len(fields) != 2 {
					return fmt.Errorf("%w: missing project or addition field", ErrInvalid)
				}
			}
		}
	}
	if rootFields != 6 {
		return fmt.Errorf("%w: expected six top-level fields", ErrInvalid)
	}
	if err := json.Unmarshal(data, dst, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("%w: JSON field or type", ErrInvalid)
	}
	for _, i := range legacy {
		doc.Entries[i].Enabled = true
	}
	return nil
}

func ParseDocument(data []byte) (Document, error) {
	var d Document
	if len(data) > maxDocument {
		return d, ErrInvalid
	}
	if err := decode(data, &d); err != nil {
		return Document{}, err
	}
	for i, e := range d.Entries {
		if e.Replace == "off" {
			d.Entries[i].Replace = None
		}
	}
	if err := d.Validate(); err != nil {
		return Document{}, err
	}
	return d, nil
}
