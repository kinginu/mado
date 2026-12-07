package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kinginu/mado/internal/inbox"
	"github.com/kinginu/mado/internal/toolname"
)

// The alias table (DESIGN §35.2): a session whose shim or worker still holds the tool
// list from before the hub tools were consolidated calls the old names; the relay maps
// each old call to the new one with the same effect. Kept for one release.

// aliasArgs is an old call's input; numbers stay json.Number.
type aliasArgs map[string]any

func (a aliasArgs) str(k string) string { s, _ := a[k].(string); return s }

// put copies the old keys that are set into the new input, renamed where to says so.
func (a aliasArgs) put(out map[string]any, keys ...string) {
	for _, k := range keys {
		from, to, ok := strings.Cut(k, "=")
		if !ok {
			to = from
		}
		if v, ok := a[from]; ok && v != nil {
			out[to] = v
		}
	}
}

type aliasFn func(h *Hub, c toolCtx, a aliasArgs) (string, map[string]any, error)

// toolAliases maps every tool name the hub offered before to the call that replaces it.
var toolAliases = map[string]aliasFn{
	toolname.KBOutline: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"handle": "outline"}
		a.put(out, "budget")
		return toolname.Read, out, nil
	},
	toolname.KBMap: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		handle := "map:" + a.str("map")
		if r := a.str("root"); r != "" {
			handle += "/" + r
		}
		out := map[string]any{"handle": handle}
		a.put(out, "depth")
		return toolname.Read, out, nil
	},
	toolname.KBRead: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		handle := "page:" + a.str("page")
		if s := a.str("section"); s != "" {
			handle += "#" + s
		}
		out := map[string]any{"handle": handle}
		a.put(out, "cursor")
		return toolname.Read, out, nil
	},
	toolname.KBMore: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"handle": "more:" + a.str("handle")}
		a.put(out, "cursor")
		return toolname.Read, out, nil
	},
	toolname.KBSearch: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"store": "pages"}
		a.put(out, "q", "prefix", "map", "limit")
		return toolname.Search, out, nil
	},
	toolname.KBGuide: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{}
		a.put(out, "topic")
		return toolname.Guide, out, nil
	},
	toolname.KBPageCreate: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "create"}
		a.put(out, "type", "id=page", "path", "title", "item", "sections", "summary")
		return toolname.PageWrite, out, nil
	},
	toolname.KBPatch: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "patch"}
		a.put(out, "page", "patches", "summary")
		return toolname.PageWrite, out, nil
	},
	toolname.KBVerify: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "verify"}
		a.put(out, "page", "section", "evidence")
		return toolname.PageWrite, out, nil
	},
	toolname.KBCorrect: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "correct"}
		a.put(out, "page", "section", "was", "now", "evidence", "html", "version")
		return toolname.PageWrite, out, nil
	},
	toolname.KBItem: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		if a.str("op") == "find" {
			out := map[string]any{"store": "items"}
			a.put(out, "q")
			return toolname.Search, out, nil
		}
		out := map[string]any{}
		a.put(out, "op", "id=item", "ja", "en", "gloss_ja", "gloss_en", "page", "section", "version")
		return toolname.MapWrite, out, nil
	},
	toolname.KBStatus: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "status"}
		a.put(out, "map", "item", "status", "note")
		return toolname.MapWrite, out, nil
	},
	toolname.KBPropose: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"kind": proposeMap}
		a.put(out, "map", "changes", "reason")
		return toolname.Propose, out, nil
	},
	toolname.WorkItems: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"type": workType}
		a.put(out, "project", "q", "limit")
		where := map[string]any{}
		a.put(where, "kind", "status")
		if len(where) > 0 {
			out["where"] = where
		}
		return toolname.RecordQuery, out, nil
	},
	toolname.WorkItem: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		id := fmt.Sprint(a["id"])
		if at, ok := a["attempt"]; ok && fmt.Sprint(at) != "0" {
			id = fmt.Sprint(at)
		}
		return toolname.Read, map[string]any{"handle": "record:" + id}, nil
	},
	toolname.WorkSave: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "add", "type": workType}
		if id, ok := a["id"]; ok && fmt.Sprint(id) != "0" {
			out["op"] = "update"
		}
		a.put(out, "id", "project", "data")
		return toolname.RecordWrite, out, nil
	},
	toolname.AttemptUpdate: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		return toolname.RecordWrite, map[string]any{"op": "update", "type": attemptType, "data": map[string]any(a)}, nil
	},
	toolname.SessionStart: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"kind": proposeSession}
		a.put(out, "kind=session_kind", "item", "approach", "brief", "machine", "cwd", "profile", "model")
		return toolname.Propose, out, nil
	},
	toolname.SessionStatus: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		id := a.str("session")
		if id == "" {
			id = a.str("session_id") // the concierge's
		}
		return toolname.Read, map[string]any{"handle": "session:" + id}, nil
	},
	toolname.RecordTypes: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		topic := "record-types"
		if t := a.str("type"); t != "" {
			topic = "record-type:" + t
		}
		return toolname.Guide, map[string]any{"topic": topic}, nil
	},
	toolname.RecordAdd: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "add"}
		a.put(out, "type", "data", "source_ref", "project", "ts", "date", "tz")
		return toolname.RecordWrite, out, nil
	},
	toolname.RecordUpdate: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "update"}
		a.put(out, "id", "data", "project", "ts", "date", "tz")
		return toolname.RecordWrite, out, nil
	},
	toolname.RecordDelete: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"op": "delete"}
		a.put(out, "id")
		return toolname.RecordWrite, out, nil
	},
	toolname.ProposeRecordType: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"kind": proposeRecordType}
		a.put(out, "definition")
		return toolname.Propose, out, nil
	},
	toolname.SearchInbox: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"store": "inbox"}
		a.put(out, "query=q", "account", "kind=type", "since=from", "limit")
		return toolname.Search, out, nil
	},
	toolname.GetItem: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		return toolname.Read, map[string]any{"handle": "inbox:" + fmt.Sprint(a["id"])}, nil
	},
	// The concierge's looks are one tool.
	toolname.ListMachines: inspectAlias("machines"),
	toolname.ListProjects: inspectAlias("projects"),
	toolname.InspectDir:   inspectAlias("dir"),
	toolname.ListProfiles: inspectAlias("profiles"),
	// The inbox's tasks are work items of kind task since they moved (work_inbox.go).
	toolname.ListTasks: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		where := map[string]any{"kind": "task"}
		if st := a.str("state"); st != "" {
			where["status"] = taskStatusOf(st)
		}
		return toolname.RecordQuery, map[string]any{"type": workType, "project": "*", "where": where}, nil
	},
	toolname.CreateTask: func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		data := map[string]any{"kind": "task", "status": "planned"}
		a.put(data, "title", "body=summary")
		return toolname.RecordWrite, map[string]any{"op": "add", "type": workType, "project": "", "data": data}, nil
	},
	toolname.UpdateTask: func(h *Hub, c toolCtx, a aliasArgs) (string, map[string]any, error) {
		var task int64
		fmt.Sscan(fmt.Sprint(a["id"]), &task)
		id := h.inboxTaskWorkID(c.S.OwnerSub, task)
		if id == 0 {
			return "", nil, fmt.Errorf("no such task")
		}
		data := map[string]any{}
		a.put(data, "title", "body=summary", "due")
		if st := a.str("state"); st != "" {
			data["status"] = inboxTaskStatus[st]
		}
		if d, ok := data["due"].(string); ok && d == "" {
			data["due"] = nil
		}
		return toolname.RecordWrite, map[string]any{"op": "update", "type": workType, "id": id, "data": data}, nil
	},
}

