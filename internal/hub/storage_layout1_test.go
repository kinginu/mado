package hub

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"unicode/utf8"
)

// The storage layout-1 writer, kept to build layout-1 fixtures for the readers and
// the migration (DESIGN §34.6).

const (
	elideEventMin  = 2048 // events up to this size are stored as they are
	elideStringMin = 1024 // strings above this size are moved out
	elidePreview   = 240  // runes of a moved string kept inline
)

func preview(s string) string {
	if utf8.RuneCountInString(s) <= elidePreview {
		return s
	}
	return string([]rune(s)[:elidePreview]) + "…"
}

func elideWalk(v any, ptr string, parts *[]elidedPart) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			p := ptr + "/" + ptrEscape(k)
			if s, ok := c.(string); ok {
				if len(s) > elideStringMin && !keepInline(x, ptr, k, s) {
					x[k] = preview(s)
					*parts = append(*parts, elidedPart{ref: elidedRef{P: p, N: len(s)}, data: s})
				}
				continue
			}
			elideWalk(c, p, parts)
		}
	case []any:
		for i, c := range x {
			p := ptr + "/" + strconv.Itoa(i)
			if s, ok := c.(string); ok {
				if len(s) > elideStringMin {
					x[i] = preview(s)
					*parts = append(*parts, elidedPart{ref: elidedRef{P: p, N: len(s)}, data: s})
				}
				continue
			}
			elideWalk(c, p, parts)
		}
	}
}

// elide returns the inline form of an event and the strings it moved out; raw itself
// when nothing is worth moving.
func elide(raw []byte) ([]byte, []elidedPart) {
	if len(raw) <= elideEventMin || bytes.Contains(raw, markElided) {
		return raw, nil
	}
	obj, ok := decodeObject(raw)
	if !ok {
		return raw, nil
	}
	var parts []elidedPart
	elideWalk(obj, "", &parts)
	if len(parts) == 0 {
		return raw, nil
	}
	refs := make([]elidedRef, len(parts))
	for i := range parts {
		sum := sha256.Sum256([]byte(parts[i].data))
		parts[i].ref.H = hex.EncodeToString(sum[:])
		refs[i] = parts[i].ref
	}
	obj["mado_elided"] = refs
	out := encodeCompact(obj)
	if out == nil || len(out) >= len(raw) {
		return raw, nil
	}
	return out, parts
}
