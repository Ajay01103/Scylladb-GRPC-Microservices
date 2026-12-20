package collab

import (
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func awarenessVarString(s string) []byte {
	out := binary.AppendUvarint(nil, uint64(len(s)))
	return append(out, s...)
}

func TestRewriteAwarenessOverwritesSpoofedIdentity(t *testing.T) {
	state := []byte(`{"user":{"id":"attacker","name":"CEO","color":"#000"},"cursor":{"anchor":1}}`)
	payload := binary.AppendUvarint(nil, 1)
	payload = binary.AppendUvarint(payload, 4242)
	payload = binary.AppendUvarint(payload, 1)
	payload = append(payload, awarenessVarString(string(state))...)

	userID := uuid.New()
	out, ids, ok := rewriteAwareness(payload, userID, "Alice Tester")
	if !ok {
		t.Fatalf("rewriteAwareness rejected valid payload")
	}
	if len(ids) != 1 || ids[0] != 4242 {
		t.Fatalf("ids = %v, want [4242]", ids)
	}

	off := 0
	count, n := binary.Uvarint(out[off:])
	if n <= 0 || count != 1 {
		t.Fatalf("bad count %d", count)
	}
	off += n
	cid, n1 := binary.Uvarint(out[off:])
	off += n1
	_, n2 := binary.Uvarint(out[off:])
	off += n2
	l, n3 := binary.Uvarint(out[off:])
	off += n3
	var got map[string]any
	if err := json.Unmarshal(out[off:off+int(l)], &got); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if cid != 4242 {
		t.Fatalf("client id = %d", cid)
	}
	user, _ := got["user"].(map[string]any)
	if user["id"] != userID.String() {
		t.Fatalf("user.id = %v, want %s", user["id"], userID)
	}
	if strings.Contains(string(out), "CEO") || strings.Contains(string(out), "attacker") {
		t.Fatalf("spoofed identity survived rewrite: %s", string(out))
	}
	if user["name"] != "Alice Tester" {
		t.Fatalf("user.name = %v, want Alice Tester", user["name"])
	}
	if _, ok := got["cursor"]; !ok {
		t.Fatalf("cursor state was dropped")
	}
}

func TestRewriteAwarenessRejectsGarbage(t *testing.T) {
	if _, _, ok := rewriteAwareness([]byte{0x05, 0x01}, uuid.New(), ""); ok {
		t.Fatalf("expected garbage payload to be rejected")
	}
	if _, _, ok := rewriteAwareness(nil, uuid.New(), ""); ok {
		t.Fatalf("expected empty payload to be rejected")
	}
}
