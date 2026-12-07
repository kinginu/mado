package hub

import "encoding/hex"

func hexDecode(s string) ([]byte, error) { return hex.DecodeString(s) }

// coldShares is each event's share of the cold chunks, by the size of its record.
func coldShares(st *Store) map[evKey]int64 {
	out := map[evKey]int64{}
	rows, err := st.db.Query(`SELECT session_id, first_seq, zsize, data FROM event_cold`)
	if err != nil {
		return out
	}
	type chunk struct {
		sid   string
		first int64
		z     int64
		data  []byte
	}
	var all []chunk
	for rows.Next() {
		var c chunk
		rows.Scan(&c.sid, &c.first, &c.z, &c.data)
		all = append(all, c)
	}
	rows.Close()
	for _, c := range all {
		recs, _ := unpackChunk(c.first, c.data)
		var sum int64
		for _, b := range recs {
			sum += int64(len(b))
		}
		for q, b := range recs {
			out[evKey{c.sid, q}] += c.z * int64(len(b)) / max(sum, 1)
		}
	}
	return out
}
