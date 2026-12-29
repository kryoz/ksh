package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/blackhole"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// Search implements tools.MemorySource.
func (s memorySource) Search(ctx context.Context, query string, limit int) ([]tools.MemoryHit, error) {
	hits, err := s.svc.Search(ctx, query, memory.Filter{})
	if err != nil {
		return nil, err
	}
	// A limit the model asked for narrows the budget the memory configured; it
	// never widens it. A limit of zero is the model leaving the choice to the
	// memory, which is what the schema tells it to do.
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}

	out := make([]tools.MemoryHit, 0, len(hits))
	for _, hit := range hits {
		out = append(out, tools.MemoryHit{
			ID:    hit.Record.ID,
			Title: hit.Record.Title,
			Type:  string(hit.Record.Type),
			Stale: hit.Stale,
			Path:  hit.Record.RelPath(),
		})
	}

	return out, nil
}

// Get implements tools.MemorySource.
func (s memorySource) Get(ctx context.Context, id string) (tools.MemoryRecord, error) {
	view, err := s.svc.Record(ctx, id)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return tools.MemoryRecord{}, fmt.Errorf("memory: запись %s не найдена", id)
		}

		return tools.MemoryRecord{}, err
	}

	record := view.Record
	sources := make([]string, 0, len(record.Sources))
	for _, source := range record.Sources {
		sources = append(sources, source.Path)
	}

	return tools.MemoryRecord{
		ID:         record.ID,
		Title:      record.Title,
		Claim:      record.Claim,
		Why:        record.Why,
		Impact:     record.Impact,
		Type:       string(record.Type),
		Status:     string(record.Status),
		Origin:     string(record.Origin),
		Body:       record.Body,
		Path:       view.Path,
		Stale:      view.Stale,
		Witnesses:  record.Witnesses(),
		Sources:    sources,
		SessionRef: record.SessionRef,
	}, nil
}

// Used implements tools.MemorySource.
func (s memorySource) Used(via string) {
	s.svc.Used(via)
}

// Propose implements tools.MemorySource.
func (s memorySource) Propose(ctx context.Context, p tools.MemoryProposal) ([]tools.MemoryViolation, error) {
	ref, err := s.resolveSessionRef(p.SessionRef)
	if err != nil {
		return nil, err
	}
	p.SessionRef = ref
	violations, err := s.svc.Propose(ctx, "tool", memory.Proposal{
		Type:       memory.Type(p.Type),
		Key:        p.Key,
		Title:      p.Title,
		Claim:      p.Claim,
		Why:        p.Why,
		Impact:     p.Impact,
		Sources:    sourcePaths(p.Sources),
		SessionRef: p.SessionRef,
		Outcome:    p.Outcome,
		Body:       p.Body,
		Origin:     memory.OriginAgent,
	})
	if err != nil {
		return nil, err
	}
	out := make([]tools.MemoryViolation, 0, len(violations))

	for _, violation := range violations {
		out = append(out, tools.MemoryViolation{
			Field:   violation.Field,
			Rule:    violation.Rule,
			Message: violation.Message,
		})
	}
	return out, nil
}

// sourcePaths turns the paths a model named into the sources of a record. The
// hash is filled in by the memory: a source is a claim about a file as it is
// now, and a model cannot state it.
func sourcePaths(paths []string) []memory.Source {
	if len(paths) == 0 {
		return nil
	}

	out := make([]memory.Source, 0, len(paths))
	for _, path := range paths {
		out = append(out, memory.Source{Path: path})
	}

	return out
}

// resolveSessionRef turns a session_ref into the canonical "<file>.db#<entry id>".
// A numeric handle is a recall index in that session and is resolved through the
// session database; an id handle is only checked for existence. Empty is empty.
func (s memorySource) resolveSessionRef(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	file, handle, found := strings.Cut(ref, "#")
	if !found || handle == "" || strings.Contains(file, "/") || strings.Contains(file, "\\") || !strings.HasSuffix(file, ".db") {
		return "", fmt.Errorf("memory: session_ref %q is not \"<session file>.db#<entry id or recall index>\"", ref)
	}
	sess, err := session.Open(filepath.Join(s.sessionsDir, file))
	if err != nil {
		return "", fmt.Errorf("memory: opening session %s: %w", file, err)
	}
	defer func() { _ = sess.Close() }()
	if n, err := strconv.Atoi(handle); err == nil {
		history, err := blackhole.Load(sess)
		if err != nil {
			return "", fmt.Errorf("memory: reading session %s: %w", file, err)
		}
		for _, entry := range history.Entries {
			if entry.Index == n {
				return file + "#" + entry.ID, nil
			}
		}
		return "", fmt.Errorf("memory: session %s has no entry #%d", file, n)
	}
	if sess.EntryByID(handle) == nil {
		return "", fmt.Errorf("memory: session %s has no entry %s", file, handle)
	}
	return ref, nil
}
