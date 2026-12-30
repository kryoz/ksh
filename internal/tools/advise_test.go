package tools

import (
	"context"
	"encoding/json"
	"testing"
)

func TestAdviseExecute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    string
		wantErr bool
		want    string
	}{
		{name: "defaults to nit", args: `{"note":"check the test"}`, want: "noted:nit"},
		{name: "explicit severity", args: `{"note":"broken","severity":"blocker"}`, want: "noted:blocker"},
		{name: "severity case-insensitive", args: `{"note":"broken","severity":"Concern"}`, want: "noted:concern"},
		{name: "empty note", args: `{"note":"  "}`, wantErr: true},
		{name: "bad severity", args: `{"note":"x","severity":"urgent"}`, wantErr: true},
		{name: "bad json", args: `{`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotNote, gotSeverity string
			tool := NewAdvise(func(_ context.Context, note, severity string) string {
				gotNote, gotSeverity = note, severity
				return "noted:" + severity
			})
			res, err := tool.Execute(context.Background(), json.RawMessage(tc.args), nil)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if tc.wantErr {
				if !res.IsError {
					t.Fatalf("Execute(%s) = %+v, want error result", tc.args, res)
				}
				return
			}
			if res.IsError || res.Content != tc.want {
				t.Fatalf("Execute(%s) = %+v, want content %q", tc.args, res, tc.want)
			}
			if gotSeverity != tc.want[len("noted:"):] {
				t.Fatalf("sink severity = %q, want %q", gotSeverity, tc.want[len("noted:"):])
			}
			_ = gotNote
		})
	}
}

func TestAdviseSchema(t *testing.T) {
	t.Parallel()
	tool := NewAdvise(nil)
	if tool.Name() != "advise" {
		t.Fatalf("Name() = %q, want advise", tool.Name())
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(tool.Schema(), &schema); err != nil {
		t.Fatalf("Schema() unmarshal: %v", err)
	}
	if _, ok := schema.Properties["note"]; !ok {
		t.Fatal("schema missing note property")
	}
	if _, ok := schema.Properties["severity"]; !ok {
		t.Fatal("schema missing severity property")
	}
	if len(schema.Required) != 1 || schema.Required[0] != "note" {
		t.Fatalf("Required = %v, want [note]", schema.Required)
	}
}

func TestAdviseNoSink(t *testing.T) {
	t.Parallel()
	res, err := NewAdvise(nil).Execute(context.Background(), json.RawMessage(`{"note":"x"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !res.IsError {
		t.Fatalf("Execute() = %+v, want error result without sink", res)
	}
}
