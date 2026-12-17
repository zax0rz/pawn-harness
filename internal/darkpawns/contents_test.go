package darkpawns

import "testing"

func TestCarriedItemsPreserveMultiplicity(t *testing.T) {
	item := func(name string, id int) any { return map[string]any{"name": name, "vnum": float64(id)} }
	digest := func(items ...any) [32]byte {
		t.Helper()
		s, err := parseInventorySlot(map[string]any{"inventory": map[string]any{"known": true, "fresh": true, "seq": float64(1), "value": items}})
		if err != nil || !s.Valid {
			t.Fatal("invalid test snapshot", err)
		}
		return s.contents
	}
	a, b := item("bag", 1), item("hat", 2)
	if digest(a, b) != digest(b, a) {
		t.Fatal("order changed comparison")
	}
	if digest(a, b) == digest(a) || digest(a, b) == digest(a, b, b) || digest(a, b) == digest(a, item("hat", 3)) {
		t.Fatal("inventory change missed")
	}
}
