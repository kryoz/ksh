package transport_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/transport"
)

// stubSettings answers the settings commands with the value it was given, so the
// dispatcher's wiring is covered without a second app in the transport tests: the
// echo and the last value the stub saw are what a test reads back.
type stubSettings struct {
	gotSwitchModel string
	gotLang        string
	gotEffort      string
	gotModel       string
	gotStyle       string
}

func (s *stubSettings) Lang() (string, []string) {
	return "go", prompt.LangProfiles()
}

func (s *stubSettings) Style() (string, []string) {
	return "restrained", []string{"creative", "restrained"}
}

func (s *stubSettings) SetStyle(style string) (json.RawMessage, error) {
	s.gotStyle = style

	return json.RawMessage(`{"style":"` + style + `"}`), nil
}

func (s *stubSettings) SetLang(language string) (json.RawMessage, error) {
	s.gotLang = language

	return json.RawMessage(`{"language":"` + language + `"}`), nil
}

func (s *stubSettings) SetEffort(effort string) (json.RawMessage, error) {
	s.gotEffort = effort

	return json.RawMessage(`{"effort":"` + effort + `"}`), nil
}

func (s *stubSettings) SwitchModel(id string) error {
	s.gotSwitchModel = id
	return nil
}

func (s *stubSettings) SetDefaultModel(id string) (json.RawMessage, error) {
	s.gotModel = id

	return json.RawMessage(`{"model":"` + id + `","config":"/tmp/models.json"}`), nil
}

// TestServeSettingsCommands covers the settings commands on a server with a
// settings stub wired in: the payload reaches the app, the words that stand for
// "nothing" reach it as the empty value, and the effort words that mean "the
// endpoint decides" reach it as the empty effort.
func TestServeSettingsCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		line       string
		want       string
		wantLang   string
		wantEffort string
		wantModel  string
		wantStyle  string
	}{
		{name: "settings report the language templates, styles and the effort vocabulary",
			line: `{"id":"1","type":"get_settings"}`, want: `"styles"`},
		{name: "the style command carries the style",
			line: `{"id":"1","type":"set_style","params":{"style":"creative"}}`,
			want: "creative", wantStyle: "creative"},
		{name: "a style command with no payload asks for the restrained default",
			line: `{"id":"1","type":"set_style"}`, wantStyle: ""},
		{name: "the language command carries the language",
			line: `{"id":"1","type":"set_lang","params":{"language":"c"}}`,
			want: "c", wantLang: "c"},
		{name: "none is the language the app clears, not a protocol error",
			line: `{"id":"1","type":"set_lang","params":{"language":"none"}}`, wantLang: "none"},
		{name: "a language command with no payload asks for no template",
			line: `{"id":"1","type":"set_lang"}`, wantLang: ""},
		{name: "the effort command carries the effort",
			line: `{"id":"1","type":"set_effort","params":{"effort":"high"}}`,
			want: "high", wantEffort: "high"},
		{name: "default is the effort switched off",
			line: `{"id":"1","type":"set_effort","params":{"effort":"default"}}`, wantEffort: ""},
		{name: "the save flag reaches the app as the default model",
			line: `{"id":"1","type":"set_model","params":{"model":"test-model","save":true}}`,
			want: `"saved":true`, wantModel: "test-model"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			stub := &stubSettings{}
			clientIn, records, _ := startServerWith(t, nil, func(d *transport.Deps) { d.Settings = stub })
			send(t, clientIn, test.line)

			for ev := range records {
				if ev.Response == nil {
					continue
				}
				if !ev.Response.Success {
					t.Fatalf("response = %+v, want success", ev.Response)
				}
				if test.want != "" && !strings.Contains(string(ev.Response.Data), test.want) {
					t.Fatalf("response data = %s, want it to carry %q", ev.Response.Data, test.want)
				}
				if strings.Contains(test.line, "set_lang") && stub.gotLang != test.wantLang {
					t.Fatalf("the app got language %q, want %q", stub.gotLang, test.wantLang)
				}
				if strings.Contains(test.line, "set_effort") && stub.gotEffort != test.wantEffort {
					t.Fatalf("the app got effort %q, want %q", stub.gotEffort, test.wantEffort)
				}
				if strings.Contains(test.line, "set_style") && stub.gotStyle != test.wantStyle {
					t.Fatalf("the app got style %q, want %q", stub.gotStyle, test.wantStyle)
				}
				if strings.Contains(test.line, `"save":true`) && stub.gotModel != test.wantModel {
					t.Fatalf("the app got the default model %q, want %q", stub.gotModel, test.wantModel)
				}
				if strings.Contains(test.line, "set_model") && stub.gotSwitchModel != "test-model" {
					t.Fatalf("the app switched to %q, want %q", stub.gotSwitchModel, "test-model")
				}

				return
			}
			t.Fatal("no response arrived")
		})
	}
}
