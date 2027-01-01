package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/protocol"
)

// maxMemoryPageSize caps one page of a memory list, so a client cannot ask
// for the whole memory in one go and defeat the pagination.
const maxMemoryPageSize = 100

func (m *memoryService) Remember(ctx context.Context, text string) (json.RawMessage, error) {
	if m == nil {
		return nil, errors.New("memory: в этом проекте память не включена")
	}

	proposal, err := memory.ParseRememberLine(text)
	if err != nil {
		return nil, err
	}

	record, violations, err := m.svc.Remember(ctx, proposal)
	if err != nil {
		return nil, err
	}
	if len(violations) > 0 {
		return nil, fmt.Errorf("memory: запись отклонена:\n%s", renderViolations(violations))
	}

	return json.Marshal(map[string]any{
		"id":   record.ID,
		"path": memory.RecordPath(memory.TierNotes, record),
		"text": fmt.Sprintf("Записано: %s", record.ID),
	})
}

// Review is the review of the memory from a client: the inbox, the actions over
// one proposal, what a turn carried and the verdict of a user. The action is
// validated here, so a client cannot ask for an action the memory does not have.
func (m *memoryService) Review(ctx context.Context, params protocol.MemoryReviewParams) (json.RawMessage, error) {
	if m == nil {
		return nil, errors.New("memory: в этом проекте память не включена")
	}

	report, err := m.review(ctx, params)
	if err != nil {
		return nil, err
	}

	return json.Marshal(report)
}

// review runs one action of the review and renders its answer.
func (m *memoryService) review(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if (params.Action == "inbox" || params.Action == "search") && (params.Limit < 0 || params.Offset < 0) {
		return protocol.MemoryReviewReport{}, fmt.Errorf("memory: offset and limit must not be negative")
	}
	switch params.Action {
	case "inbox":
		return m.reviewInbox(ctx, params)
	case "detail":
		return m.reviewDetail(ctx, params)
	case "promote":
		return m.reviewPromote(ctx, params)
	case "reject":
		return m.reviewReject(ctx, params)
	case "delete":
		return m.reviewDelete(ctx, params)
	case "confirm":
		return m.reviewConfirm(ctx, params)
	case "update":
		return m.reviewUpdate(ctx, params)
	case "supersede":
		return m.reviewSupersede(ctx, params)
	case "archive":
		return m.reviewArchive(ctx, params)
	case "unarchive":
		return m.reviewUnarchive(ctx, params)
	case "reindex":
		return m.reviewReindex(ctx)
	case "injection":
		return m.reviewInjection(params)
	case "feedback":
		return m.reviewFeedback(params)
	case "consolidate":
		return m.reviewConsolidate(ctx)
	case "consolidate_notes":
		return m.reviewConsolidateNotes(ctx)
	case "apply_suggestion":
		return m.reviewApplySuggestion(ctx, params)
	case "stale":
		return m.reviewStale(ctx)
	case "search":
		return m.reviewSearch(ctx, params)
	case "stats":
		return m.reviewStats(ctx)
	}

	return protocol.MemoryReviewReport{}, fmt.Errorf("memory: неизвестное действие ревью %q", params.Action)
}

