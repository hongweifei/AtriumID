package matrix

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestPowerLevelsContentIsDeterministic(t *testing.T) {
	levels := NewPowerLevels()
	levels.Grant("@u_a:server", 100)
	levels.Grant("@u_b:server", 50)
	levels.Grant("@u_a:server", 25)

	first, err := json.Marshal(levels.Content())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	second, err := json.Marshal(levels.Content())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(first) != string(second) {
		t.Fatal("power level content is not deterministic")
	}
	content := levels.Content()
	users := content["users"].(map[string]any)
	if users["@u_a:server"] != 100 {
		t.Fatalf("level = %v, want 100", users["@u_a:server"])
	}
	if content["state_default"] != 50 {
		t.Fatalf("state_default = %v", content["state_default"])
	}
	events := content["events"].(map[string]any)
	if events["m.room.encryption"] != 100 {
		t.Fatalf("encryption power level = %v", events["m.room.encryption"])
	}
}

func TestSpaceAliasRoundTrip(t *testing.T) {
	id := uuid.MustParse("6f1c2b3a-4d5e-4f60-8a9b-0c1d2e3f4a5b")
	key := SpaceAliasKey(id)
	alias := RoomAlias("matrix.test", "atrium-", key)
	recovered, ok := SpaceIDFromAlias(alias)
	if !ok || recovered != id {
		t.Fatalf("recovered = %v, ok = %v", recovered, ok)
	}
	if _, ok := SpaceIDFromAlias("#other:matrix.test"); ok {
		t.Fatal("foreign alias accepted")
	}
}

func TestLocalpartForUser(t *testing.T) {
	id := uuid.MustParse("6f1c2b3a-4d5e-4f60-8a9b-0c1d2e3f4a5b")
	if got := LocalpartFor("u_", id); got != "u_6f1c2b3a4d5e4f608a9b0c1d2e3f4a5b" {
		t.Fatalf("localpart = %q", got)
	}
}