func inspectAlias(what string) aliasFn {
	return func(_ *Hub, _ toolCtx, a aliasArgs) (string, map[string]any, error) {
		out := map[string]any{"what": what}
		a.put(out, "machine", "path")
		return toolname.Inspect, out, nil
	}
}

// taskStatusOf is the work statuses an inbox task state lists ("open" is every
// status not finished).
func taskStatusOf(state string) any {
	if state == inbox.TaskOpen {
		return []any{"planned", "active", "waiting"}
	}
	return inboxTaskStatus[state]
}

// aliasCall maps an old tool call to its replacement; ok is false for a name that is
// not an old one.
func (h *Hub) aliasCall(c toolCtx, name string, input json.RawMessage) (string, json.RawMessage, bool, error) {
	fn, ok := toolAliases[name]
	if !ok {
		return name, input, false, nil
	}
	a := aliasArgs{}
	if len(bytes.TrimSpace(input)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(input))
		dec.UseNumber()
		if err := dec.Decode(&a); err != nil {
			return name, input, true, fmt.Errorf("the input is not a JSON object")
		}
	}
	newName, out, err := fn(h, c, a)
	if err != nil {
		return name, input, true, err
	}
	b, _ := json.Marshal(out)
	return newName, b, true, nil
}

// aliasGrantKey maps the grant key of an old ask read to the new one.
func aliasGrantKey(key string) string {
	rest, ok := strings.CutPrefix(key, "kb_read:")
	switch {
	case !ok:
		return key
	case strings.HasPrefix(rest, "type:"):
		return "read:" + rest
	case strings.HasPrefix(rest, "branch:"):
		return "read:" + rest
	}
	return kbPageGrant(rest)
}

// migrateGrantKeys moves the grants of old ask reads to the new tool and key, where
// the new call does exactly what the old one did; the grants of map proposals lapse,
// since a proposal now always asks.
func (s *Store) migrateGrantKeys() error {
	_, err := s.db.Exec(`
UPDATE tool_grants SET tool='read', grant_key='read:'||substr(grant_key, 9) WHERE tool='kb_map' AND grant_key LIKE 'kb_read:branch:%';
UPDATE tool_grants SET tool='read', grant_key='read:page:'||substr(grant_key, 9) WHERE tool='kb_read' AND grant_key LIKE 'kb_read:%';
UPDATE tool_grants SET grant_key='read:'||substr(grant_key, 9) WHERE tool='record_query' AND grant_key LIKE 'kb_read:type:%';`)
	return err
}