// reviewConsolidate runs the consolidator over the inbox and answers what it
// advised. The advice is advice: the report names the records, the human
// decides at the review.
func (m *memoryService) reviewConsolidate(ctx context.Context) (protocol.MemoryReviewReport, error) {
	report, err := m.Consolidate(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	out := protocol.MemoryReviewReport{
		Action: "consolidate",
		Count:  report.Suggested,
		Text: fmt.Sprintf("Консолидация: просмотрено %d, подсказок оставлено %d",
			report.Scanned, report.Suggested),
	}
	actions := make([]string, 0, len(report.ByAction))
	for action := range report.ByAction {
		actions = append(actions, action)
	}
	sort.Strings(actions)
	for _, action := range actions {
		out.Items = append(out.Items, protocol.MemoryReviewItem{
			ID:               action,
			SuggestionAction: fmt.Sprintf("%d", report.ByAction[action]),
		})
	}

	return out, nil
}

// reviewConsolidateNotes runs the consolidator over the active notes and
// answers what it applied: the notes run applies each suggestion at once, so
// the report carries the changes with their outcome for the log modal.
func (m *memoryService) reviewConsolidateNotes(ctx context.Context) (protocol.MemoryReviewReport, error) {
	report, err := m.ConsolidateNotes(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}
	applied, failed := 0, 0
	for _, change := range report.Changes {
		if change.Applied {
			applied++
		} else if change.ApplyError != "" {
			failed++
		}
	}
	out := protocol.MemoryReviewReport{
		Action: "consolidate_notes",
		Count:  report.Suggested,
		Text: fmt.Sprintf("Консолидация заметок: просмотрено %d, подсказок %d, применено %d, ошибок %d, stale снято правилом: %d",
			report.Scanned, report.Suggested, applied, failed, len(report.StaleConfirmed)),
	}
	for _, id := range report.StaleConfirmed {
		out.Items = append(out.Items, protocol.MemoryReviewItem{
			ID:               id,
			SuggestionAction: "confirm",
			Applied:          true,
		})
	}
	if report.StaleError != "" {
		out.Items = append(out.Items, protocol.MemoryReviewItem{
			ID:               "stale",
			SuggestionAction: "confirm-error",
			SuggestionReason: report.StaleError,
		})
	}
	for _, change := range report.Changes {
		out.Items = append(out.Items, protocol.MemoryReviewItem{
			ID:               change.ID,
			Title:            change.Title,
			SuggestionAction: change.Action,
			SuggestionTarget: change.Target,
			SuggestionReason: change.Reason,
			Applied:          change.Applied,
			ApplyError:       change.ApplyError,
		})
	}
	return out, nil
}

// reviewApplySuggestion applies the consolidator's suggestion on one note.
func (m *memoryService) reviewApplySuggestion(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if err := m.svc.ApplySuggestion(ctx, params.RecordID); err != nil {
		return protocol.MemoryReviewReport{}, err
	}
	return protocol.MemoryReviewReport{
		Action: "apply_suggestion",
		Text:   fmt.Sprintf("Подсказка применена: %s", params.RecordID),
		Items:  []protocol.MemoryReviewItem{{ID: params.RecordID}},
	}, nil
}

// reviewInbox lists the proposals that wait, oldest first, and the age of the
// oldest one: the number a status bar shows.
func (m *memoryService) reviewInbox(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	items, err := m.svc.Inbox(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	report := protocol.MemoryReviewReport{Action: "inbox", Total: len(items)}
	if len(items) > 0 {
		report.Oldest = memory.HumanAge(items[0].Age)
		report.Text = fmt.Sprintf("Входящих: %d, самая старая ждёт %s", report.Total, report.Oldest)
	} else {
		report.Text = "Входящих нет."
	}

	entries := make([]protocol.MemoryReviewItem, 0, len(items))
	for _, item := range items {
		entry := protocol.MemoryReviewItem{
			ID:       item.Record.ID,
			Type:     string(item.Record.Type),
			Status:   string(item.Record.Status),
			Origin:   string(item.Record.Origin),
			Title:    item.Record.Title,
			Age:      memory.HumanAge(item.Age),
			UpdateOf: item.UpdateOf,
			Diff:     item.Diff,
		}
		if item.Suggestion != nil {
			entry.SuggestionAction = item.Suggestion.Action
			entry.SuggestionTarget = item.Suggestion.Target
			entry.SuggestionReason = item.Suggestion.Reason
		}
		entries = append(entries, entry)
	}

	start, end := pageWindow(len(entries), params.Limit, params.Offset)
	report.Items = entries[start:end]
	report.Count = len(report.Items)

	return report, nil
}

// reviewDetail answers one record in full: the fields a list leaves out, so a
// review screen expands a record without reading its file. The record is read
// from any tier, so the notes browser and the inbox share the one action.
func (m *memoryService) reviewDetail(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	view, err := m.svc.Record(ctx, params.RecordID)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	record := view.Record
	item := protocol.MemoryReviewItem{
		ID:       record.ID,
		Type:     string(record.Type),
		Status:   string(record.Status),
		Origin:   string(record.Origin),
		Title:    record.Title,
		Age:      memory.HumanAge(time.Since(record.Updated)),
		UpdateOf: record.UpdateOf,
		Reason:   view.Stale,
		Detail:   memory.DetailFields(view),
		Editable: memory.EditableFields(record),
	}
	if record.Suggestion != nil {
		item.SuggestionAction = record.Suggestion.Action
		item.SuggestionTarget = record.Suggestion.Target
		item.SuggestionReason = record.Suggestion.Reason
	}

	return protocol.MemoryReviewReport{
		Action: "detail",
		Text:   record.Title,
		Count:  1,
		Items:  []protocol.MemoryReviewItem{item},
	}, nil
}

// reviewStale lists the records whose sources no longer match the disk. The
// check runs here, so a review screen sees the same list a `mem stale` prints.
func (m *memoryService) reviewStale(ctx context.Context) (protocol.MemoryReviewReport, error) {
	stale, err := m.svc.Stale(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	report := protocol.MemoryReviewReport{Action: "stale", Count: len(stale)}
	if len(stale) == 0 {
		report.Text = "Устаревших записей нет."

		return report, nil
	}

	report.Text = fmt.Sprintf("Устаревших записей: %d", report.Count)
	for _, item := range stale {
		report.Items = append(report.Items, protocol.MemoryReviewItem{
			ID:     item.Record.ID,
			Type:   string(item.Record.Type),
			Status: string(item.Record.Status),
			Origin: string(item.Record.Origin),
			Title:  item.Record.Title,
			Age:    memory.HumanAge(time.Since(item.Record.Updated)),
			Reason: item.Reason,
		})
	}

	return report, nil
}

// reviewPromote moves one proposal into the notes through the Gate.
func (m *memoryService) reviewPromote(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	record, violations, err := m.svc.Promote(ctx, params.RecordID, nil, params.ConfirmWeb)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}
	if len(violations) > 0 {
		return protocol.MemoryReviewReport{
			Action: "promote",
			Text:   "Запись отклонена:\n" + renderViolations(violations),
		}, nil
	}

	return protocol.MemoryReviewReport{
		Action: "promote",
		Text:   fmt.Sprintf("Принято: %s", record.ID),
		Items:  []protocol.MemoryReviewItem{{ID: record.ID, Type: string(record.Type)}},
	}, nil
}

// reviewSearch is the notes browser: the records a filter keeps, each with the
// reason its sources no longer match.
func (m *memoryService) reviewSearch(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	tier := memory.TierNotes
	if params.Tier == string(memory.TierArchive) {
		tier = memory.TierArchive
	} else if params.Tier != "" && params.Tier != string(memory.TierNotes) {
		return protocol.MemoryReviewReport{}, fmt.Errorf("memory: неизвестный уровень поиска %q", params.Tier)
	}
	filter := memory.Filter{Tier: tier, Type: memory.Type(params.Type), Status: memory.Status(params.Status)}

	hits, err := m.svc.Browse(ctx, params.Query, filter, 0)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	entries := make([]protocol.MemoryReviewItem, 0, len(hits))
	for _, hit := range hits {
		if params.StaleOnly && hit.Stale == "" {
			continue
		}
		entry := protocol.MemoryReviewItem{
			ID:     hit.Record.ID,
			Type:   string(hit.Record.Type),
			Status: string(hit.Record.Status),
			Origin: string(hit.Record.Origin),
			Title:  hit.Record.Title,
			Age:    memory.HumanAge(time.Since(hit.Record.Updated)),
			Reason: hit.Stale,
		}
		if hit.Record.Suggestion != nil {
			entry.SuggestionAction = hit.Record.Suggestion.Action
			entry.SuggestionTarget = hit.Record.Suggestion.Target
			entry.SuggestionReason = hit.Record.Suggestion.Reason
		}
		entries = append(entries, entry)
	}

	report := protocol.MemoryReviewReport{Action: "search", Total: len(entries)}
	if report.Total == 0 {
		report.Text = "Записей нет."
	} else {
		report.Text = fmt.Sprintf("Записей: %d", report.Total)
	}
	start, end := pageWindow(len(entries), params.Limit, params.Offset)
	report.Items = entries[start:end]
	report.Count = len(report.Items)

	return report, nil
}

// reviewStats is the state screen: the same numbers an exporter would publish,
// rendered here so the screen does not depend on monitoring being up.
func (m *memoryService) reviewStats(ctx context.Context) (protocol.MemoryReviewReport, error) {
	state, err := m.svc.State(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	stats := state.Stats
	proposals := stats.ProposalsAccepted + stats.ProposalsRejected +
		stats.ProposalsDuplicate + stats.ProposalsRateLimited
	recalls := stats.RecallsHit + stats.RecallsEmpty + stats.RecallsTimeout + stats.RecallsError

	byType := map[string]int{}
	for recordType, count := range state.ByType {
		byType[string(recordType)] = count
	}
	byStatus := map[string]int{}
	for status, count := range state.ByStatus {
		byStatus[string(status)] = count
	}

	out := &protocol.MemoryStats{
		Notes:        state.Notes,
		Inbox:        state.Inbox,
		Archive:      state.Archive,
		ByType:       byType,
		ByStatus:     byStatus,
		Stale:        state.Stale,
		StaleShare:   memory.Share(state.Stale, state.Notes),
		CoreBytes:    state.CoreBytes,
		InboxOldest:  memory.HumanAge(state.InboxOldest),
		Proposals:    proposals,
		PromoteShare: memory.Share(stats.Reviews["promote"], stats.ProposalsAccepted),
		Recalls:      recalls,
		RecallAvg:    memory.Milliseconds(avg(stats.RecallDuration, recalls)),
		InjectedAvg:  memory.Tokens(avgFloat(stats.InjectedTokens, recalls)),
		Feedback:     stats.Feedback,
		Reviews:      stats.Reviews,
		Violations:   stats.Violations,
	}

	text := fmt.Sprintf("Записей: %d, в архиве: %d, устаревших: %s",
		state.Notes, state.Archive, out.StaleShare)

	return protocol.MemoryReviewReport{Action: "stats", Text: text, Count: state.Notes, Stats: out}, nil
}

// avg is the mean of a total over a count, zero when there is nothing to average.
func avg(total time.Duration, count int) time.Duration {
	if count == 0 {
		return 0
	}

	return total / time.Duration(count)
}

// avgFloat is the mean of a total over a count, zero when there is nothing to
// average. It exists for the totals that are not durations.
func avgFloat(total int, count int) float64 {
	if count == 0 {
		return 0
	}

	return float64(total) / float64(count)
}

// reviewReject removes one proposal from the inbox.
func (m *memoryService) reviewReject(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	reason := params.Reason
	if reason == "" {
		reason = "без причины"
	}
	if err := m.svc.Reject(ctx, params.RecordID, reason); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "reject",
		Text:   fmt.Sprintf("Отклонено: %s", params.RecordID),
	}, nil
}

// reviewDelete forgets one approved record. The action destroys a record, so it
// travels only with an explicit confirmation from the client: a page that shows a
// button is not yet a decision of the human who clicked it.
func (m *memoryService) reviewDelete(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if !params.ConfirmWeb {
		return protocol.MemoryReviewReport{}, errors.New("memory: удаление записи требует подтверждения")
	}
	if err := m.svc.Delete(ctx, params.RecordID); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "delete",
		Text:   fmt.Sprintf("Удалено: %s", params.RecordID),
	}, nil
}

// reviewConfirm is the answer a human gives to a stale record: the code was read
// and the record still says what the code says, so the source hashes move to
// what the disk holds and the mark goes away at its cause.
func (m *memoryService) reviewConfirm(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	record, err := m.svc.Confirm(ctx, params.RecordID)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "confirm",
		Text:   fmt.Sprintf("Подтверждено: %s, хеши источников обновлены", record.ID),
		Items:  []protocol.MemoryReviewItem{{ID: record.ID, Type: string(record.Type)}},
	}, nil
}

