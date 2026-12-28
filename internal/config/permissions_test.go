package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPermissionsAllowAll(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	global := filepath.Join(dir, "global.json")
	project := filepath.Join(dir, ".ksh", "config.json")

	if got, err := LoadPermissionsAllowAll(global, project); err != nil || got {
		t.Fatalf("missing files: got %v, err %v, want false", got, err)
	}
	if err := WritePermissionsAllowAll(project, true); err != nil {
		t.Fatalf("WritePermissionsAllowAll: %v", err)
	}
	if got, err := LoadPermissionsAllowAll(global, project); err != nil || !got {
		t.Fatalf("after write: got %v, err %v, want true", got, err)
	}
	data, err := os.ReadFile(project)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["permissions"].(map[string]any)["allowAll"] != true {
		t.Fatalf("written config = %s, want permissions.allowAll true", data)
	}
	if err := WritePermissionsAllowAll(project, false); err != nil {
		t.Fatalf("WritePermissionsAllowAll false: %v", err)
	}
	if got, err := LoadPermissionsAllowAll(global, project); err != nil || got {
		t.Fatalf("after false: got %v, err %v, want false", got, err)
	}
}
