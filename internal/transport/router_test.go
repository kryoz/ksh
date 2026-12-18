package transport_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/transport"
)

// TestRouterRoutesByProject covers the addressing of a server that runs many
// projects: a command is answered by the project its field names, an empty field
// is the project the server started on, and a project nobody named before is
// built once by the opener.
func TestRouterRoutesByProject(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	alpha := t.TempDir()
	beta := t.TempDir()
	gamma := t.TempDir()
	alphaProj := testProject(t, ctx, alpha, "alpha-model")
	betaProj := testProject(t, ctx, beta, "beta-model")

	builds := map[string]int{}
	router := transport.NewRouter(ctx, alpha, func(_ context.Context, root string) (*transport.Project, error) {
		builds[root]++
		if root == gamma {
			return testProject(t, ctx, gamma, "gamma-model"), nil
		}
		if root == beta {
			return betaProj, nil
		}

		return nil, errors.New("no such project: " + root)
	})
	router.Seed(alphaProj)

	tests := []struct {
		name    string
		project string
		want    string
		code    string
		builds  int
	}{
		{name: "an empty field is the project the server started on", want: "alpha-model"},
		{name: "a seeded project answers for its own root", project: alpha, want: "alpha-model"},
		{name: "another project answers for its own root", project: beta, want: "beta-model", builds: 1},
		{name: "a project named for the first time is opened", project: gamma, want: "gamma-model", builds: 1},
		{name: "a directory that is no project fails the command", project: filepath.Join(alpha, "missing"), code: "open_project_failed"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cmd := protocol.Command{ID: "1", Type: protocol.CmdListModels, Project: test.project}
			data, code, _ := router.Dispatch(ctx, cmd, nil)
			if test.code != "" {
				if code != test.code {
					t.Fatalf("code = %q, want %q", code, test.code)
				}

				return
			}
			if code != "" {
				t.Fatalf("code = %q, want success", code)
			}
			raw, err := json.Marshal(data)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			if !strings.Contains(string(raw), test.want) {
				t.Fatalf("answer = %s, want the catalog of %s", raw, test.want)
			}
			if test.builds > 0 && builds[test.project] != test.builds {
				t.Fatalf("opener ran %d times for the project, want %d", builds[test.project], test.builds)
			}
		})
	}

	// The same project named twice by two clients is one build, not two.
	for range 2 {
		if _, code, _ := router.Dispatch(ctx, protocol.Command{ID: "2", Type: protocol.CmdListModels, Project: beta}, nil); code != "" {
			t.Fatalf("Dispatch() code = %q, want success", code)
		}
	}
	if builds[beta] != 1 {
		t.Fatalf("opener ran %d times for one root, want 1", builds[beta])
	}
}

// TestRouterWithoutDefaultProject covers a server started with no project: a
// command that names none is refused by name, and one that names a project opens
// it.
func TestRouterWithoutDefaultProject(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	root := t.TempDir()
	router := transport.NewRouter(ctx, "", func(_ context.Context, _ string) (*transport.Project, error) {
		return testProject(t, ctx, root, "late-model"), nil
	})

	if _, code, message := router.Dispatch(ctx, protocol.Command{ID: "1", Type: protocol.CmdListModels}, nil); code != "no_project" {
		t.Fatalf("code = %q (%s), want the refusal to name a project", code, message)
	}
	if _, code, _ := router.Dispatch(ctx, protocol.Command{ID: "2", Type: protocol.CmdListModels, Project: root}, nil); code != "" {
		t.Fatalf("code = %q, want success", code)
	}
	// A server with no project of its own keeps refusing a command that names
	// none, after it has opened one for a client that did.
	if _, code, _ := router.Dispatch(ctx, protocol.Command{ID: "3", Type: protocol.CmdListModels}, nil); code != "no_project" {
		t.Fatalf("code = %q, want the refusal to name a project", code)
	}
}

// TestRouterStreamIsPerProject covers the event side of the addressing: a client
// that subscribes to one project reads that project's events and nothing of the
// project running beside it.
func TestRouterStreamIsPerProject(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	alpha := t.TempDir()
	beta := t.TempDir()
	alphaProj, alphaSource := testProjectWithSource(t, ctx, alpha, "alpha-model")
	betaProj, betaSource := testProjectWithSource(t, ctx, beta, "beta-model")
	router := transport.NewRouter(ctx, alpha, func(_ context.Context, _ string) (*transport.Project, error) {
		return betaProj, nil
	})
	router.Seed(alphaProj)

	sub, err := router.Subscribe(alpha)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	betaSource <- protocol.Event{Type: protocol.EventLog}
	alphaSource <- protocol.Event{Type: protocol.EventTurnStart}

	select {
	case event := <-sub.Events():
		if event.Type != protocol.EventTurnStart {
			t.Fatalf("event = %q, want the event of the subscribed project", event.Type)
		}
	case <-ctx.Done():
		t.Fatal("the subscribed project sent no event")
	}

	select {
	case event := <-sub.Events():
		t.Fatalf("event = %q, want a stream of one project only", event.Type)
	default:
	}
}

// testProject wires a project a router can route to: a dispatcher over a model
// catalog named by modelID, and an event fan-out with no agent behind it.
func testProject(t *testing.T, ctx context.Context, root, modelID string) *transport.Project {
	t.Helper()

	proj, _ := testProjectWithSource(t, ctx, root, modelID)

	return proj
}

