package tui

import "testing"

// TestPartialArgs pins the tolerant reader of a call the model is still
// writing: a prefix yields the fields that have landed, and a string cut off
// mid-stream yields the text decoded so far.
func TestPartialArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		want map[string]any
	}{
		{name: "empty prefix", text: ``},
		{name: "opening brace", text: `{`, want: map[string]any{}},
		{name: "key only", text: `{"pa`, want: map[string]any{}},
		{name: "key and colon", text: `{"path":`, want: map[string]any{}},
		{
			name: "value cut off mid-stream",
			text: `{"path":"internal/tui/mo`,
			want: map[string]any{"path": "internal/tui/mo"},
		},
		{
			name: "complete field, next key arriving",
			text: `{"path":"a.go","comm`,
			want: map[string]any{"path": "a.go"},
		},
		{
			name: "whole object",
			text: `{"path":"a.go","content":"one\ntwo"}`,
			want: map[string]any{"path": "a.go", "content": "one\ntwo"},
		},
		{
			name: "numbers and nested containers are read past",
			text: `{"limit":10,"paths":["a.go","b.go"],"scope":"file"`,
			want: map[string]any{"scope": "file"},
		},
		{
			name: "escaped quote inside a streaming value",
			text: `{"command":"echo \"a`,
			want: map[string]any{"command": `echo "a`},
		},
		{
			name: "unicode escapes decode, a split pair is dropped",
			text: `{"path":"a\u00e9`,
			want: map[string]any{"path": "a\u00e9"},
		},
		{
			name: "surrogate pair decodes to one rune",
			text: `{"path":"\ud83d\ude00`,
			want: map[string]any{"path": "\U0001f600"},
		},
		{name: "not an object", text: `[1,2]`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := partialArgs(test.text)
			if test.want == nil {
				if got != nil {
					t.Fatalf("args = %+v, want none", got)
				}
				return
			}
			if len(got) != len(test.want) {
				t.Fatalf("args = %+v, want %+v", got, test.want)
			}
			for key, want := range test.want {
				if got[key] != want {
					t.Fatalf("args[%q] = %v, want %v", key, got[key], want)
				}
			}
		})
	}
}
