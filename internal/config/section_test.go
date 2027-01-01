package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

func TestWriteSectionKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		initial string
		section string
		changes config.SectionChanges
		want    map[string]any
		wantErr string
	}{
		{
			name:    "creates nested keys and keeps other sections",
			initial: `{"promptStyle":"creative","rtk":{"mode":"suggest"}}`,
			section: "rtk",
			changes: config.SectionChanges{"outputCompaction.truncate.maxChars": 9000, "enabled": false},
			want: map[string]any{
				"promptStyle": "creative",
				"rtk": map[string]any{
					"mode":    "suggest",
					"enabled": false,
					"outputCompaction": map[string]any{
						"truncate": map[string]any{"maxChars": float64(9000)},
					},
				},
			},
		},
		{
			name:    "preserves siblings of an existing nested object",
			initial: `{"memory":{"recall":{"mode":"delta","maxHits":3},"enabled":false}}`,
			section: "memory",
			changes: config.SectionChanges{"recall.budgetTokens": 1200},
			want: map[string]any{
				"memory": map[string]any{
					"enabled": false,
					"recall":  map[string]any{"mode": "delta", "maxHits": float64(3), "budgetTokens": float64(1200)},
				},
			},
		},
		{
			name:    "deletes a key with a nil value",
			initial: `{"research":{"enabled":true,"model":"small"}}`,
			section: "research",
			changes: config.SectionChanges{"model": nil},
			want:    map[string]any{"research": map[string]any{"enabled": true}},
		},
		{
			name:    "rejects invalid key paths",
			initial: `{}`,
			section: "rtk",
			changes: config.SectionChanges{"a..b": 1},
			wantErr: "invalid key",
		},
		{
			name:    "rejects broken existing JSON",
			initial: `{`,
			section: "rtk",
			changes: config.SectionChanges{"enabled": true},
			wantErr: "parsing config",
		},
		{
			name:    "rejects a non-object parent",
			initial: `{"rtk":{"outputCompaction":5}}`,
			section: "rtk",
			changes: config.SectionChanges{"outputCompaction.enabled": true},
			wantErr: "not an object",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tc.initial), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			err := config.WriteSectionKeys(path, tc.section, tc.changes)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("WriteSectionKeys() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("WriteSectionKeys() error = %v", err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("sections = %v, want %v", got, tc.want)
			}
			for key, want := range tc.want {
				gotSection, err := json.Marshal(got[key])
				if err != nil {
					t.Fatalf("Marshal: %v", err)
				}
				wantSection, err := json.Marshal(want)
				if err != nil {
					t.Fatalf("Marshal: %v", err)
				}
				if string(gotSection) != string(wantSection) {
					t.Fatalf("section %q = %s, want %s", key, gotSection, wantSection)
				}
			}
		})
	}
}

func TestWriteSections(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.json")
	initial := `{"promptStyle":"creative","rtk":{"mode":"suggest"}}`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	err := config.WriteSections(path, map[string]config.SectionChanges{
		"advisor": {"model": nil, "budgetRequests": 20},
		"rtk":     {"outputCompaction.truncate.maxChars": 9000},
	})
	if err != nil {
		t.Fatalf("WriteSections: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	want := map[string]any{
		"promptStyle": "creative",
		"advisor":     map[string]any{"budgetRequests": float64(20)},
		"rtk": map[string]any{
			"mode": "suggest",
			"outputCompaction": map[string]any{
				"truncate": map[string]any{"maxChars": float64(9000)},
			},
		},
	}
	for key, expected := range want {
		gotRaw, err := json.Marshal(got[key])
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		wantRaw, err := json.Marshal(expected)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if string(gotRaw) != string(wantRaw) {
			t.Fatalf("section %q = %s, want %s", key, gotRaw, wantRaw)
		}
	}
}
