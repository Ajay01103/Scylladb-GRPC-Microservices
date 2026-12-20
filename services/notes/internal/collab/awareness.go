package collab

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"

	"github.com/google/uuid"
)

// Rewrites a y-protocols awareness update so identity cannot be spoofed.
// Wire format: varuint count; per entry: varuint clientID, varuint clock,
// varstring JSON state. Every entry is kept (a shared sync connection may
// carry several tab clientIDs) but the JSON `user` field is overwritten with
// the authenticated profile. Returns the rewritten payload and all clientIDs.
func rewriteAwareness(payload []byte, userID uuid.UUID, displayName string) ([]byte, []uint64, bool) {
	if len(payload) == 0 {
		return nil, nil, false
	}
	off := 0
	count, n := binary.Uvarint(payload[off:])
	if n <= 0 {
		return nil, nil, false
	}
	off += n

	type entry struct {
		clientID uint64
		clock    uint64
		state    []byte
	}
	kept := make([]entry, 0, count)
	ids := make([]uint64, 0, count)
	for i := uint64(0); i < count; i++ {
		cid, n1 := binary.Uvarint(payload[off:])
		if n1 <= 0 {
			return nil, nil, false
		}
		off += n1
		clock, n2 := binary.Uvarint(payload[off:])
		if n2 <= 0 {
			return nil, nil, false
		}
		off += n2
		strLen, n3 := binary.Uvarint(payload[off:])
		if n3 <= 0 || off+n3+int(strLen) > len(payload) {
			return nil, nil, false
		}
		off += n3
		state := payload[off : off+int(strLen)]
		off += int(strLen)
		kept = append(kept, entry{clientID: cid, clock: clock, state: state})
		ids = append(ids, cid)
	}
	if len(kept) == 0 {
		return nil, nil, false
	}

	profile := profileFor(userID, displayName)
	out := make([]byte, 0, len(payload)+96*len(kept))
	out = binary.AppendUvarint(out, uint64(len(kept)))
	for _, e := range kept {
		state := e.state
		if string(state) != "null" && len(state) > 0 {
			var obj map[string]any
			if err := json.Unmarshal(state, &obj); err == nil {
				obj["user"] = profile
				if rewritten, err := json.Marshal(obj); err == nil {
					state = rewritten
				}
			}
		}
		out = binary.AppendUvarint(out, e.clientID)
		out = binary.AppendUvarint(out, e.clock)
		out = binary.AppendUvarint(out, uint64(len(state)))
		out = append(out, state...)
	}
	return out, ids, true
}

func profileFor(userID uuid.UUID, displayName string) map[string]any {
	h := fnv.New32a()
	_, _ = h.Write([]byte(userID.String()))
	palette := []string{"#e11d48", "#2563eb", "#059669", "#d97706", "#7c3aed", "#0891b2", "#db2777", "#4f46e5"}
	color := palette[int(h.Sum32())%len(palette)]
	id := userID.String()
	name := displayName
	if name == "" {
		short := id
		if len(short) > 8 {
			short = short[:8]
		}
		name = fmt.Sprintf("User %s", short)
	}
	return map[string]any{
		"id":     id,
		"name":   name,
		"color":  color,
		"avatar": "",
	}
}
