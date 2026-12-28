package blackhole_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/blackhole"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

func recallFeature(sess *session.Session, cfg blackhole.Config) *blackhole.Feature {
	return blackhole.New(cfg, func() *session.Session { return sess })
}

func mustRecall(t *testing.T, feature *blackhole.Feature, query string) string {
	t.Helper()
	text, err := feature.Recall(blackhole.ParseQuery(query, 0))
	if err != nil {
		t.Fatalf("Recall(%q) error = %v", query, err)
	}
	return text
}

func TestIndexRecallBuildsAndCatchesUp(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "fix the flaky zebra test"},
		provider.Message{Role: provider.RoleAssistant, Content: "looking at the flaky test now"},
	)
	feature := recallFeature(sess, blackhole.DefaultConfig())

	text := mustRecall(t, feature, "zebra")
	if !strings.Contains(text, "fix the flaky zebra test") {
		t.Errorf("first recall is missing the indexed entry\n%s", text)
	}
	indexPath := strings.TrimSuffix(sess.Path(), ".db") + ".idx.db"
	if _, err := os.Stat(indexPath); err != nil {
		t.Fatalf("the first search did not build the index: %v", err)
	}

	appendAll(t, sess,
		provider.Message{Role: provider.RoleUser, Content: "now chase the quixotic retry bug"},
	)
	text = mustRecall(t, feature, "quixotic")
	if !strings.Contains(text, "quixotic retry bug") {
		t.Errorf("catch-up did not index the appended entry\n%s", text)
	}
}

func TestIndexRecallRebuildsCorruptIndex(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "the walrus token refresh is broken"},
	)
	feature := recallFeature(sess, blackhole.DefaultConfig())
	mustRecall(t, feature, "walrus")

	indexPath := strings.TrimSuffix(sess.Path(), ".db") + ".idx.db"
	if err := os.WriteFile(indexPath, []byte("not a database"), 0o644); err != nil {
		t.Fatalf("corrupting the index: %v", err)
	}
	text := mustRecall(t, feature, "walrus")
	if !strings.Contains(text, "walrus token refresh") {
		t.Errorf("a corrupt index did not rebuild\n%s", text)
	}
}

func TestIndexRecallModeFile(t *testing.T) {
	t.Parallel()

	write := call(t, "write", map[string]any{
		"path":    "internal/auth/session.go",
		"content": "package auth\n\n// marmotHandler refreshes the token",
	})
	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "fix the auth bug"},
		provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{write}},
	)
	feature := recallFeature(sess, blackhole.DefaultConfig())

	text := mustRecall(t, feature, "marmotHandler mode:file")
	if !strings.Contains(text, "#2") {
		t.Errorf("mode:file did not find the write content\n%s", text)
	}
	text = mustRecall(t, feature, "penguin mode:file")
	if !strings.Contains(text, "No matches") {
		t.Errorf("mode:file matched message text, not just file content\n%s", text)
	}
}

func TestIndexRecallRegex(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "the refresh token endpoint returns 401"},
		provider.Message{Role: provider.RoleUser, Content: "unrelated chatter about lunch"},
	)
	feature := recallFeature(sess, blackhole.DefaultConfig())

	text := mustRecall(t, feature, `refresh.*token`)
	if !strings.Contains(text, "refresh token endpoint") {
		t.Errorf("regex through the index missed the entry\n%s", text)
	}
	if strings.Contains(text, "unrelated chatter") {
		t.Errorf("regex through the index matched the wrong entry\n%s", text)
	}
}

func TestIndexRecallUnderscoreIdentifier(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "the foo_bar helper is broken"},
		provider.Message{Role: provider.RoleUser, Content: "unrelated chatter"},
	)
	feature := recallFeature(sess, blackhole.DefaultConfig())

	text := mustRecall(t, feature, "foo_bar")
	if !strings.Contains(text, "foo_bar helper") {
		t.Errorf("identifier with underscore not found whole\n%s", text)
	}
}

func TestIndexRecallDisabledUsesMemoryPath(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "the penguin migration plan"},
	)
	cfg := blackhole.DefaultConfig()
	cfg.IndexEnabled = false
	feature := recallFeature(sess, cfg)

	text := mustRecall(t, feature, "penguin")
	if !strings.Contains(text, "penguin migration plan") {
		t.Errorf("disabled index missed the entry\n%s", text)
	}
	indexPath := strings.TrimSuffix(sess.Path(), ".db") + ".idx.db"
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Errorf("disabled index built an index file: %v", err)
	}
}

func TestIndexRecallKeepsEntryHandles(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "first entry about the octopus"},
		provider.Message{Role: provider.RoleUser, Content: "second entry"},
	)
	feature := recallFeature(sess, blackhole.DefaultConfig())

	// A text search builds the index first; the handle path must still work.
	mustRecall(t, feature, "octopus")
	text := mustRecall(t, feature, "#1")
	if !strings.Contains(text, "octopus") {
		t.Errorf("#1 did not expand the first entry\n%s", text)
	}
}