// reviewUpdate is the rewrite of a record: the fields the form sent go over the
// record as it stands, through the Gate. An empty form is refused: a save that
// changes nothing is a click the human did not mean.
func (m *memoryService) reviewUpdate(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if len(params.Edits) == 0 {
		return protocol.MemoryReviewReport{}, errors.New("memory: переписать нечего: форма пуста")
	}

	record, violations, err := m.svc.Rewrite(ctx, params.RecordID, memory.Edits{
		Title:  params.Edits["title"],
		Claim:  params.Edits["claim"],
		Why:    params.Edits["why"],
		Impact: params.Edits["impact"],
		Body:   params.Edits["body"],
	})
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}
	if len(violations) > 0 {
		return protocol.MemoryReviewReport{
			Action: "update",
			Text:   "Запись отклонена:\n" + renderViolations(violations),
		}, nil
	}

	return protocol.MemoryReviewReport{
		Action: "update",
		Text:   fmt.Sprintf("Записано: %s", record.ID),
		Items:  []protocol.MemoryReviewItem{{ID: record.ID, Type: string(record.Type)}},
	}, nil
}

// reviewSupersede marks one record as replaced by another: the memory keeps the
// old text and says why the agent must not act on it.
func (m *memoryService) reviewSupersede(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if params.Target == "" {
		return protocol.MemoryReviewReport{}, errors.New("memory: укажите id записи, которая заменяет эту")
	}
	if err := m.svc.Supersede(ctx, params.RecordID, params.Target); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "supersede",
		Text:   fmt.Sprintf("Помечено устаревшим: %s, заменена на %s", params.RecordID, params.Target),
	}, nil
}

