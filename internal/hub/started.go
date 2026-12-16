package hub

// Which session started which (DESIGN §41.9), from the attempt records: the started session
// is the attempt's source, started_by the session that asked. Both ends are mapped to the
// newest link of their resume chain, the one the session list shows.

// chainLimit bounds a walk along resume links.
const chainLimit = 100

// startedFromMap maps the owner's sessions (newest links) to the session that started them
// (its newest link); an origin that no longer exists is left out.
func (h *Hub) startedFromMap(owner string) map[string]string {
	out := map[string]string{}
	if h.records == nil {
		return out
	}
	by, err := h.records.StringBySession(owner, attemptType, "started_by")
	if err != nil || len(by) == 0 {
		if err != nil {
			h.log.Warn("started_from", "err", err)
		}
		return out
	}
	next, err := h.store.ownerResumes(owner)
	if err != nil {
		h.log.Warn("started_from", "err", err)
		return out
	}
	newest := func(id string) string {
		for i := 0; i < chainLimit && next[id] != ""; i++ {
			id = next[id]
		}
		return id
	}
	for child, parent := range by {
		_, okc := next[child]
		_, okp := next[parent]
		if !okc || !okp { // deleted, or not the owner's
			continue
		}
		if c, p := newest(child), newest(parent); c != p {
			out[c] = p
		}
	}
	return out
}

// ownerResumes maps every session of the owner to the session that continues it ("" for
// none), so it also says which sessions exist.
func (s *Store) ownerResumes(owner string) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT id, COALESCE(resumed_by,'') FROM sessions WHERE owner_sub=?`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, by string
		if err := rows.Scan(&id, &by); err != nil {
			return nil, err
		}
		out[id] = by
	}
	return out, rows.Err()
}
