package render

import (
	"encoding/json"
	"fmt"
	"strings"
)

// A call of one of mado's hub tools reads as what it did ("Read page tlb#pitfalls",
// "Corrected section fpu#rounding"): Op is a stable key the UI words (tool.op.* in its
// locales), Text names the target. The tools' earlier names map to the same keys, so
// transcripts from before the consolidation read alike.

// hubToolOp is the op key and target of a hub tool call; ok is false for any other tool.
func hubToolOp(name string, input json.RawMessage) (op, target string, ok bool) {
	name = strings.TrimPrefix(name, "mcp__mado__")
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		m = map[string]any{}
	}
	s := func(k string) string {
		switch v := m[k].(type) {
		case string:
			return v
		case float64:
			return fmt.Sprint(int64(v))
		}
		return ""
	}
	join := func(a, sep, b string) string {
		if b == "" {
			return a
		}
		return a + sep + b
	}
	switch name {
	case "search":
		return "search", join(s("q"), " · ", s("store")), true
	case "read":
		h := s("handle")
		kind, rest, _ := strings.Cut(h, ":")
		switch {
		case h == "outline":
			return "read_outline", "", true
		case kind == "page" && strings.Contains(rest, "#"):
			return "read_section", rest, true
		case kind == "page", kind == "map", kind == "record", kind == "inbox", kind == "session", kind == "more":
			return "read_" + kind, rest, true
		}
		return "read", h, true
	case "record_write":
		subject := "record"
		switch s("type") {
		case "work", "issue":
			subject = "work"
		case "attempt":
			return "write_attempt", s("id"), true
		}
		return s("op") + "_" + subject, join(s("type"), " ", s("id")), true
	case "record_query":
		return "query_records", s("type"), true
	case "page_write":
		target := s("page")
		if sec := s("section"); sec != "" {
			target += "#" + sec
		}
		return "page_" + s("op"), target, true
	case "map_write":
		if s("op") == "status" {
			return "map_status", join(s("map"), "/", s("item")), true
		}
		return "item_" + s("op"), s("item"), true
	case "propose":
		target := s("map")
		switch s("kind") {
		case "record_type":
			if d, ok := m["definition"].(map[string]any); ok {
				target, _ = d["name"].(string)
			}
		case "session":
			target = join(s("approach"), " · #", s("item"))
		}
		return "propose_" + s("kind"), target, true
	case "guide":
		return "guide", s("topic"), true
	// The earlier names.
	case "kb_outline":
		return "read_outline", "", true
	case "kb_map":
		return "read_map", join(s("map"), "/", s("root")), true
	case "kb_read":
		if sec := s("section"); sec != "" {
			return "read_section", s("page") + "#" + sec, true
		}
		return "read_page", s("page"), true
	case "kb_more":
		return "read_more", s("handle"), true
	case "kb_search", "search_inbox":
		return "search", join(s("q"), "", s("query")), true
	case "kb_guide", "record_types":
		return "guide", join(s("topic"), "", s("type")), true
	case "kb_page_create":
		return "page_create", s("id"), true
	case "kb_patch":
		return "page_patch", s("page"), true
	case "kb_verify":
		return "page_verify", s("page") + "#" + s("section"), true
	case "kb_correct":
		return "page_correct", s("page") + "#" + s("section"), true
	case "kb_item":
		if s("op") == "find" {
			return "search", s("q"), true
		}
		return "item_" + s("op"), s("id"), true
	case "kb_status":
		return "map_status", s("map") + "/" + s("item"), true
	case "kb_propose":
		return "propose_map", s("map"), true
	case "work_items", "list_tasks":
		return "query_records", "work", true
	case "work_item":
		return "read_record", s("id"), true
	case "get_item":
		return "read_inbox", s("id"), true
	case "work_save":
		if s("id") != "" {
			return "update_work", s("id"), true
		}
		return "add_work", "", true
	case "create_task":
		return "add_work", s("title"), true
	case "update_task":
		return "update_work", s("id"), true
	case "attempt_update":
		return "write_attempt", "", true
	case "session_start":
		return "propose_session", join(s("approach"), " · #", s("item")), true
	case "session_status":
		return "read_session", join(s("session"), "", s("session_id")), true
	case "record_add":
		return "add_record", s("type"), true
	case "record_update":
		return "update_record", s("id"), true
	case "record_delete":
		return "delete_record", s("id"), true
	case "propose_record_type":
		if d, ok := m["definition"].(map[string]any); ok {
			n, _ := d["name"].(string)
			return "propose_record_type", n, true
		}
		return "propose_record_type", "", true
	}
	return "", "", false
}