// reviewArchive moves one record out of the recall. It is the reversible door,
// so it asks for no confirmation the way a delete does.
func (m *memoryService) reviewArchive(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if err := m.svc.Archive(ctx, params.RecordID); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "archive",
		Text:   fmt.Sprintf("В архив: %s", params.RecordID),
	}, nil
}

// reviewUnarchive brings one record back from the archive into the notes. The
// record re-enters the index with it, so no reindex follows.
func (m *memoryService) reviewUnarchive(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if err := m.svc.Unarchive(ctx, params.RecordID); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "unarchive",
		Text:   fmt.Sprintf("Из архива: %s", params.RecordID),
	}, nil
}

// reviewReindex rebuilds the search index from the record files: the same
// recovery the CLI reindex runs, for a client that works in the GUI.
func (m *memoryService) reviewReindex(ctx context.Context) (protocol.MemoryReviewReport, error) {
	if err := m.svc.Reindex(ctx); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "reindex",
		Text:   "Индекс пересобран.",
	}, nil
}

// reviewInjection answers what one turn carried of the memory.
func (m *memoryService) reviewInjection(params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	injected := m.svc.Injection(params.TurnID)

	report := protocol.MemoryReviewReport{Action: "injection", Count: len(injected)}
	if len(injected) == 0 {
		report.Text = "Этот ход не нёс записей памяти."

		return report, nil
	}

	report.Text = fmt.Sprintf("Ход нёс %d записей памяти.", len(injected))
	for _, record := range injected {
		item := protocol.MemoryReviewItem{
			ID:    record.ID,
			Title: record.Title,
		}
		if record.Stale != "" {
			item.Status = "possibly stale: " + record.Stale
		}
		report.Items = append(report.Items, item)
	}

	return report, nil
}