func TestIndexRecallSecondSearchUsesIndex(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "first entry about the otter"},
		provider.Message{Role: provider.RoleUser, Content: "second entry about lunch"},
	)
	feature := recallFeature(sess, blackhole.DefaultConfig())
	mustRecall(t, feature, "otter")

	indexPath := strings.TrimSuffix(sess.Path(), ".db") + ".idx.db"
	if got := indexMeta(t, indexPath, "indexed_count"); got != "2" {
		t.Fatalf("indexed_count after the first search = %q, want 2", got)
	}
	// Rewriting the cached doc proves the second search reads the index: the
	// session source still says "otter" and knows nothing of "platypus".
	execIndex(t, indexPath, `UPDATE docs SET doc = doc || ' platypus' WHERE id = 1`)
	text := mustRecall(t, feature, "platypus")
	if !strings.Contains(text, "#1") {
		t.Errorf("the second search did not read the built index\n%s", text)
	}
	if got := indexMeta(t, indexPath, "indexed_count"); got != "2" {
		t.Fatalf("indexed_count after the second search = %q, want 2", got)
	}
}

func TestIndexRecallRebuildsOnBranchDivergence(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "alpha marker"},
		provider.Message{Role: provider.RoleUser, Content: "beta marker"},
	)
	feature := recallFeature(sess, blackhole.DefaultConfig())
	mustRecall(t, feature, "beta")

	branch := sess.Branch()
	if _, err := sess.Navigate(branch[0].ID); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	if text := mustRecall(t, feature, "beta"); !strings.Contains(text, "No matches") {
		t.Errorf("a diverged branch still returns the dropped entry\n%s", text)
	}
	if text := mustRecall(t, feature, "alpha"); !strings.Contains(text, "alpha marker") {
		t.Errorf("a diverged branch lost the kept entry\n%s", text)
	}
}

func TestIndexRecallMatchesMemoryPath(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "zebra alpha"},
		provider.Message{Role: provider.RoleUser, Content: "unrelated chatter about lunch"},
		provider.Message{Role: provider.RoleUser, Content: "zebra beta"},
	)
	cfg := blackhole.DefaultConfig()
	indexed := mustRecall(t, recallFeature(sess, cfg), "zebra")
	cfg.IndexEnabled = false
	plain := mustRecall(t, recallFeature(sess, cfg), "zebra")
	if got, want := hitIndices(indexed), hitIndices(plain); !reflect.DeepEqual(got, want) {
		t.Fatalf("index hits = %v, memory hits = %v\nindexed:\n%s\nplain:\n%s", got, want, indexed, plain)
	}
}

func indexMeta(t *testing.T, path, key string) string {
	t.Helper()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("opening index %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	var value string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&value); err != nil {
		t.Fatalf("reading index meta %s: %v", key, err)
	}
	return value
}

func execIndex(t *testing.T, path, statement string) {
	t.Helper()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("opening index %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(statement); err != nil {
		t.Fatalf("executing %q: %v", statement, err)
	}
}

func hitIndices(text string) []string {
	matches := regexp.MustCompile(`(?m)^#(\d+) \[`).FindAllStringSubmatch(text, -1)
	indices := make([]string, 0, len(matches))
	for _, match := range matches {
		indices = append(indices, match[1])
	}
	sort.Strings(indices)
	return indices
}

func openSessionAt(t *testing.T, path string, messages ...provider.Message) *session.Session {
	t.Helper()

	sess, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open(%s) error = %v", path, err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	appendAll(t, sess, messages...)
	return sess
}

func TestRecallModeSessionsSearchesFamily(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	openSessionAt(t, filepath.Join(dir, "proj-aaa-20260101-000000.000.db"),
		provider.Message{Role: provider.RoleUser, Content: "the zebra crossing plan"},
	)
	current := openSessionAt(t, filepath.Join(dir, "proj-aaa-20260102-000000.000.db"),
		provider.Message{Role: provider.RoleUser, Content: "unrelated chatter"},
	)
	feature := recallFeature(current, blackhole.DefaultConfig())

	text := mustRecall(t, feature, "zebra mode:sessions")
	if !strings.Contains(text, "zebra crossing plan") {
		t.Errorf("mode:sessions missed the past session\n%s", text)
	}
	if !strings.Contains(text, "(session: proj-aaa-20260101-000000.000.db)") {
		t.Errorf("mode:sessions hit is not labeled with its session\n%s", text)
	}
	if strings.Contains(text, "unrelated chatter") {
		t.Errorf("mode:sessions matched the non-matching current entry\n%s", text)
	}
	if text := mustRecall(t, feature, "quixotic mode:sessions"); !strings.Contains(text, "No matches") {
		t.Errorf("mode:sessions with no hit = %q, want No matches", text)
	}
}

func TestRecallModeSessionsDisabledIndex(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	openSessionAt(t, filepath.Join(dir, "proj-aaa-20260101-000000.000.db"),
		provider.Message{Role: provider.RoleUser, Content: "zebra alpha"},
	)
	current := openSessionAt(t, filepath.Join(dir, "proj-aaa-20260102-000000.000.db"),
		provider.Message{Role: provider.RoleUser, Content: "zebra beta"},
	)
	cfg := blackhole.DefaultConfig()
	cfg.IndexEnabled = false
	text := mustRecall(t, recallFeature(current, cfg), "zebra mode:sessions")
	if !strings.Contains(text, "zebra alpha") || !strings.Contains(text, "zebra beta") {
		t.Errorf("disabled-index mode:sessions missed a session\n%s", text)
	}
}
