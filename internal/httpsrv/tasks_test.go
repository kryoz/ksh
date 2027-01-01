package httpsrv_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/httpsrv"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/transport"
)

func newTasksServer(t *testing.T) (*httptest.Server, chan protocol.Event, chan protocol.Event) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	proj, agentEvents := testProject(t, ctx, "test-model")
	router := transport.NewRouter(ctx, proj.Root, func(context.Context, string) (*transport.Project, error) {
		return nil, http.ErrNotSupported
	})
	router.Seed(proj)

	taskEvents := make(chan protocol.Event, 8)
	hub := transport.NewHub(ctx, taskEvents)
	server := serve(t, ctx, router, httpsrv.Options{Token: testToken, TaskHub: hub})
	return server, taskEvents, agentEvents
}

func TestTasksStreamCarriesManagerEventsAndKeepsGuards(t *testing.T) {
	t.Parallel()

	server, taskEvents, agentEvents := newTasksServer(t)
	url := server.URL + "/events?view=tasks&token=" + testToken

	noToken, err := http.Get(server.URL + "/events?view=tasks")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	_ = noToken.Body.Close()
	if noToken.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status without token = %d, want 401", noToken.StatusCode)
	}

	badOrigin, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	badOrigin.Header.Set("Origin", "http://evil.example")
	originResponse, err := http.DefaultClient.Do(badOrigin)
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	_ = originResponse.Body.Close()
	if originResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("status with foreign origin = %d, want 403", originResponse.StatusCode)
	}

	stream, err := http.Get(url)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer func() { _ = stream.Body.Close() }()
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", stream.StatusCode)
	}
	if ct := stream.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}

	// Agent events of a project must not leak onto the task board stream.
	go func() {
		agentEvents <- protocol.Event{Type: protocol.EventAgentSettled}
	}()

	snapshot := map[string]any{
		"id": "1", "project": "/proj/alpha", "description": "fix it",
		"type": "coding", "status": "IN PROGRESS", "createdAt": 1000,
	}
	go func() {
		event, err := protocol.NewEvent(protocol.EventTaskUpdate, snapshot)
		if err == nil {
			event.Project = "/proj/alpha"
			taskEvents <- *event
		}
	}()

	line := firstEvent(t, stream.Body, protocol.EventTaskUpdate, 5*time.Second)
	if !strings.HasPrefix(line, "data: ") {
		t.Fatalf("frame = %q, want a data line with no SSE name", line)
	}
	var event protocol.Event
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
		t.Fatalf("decoding event = %v", err)
	}
	if event.Type != protocol.EventTaskUpdate || event.Project != "/proj/alpha" {
		t.Fatalf("event = %+v, want task_update for /proj/alpha", event)
	}
	var task protocol.Task
	if err := json.Unmarshal(event.Data, &task); err != nil || task.ID != "1" || task.Project != "/proj/alpha" {
		t.Fatalf("snapshot = %+v, err = %v", task, err)
	}
}

func TestTasksStreamAbsentIsRefused(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	resp, err := http.Get(server.URL + "/events?view=tasks&token=" + testToken)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 when the manager hub is absent", resp.StatusCode)
	}
}

type fakeAttachmentReader struct {
	files map[string]protocol.TaskAttachmentData
}

func (f fakeAttachmentReader) Attachment(_ context.Context, id string) (protocol.TaskAttachmentData, error) {
	file, ok := f.files[id]
	if !ok {
		return protocol.TaskAttachmentData{}, errors.New("not found")
	}
	return file, nil
}

func TestTaskAttachmentDownloadGuardsAndHeaders(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	proj, _ := testProject(t, ctx, "test-model")
	router := transport.NewRouter(ctx, proj.Root, func(context.Context, string) (*transport.Project, error) {
		return nil, http.ErrNotSupported
	})
	router.Seed(proj)
	reader := fakeAttachmentReader{files: map[string]protocol.TaskAttachmentData{
		"att-1": {ID: "att-1", Name: "отчёт.html", MIME: "text/html", Data: []byte("<html>report</html>")},
	}}
	server := serve(t, ctx, router, httpsrv.Options{Token: testToken, Attachments: reader})
	url := server.URL + "/task-attachment?id=att-1&token=" + testToken

	noToken, err := http.Get(server.URL + "/task-attachment?id=att-1")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	_ = noToken.Body.Close()
	if noToken.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status without token = %d, want 401", noToken.StatusCode)
	}

	badOrigin, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	badOrigin.Header.Set("Origin", "http://evil.example")
	originResponse, err := http.DefaultClient.Do(badOrigin)
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	_ = originResponse.Body.Close()
	if originResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("status with foreign origin = %d, want 403", originResponse.StatusCode)
	}

	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "<html>report</html>" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
	if got := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment; ") ||
		!strings.Contains(got, "filename*=UTF-8''") {
		t.Fatalf("Content-Disposition = %q, want an attachment with a UTF-8 filename", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	missing, err := http.Get(server.URL + "/task-attachment?id=unknown&token=" + testToken)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	_ = missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("status for unknown id = %d, want 404", missing.StatusCode)
	}
}

func TestTaskAttachmentDispositionFilenames(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	proj, _ := testProject(t, ctx, "test-model")
	router := transport.NewRouter(ctx, proj.Root, func(context.Context, string) (*transport.Project, error) {
		return nil, http.ErrNotSupported
	})
	router.Seed(proj)
	files := make(map[string]protocol.TaskAttachmentData)
	cases := []struct {
		id   string
		name string
	}{
		{"plain", "notes.txt"},
		{"spaces", "отчёт (финал).html"},
		{"punctuation", "a%b'c*d\"e\\f.txt"},
		{"empty", ""},
	}
	for _, test := range cases {
		files[test.id] = protocol.TaskAttachmentData{
			ID: test.id, Name: test.name, MIME: "application/octet-stream", Data: []byte("x"),
		}
	}
	server := serve(t, ctx, router, httpsrv.Options{Token: testToken, Attachments: fakeAttachmentReader{files: files}})
	for _, test := range cases {
		t.Run(test.id, func(t *testing.T) {
			resp, err := http.Get(server.URL + "/task-attachment?id=" + test.id + "&token=" + testToken)
			if err != nil {
				t.Fatalf("Get() error = %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			got := resp.Header.Get("Content-Disposition")
			if !strings.HasPrefix(got, "attachment; ") || strings.ContainsAny(got, "\r\n") {
				t.Fatalf("Content-Disposition = %q, want an attachment without header injection", got)
			}
			if test.name == "" {
				if got != "attachment; filename=attachment" {
					t.Fatalf("Content-Disposition = %q, want the default filename", got)
				}
				return
			}
			if !strings.Contains(got, "filename*=UTF-8''") || strings.Contains(got, `filename*="`) {
				t.Fatalf("Content-Disposition = %q, want an unquoted RFC 5987 filename", got)
			}
			_, encoded, ok := strings.Cut(got, "filename*=UTF-8''")
			if !ok {
				t.Fatalf("Content-Disposition = %q, missing filename*", got)
			}
			if i := strings.IndexByte(encoded, ';'); i >= 0 {
				encoded = encoded[:i]
			}
			decoded, err := url.PathUnescape(encoded)
			if err != nil {
				t.Fatalf("PathUnescape(%q) error = %v", encoded, err)
			}
			if decoded != test.name {
				t.Fatalf("decoded filename = %q, want %q", decoded, test.name)
			}
		})
	}
}