// reviewFeedback records a verdict of a user over what a turn injected.
func (m *memoryService) reviewFeedback(params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if err := m.svc.Feedback(params.TurnID, params.RecordID, params.Verdict); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "feedback",
		Text:   fmt.Sprintf("Оценка принята: %s", params.Verdict),
	}, nil
}

// renderViolations writes the refusals of the Gate as one line per field.
func renderViolations(violations []memory.Violation) string {
	var out strings.Builder

	for _, violation := range violations {
		fmt.Fprintf(&out, "- %s: %s\n", violation.Field, violation.Message)
	}

	return strings.TrimRight(out.String(), "\n")
}

// pageWindow bounds one page of a list, the same window ListPage cuts: a
// non-positive limit is the whole list from the offset, a limit above the
// cap is clamped, an offset past the end is an empty page.
func pageWindow(total, limit, offset int) (start, end int) {
	if limit <= 0 {
		if offset > total {
			offset = total
		}
		return offset, total
	}
	if limit > maxMemoryPageSize {
		limit = maxMemoryPageSize
	}
	if offset > total {
		offset = total
	}
	end = offset + limit
	if end > total {
		end = total
	}
	return offset, end
}

// memorySource is the memory service seen by the tools: the shapes they speak,
// built here so the memory package never imports the tool package.
type memorySource struct {
	svc         *memory.Service
	sessionsDir string
}