// testProjectWithSource also returns the event channel behind the fan-out, so a
// test can speak as the agent of the project.
func testProjectWithSource(t *testing.T, ctx context.Context, root, modelID string) (*transport.Project, chan protocol.Event) {
	t.Helper()

	path := filepath.Join(root, "models.json")
	body := `{"default":"` + modelID + `","models":[{"id":"` + modelID +
		`","provider":"fake","contextWindow":4096,"maxOutput":64}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	catalog, err := config.LoadCatalog(path)
	if err != nil {
		t.Fatalf("LoadCatalog() error = %v", err)
	}

	source := make(chan protocol.Event, 8)

	return &transport.Project{
		Root:       root,
		Dispatcher: transport.NewDispatcher(transport.Deps{Catalog: catalog}),
		Hub:        transport.NewHub(ctx, source),
	}, source
}

// TestRouterNamesOneProjectOnce covers the spellings of one root: a client that
// writes the same directory with a trailing slash must reach the project that is
// already open, not build a second fan-out over the same agent, which is how a
// stream starts losing half of its events.
func TestRouterNamesOneProjectOnce(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	root := t.TempDir()
	base, source := testProjectWithSource(t, ctx, root, "alpha-model")

	var builds atomic.Int64
	router := transport.NewRouter(ctx, root, func(_ context.Context, named string) (*transport.Project, error) {
		builds.Add(1)
		t.Logf("the opener ran for %q", named)

		return &transport.Project{
			Root:       root,
			Dispatcher: base.Dispatcher,
			Hub:        transport.NewHub(ctx, source),
		}, nil
	})
	router.Seed(base)

	sub, err := router.Subscribe(root)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	for _, named := range []string{root, root + "/", filepath.Join(root, ".")} {
		if _, code, message := router.Dispatch(ctx, protocol.Command{
			ID: "1", Type: protocol.CmdListModels, Project: named,
		}, nil); code != "" {
			t.Fatalf("Dispatch(%q) code = %q (%s)", named, code, message)
		}
	}
	if got := builds.Load(); got != 0 {
		t.Fatalf("the opener ran %d times for a root that is already open", got)
	}

	// The fan-out the server seeded is the one that speaks for the project: a
	// second hub on the same agent channel would take this event away from it.
	source <- protocol.Event{Type: protocol.EventTurnStart}
	select {
	case event := <-sub.Events():
		if event.Type != protocol.EventTurnStart {
			t.Fatalf("event = %q, want the event of the seeded project", event.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the seeded stream received nothing: its channel has a second reader")
	}
}

// TestRouterSharesOneBuild covers two clients naming one new project at the same
// moment: the project is built once, and the build runs with the router's lock
// released, so the commands of the projects that are already open keep flowing.
func TestRouterSharesOneBuild(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	root := t.TempDir()
	release := make(chan struct{})
	started := make(chan struct{})
	var builds atomic.Int64

	router := transport.NewRouter(ctx, "", func(_ context.Context, _ string) (*transport.Project, error) {
		if builds.Add(1) == 1 {
			close(started)
		}
		<-release

		return testProject(t, ctx, root, "late-model"), nil
	})

	codes := make(chan string, 2)
	for id := range 2 {
		if id == 1 {
			<-started
		}

		go func(id int) {
			_, code, _ := router.Dispatch(ctx, protocol.Command{
				ID: strconv.Itoa(id), Type: protocol.CmdListModels, Project: root,
			}, nil)
			codes <- code
		}(id)

		if id == 0 {
			<-started
		}
	}
	close(release)

	for range 2 {
		if code := <-codes; code != "" {
			t.Fatalf("Dispatch() code = %q, want success", code)
		}
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("the opener ran %d times for one root, want one build shared by both clients", got)
	}
}

// TestRouterRelocateMovesTheProjectCoversInPlaceSwitch covers the client that owns
// the process switching the project it runs: the router stops answering for the
// root that was left, so a window reading that directory is not served the project
// that moved away from it.
func TestRouterRelocateMovesTheProject(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	alpha := t.TempDir()
	beta := t.TempDir()
	alphaProj := testProject(t, ctx, alpha, "alpha-model")
	betaProj := testProject(t, ctx, beta, "beta-model")

	var opens atomic.Int64
	router := transport.NewRouter(ctx, alpha, func(_ context.Context, _ string) (*transport.Project, error) {
		opens.Add(1)

		return betaProj, nil
	})
	router.Seed(alphaProj)
	router.Relocate(alpha, beta, betaProj)

	data, code, message := router.Dispatch(ctx, protocol.Command{ID: "1", Type: protocol.CmdListModels}, nil)
	if code != "" {
		t.Fatalf("Dispatch() code = %q (%s)", code, message)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if !strings.Contains(string(raw), "beta-model") {
		t.Fatalf("answer = %s, want the default to follow the moved project", raw)
	}

	if _, code, _ := router.Dispatch(ctx, protocol.Command{ID: "2", Type: protocol.CmdListModels, Project: alpha}, nil); code != "" {
		t.Fatalf("Dispatch(the root left) code = %q, want the root to be openable again", code)
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("the opener ran %d times, want the root that was left to be opened anew", got)
	}
}
