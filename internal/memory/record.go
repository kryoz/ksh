package memory

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Type is what a record stores. The set is closed: a record of another kind is
// a note, not a memory.
type Type string

// The record types of the design doc.
const (
	TypeDecision   Type = "decision"
	TypeConvention Type = "convention"
	TypeGotcha     Type = "gotcha"
	TypeAttempt    Type = "attempt"
	TypePointer    Type = "pointer"
)

// Status is the lifecycle of a record. Stale is not one: it is derived from the
// sources and lives in the index, so a record file never changes because of it.
type Status string

// The record statuses.
const (
	StatusActive     Status = "active"
	StatusSuperseded Status = "superseded"
	StatusArchived   Status = "archived"
)

// The outcomes an attempt may carry. An attempt is a memory of what was tried
// and how it ended, so the outcome is a closed set and not free text.
const (
	OutcomeWorked  = "worked"
	OutcomeFailed  = "failed"
	OutcomePartial = "partial"
)

// Origin is who wrote a record. It decides what a record may become: a record
// the web wrote waits for a human even when the Gate accepted it.
type Origin string

// The record origins.
const (
	OriginUser         Origin = "user"
	OriginAgent        Origin = "agent"
	OriginAgentWeb     Origin = "agent-web"
	OriginConsolidator Origin = "consolidator"
	OriginImport       Origin = "import"
)

// Tier is where a record lives.
type Tier string

// The memory tiers.
const (
	TierCore    Tier = "core"
	TierNotes   Tier = "notes"
	TierInbox   Tier = "inbox"
	TierArchive Tier = "archive"
)

// Source is one path a record was written from, with the hash of its content at
// the moment of writing. The hash is what makes a record detectably stale.
type Source struct {
	Path string `yaml:"path"`
	Hash string `yaml:"hash"`
	// Blob is the hash git gives the content the record stands on, as the tree
	// of HEAD carries it. An uncommitted edit does not move it, and a source
	// the tree does not carry yet keeps the hash of its own content.
	Blob string `yaml:"blob,omitempty"`
	// Witness names the identifiers of the record text that live in the
	// content of the file: the names whose disappearance says the record no
	// longer describes the code.
	Witness []string `yaml:"witness,omitempty"`
}

// Record is one memory: a typed claim about the project, with the reason it was
// made and the change it makes to the actions of a future agent.
type Record struct {
	ID     string `yaml:"id"`
	Title  string `yaml:"title"`
	Claim  string `yaml:"claim"`
	Why    string `yaml:"why"`
	Impact string `yaml:"impact"`

	Type   Type   `yaml:"type"`
	Status Status `yaml:"status"`
	Origin Origin `yaml:"origin"`

	Sources    []Source `yaml:"sources,omitempty"`
	Supersedes []string `yaml:"supersedes,omitempty"`
	// SupersededBy names the record that replaced this one. It is set only with
	// StatusSuperseded.
	SupersededBy string `yaml:"superseded_by,omitempty"`
	// UpdateOf names the record this one would replace. It is set on a proposal
	// whose identifier already exists in the notes: the human sees the diff at
	// the review instead of two records about one thing.
	UpdateOf string `yaml:"update_of,omitempty"`

	// Problem and Outcome belong to an attempt: what was tried and how it ended.
	Problem string `yaml:"problem,omitempty"`
	Outcome string `yaml:"outcome,omitempty"`

	// SessionRef names one entry of a previous session, as
	// "<database>.db#<session id>#<entry id>" (the legacy two-part form is
	// also accepted). It is resolved through the session database, so the
	// entry stays reachable after the conversation is gone.
	SessionRef string `yaml:"session_ref,omitempty"`

	Created time.Time `yaml:"created"`
	Updated time.Time `yaml:"updated"`

	// Suggestion is the advice the consolidator left on an inbox record: what
	// a review may do with it. The consolidator writes the advice and nothing
	// else; the human decides.
	Suggestion *Suggestion `yaml:"suggestion,omitempty"`

	// Body is the free text under the frontmatter. The structured fields above
	// are what the Gate checks and the index stores; the body is what a human
	// writes for a human.
	Body string `yaml:"-"`
}

// DetailField is one field of a record as a review shows it: a label a human
// reads and the value the record carries.
type DetailField struct {
	// Name is the machine name of an editable field: what a client posts back.
	// A list field leaves it empty.
	Name  string `json:"name,omitempty"`
	Label string `json:"label"`
	Value string `json:"value"`
}

// Suggestion is one piece of advice the consolidator left on an inbox record.
// The consolidator moves nothing on its own: a suggestion waits in the file
// until a human decides.
type Suggestion struct {
	// Action is one of discard, merge_into, supersede, promote.
	Action string `yaml:"action"`
	// Target names the record a merge_into or a supersede points at.
	Target string `yaml:"target,omitempty"`
	Reason string `yaml:"reason,omitempty"`
}

// The actions a suggestion may carry.
const (
	SuggestDiscard   = "discard"
	SuggestMergeInto = "merge_into"
	SuggestSupersede = "supersede"
	SuggestPromote   = "promote"
	SuggestKeep      = "keep"
	SuggestArchive   = "archive"
)

func knownSuggestionAction(action string) bool {
	switch action {
	case SuggestDiscard, SuggestMergeInto, SuggestSupersede, SuggestPromote, SuggestKeep, SuggestArchive:
		return true
	}

	return false
}

// Filter narrows a listing or a search. A zero field does not narrow.
type Filter struct {
	Type   Type
	Status Status
	Tier   Tier
}

// Hit is one search result: the record, its rank and the reason it is stale.
type Hit struct {
	Record Record
	Score  float64
	// Stale names why the sources no longer match, "" while they do.
	Stale string
}

// dateLayout is the date a record file carries. A memory is written once and
// read for months, so it carries a day and not a clock.
const dateLayout = "2006-01-02"

// idPattern is the shape of a record identifier: the type, a dash, and an
// ASCII slug. The identifier becomes a file name, so anything else is refused
// before it reaches the disk.
var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,79}$`)

// Validate reports what a record must hold to be stored. The identifier is
// checked here and not only in the Gate: it becomes a path on the disk.
func (r Record) Validate() error {
	if !idPattern.MatchString(r.ID) {
		return fmt.Errorf("memory: identifier %q is not an ASCII slug of at most 80 characters", r.ID)
	}
	if !knownType(r.Type) {
		return fmt.Errorf("memory: record %s has unknown type %q", r.ID, r.Type)
	}
	// The identifier names its own type: the notes tier is a directory per type,
	// so a record filed under the wrong name would land in the wrong place.
	if !strings.HasPrefix(r.ID, string(r.Type)+"-") {
		return fmt.Errorf("memory: identifier %q does not start with its type %q", r.ID, r.Type)
	}
	if !knownStatus(r.Status) {
		return fmt.Errorf("memory: record %s has unknown status %q", r.ID, r.Status)
	}
	if !knownOrigin(r.Origin) {
		return fmt.Errorf("memory: record %s has unknown origin %q", r.ID, r.Origin)
	}
	if r.Status == StatusSuperseded && r.SupersededBy == "" {
		return fmt.Errorf("memory: record %s is superseded but names no replacement", r.ID)
	}
	for _, source := range r.Sources {
		if source.Path == "" {
			return fmt.Errorf("memory: record %s holds a source with no path", r.ID)
		}
	}

	return nil
}

// witnessText is the text a record names identifiers in: the same fields the
// Gate read at the write, so a confirm extracts the same witnesses again.
func (r Record) witnessText() string {
	return r.Title + "\n" + r.Claim + "\n" + r.Why + "\n" + r.Impact +
		"\n" + r.Problem + "\n" + r.Outcome
}

// Witnesses names the identifiers the sources of a record carry, one union:
// what a client that reads the record shows a human about why it may break.
func (r Record) Witnesses() []string {
	var out []string
	for _, source := range r.Sources {
		out = append(out, source.Witness...)
	}

	return slices.Sorted(slices.Values(out))
}

// Text is what the index stores and what a search ranks: the structured fields
// a human wrote, without the frontmatter syntax around them.
func (r Record) Text() string {
	parts := make([]string, 0, 8)
	for _, part := range []string{r.Title, r.Claim, r.Why, r.Impact, r.Problem, r.Outcome, r.Body} {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}

	return strings.Join(parts, "\n")
}

// Parse reads one record file: a YAML frontmatter between two --- lines and the
// free text under them. A file without a frontmatter is not a record.
func Parse(data []byte) (Record, error) {
	var record Record

	front, body, err := splitFrontmatter(data)
	if err != nil {
		return record, err
	}

	file := fileRecord{}
	if err := yaml.Unmarshal(front, &file); err != nil {
		return record, fmt.Errorf("memory: parsing frontmatter: %w", err)
	}

	record, err = file.toRecord(string(body))

	return record, err
}

// Render writes one record file: the frontmatter in a fixed key order, so two
// writes of the same record differ only where the record differs.
func Render(r Record) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}

	front, err := yaml.Marshal(fileRecord{
		ID:           r.ID,
		Type:         string(r.Type),
		Status:       string(r.Status),
		Origin:       string(r.Origin),
		Title:        r.Title,
		Outcome:      r.Outcome,
		SessionRef:   r.SessionRef,
		SupersededBy: r.SupersededBy,
		Claim:        r.Claim,
		Why:          r.Why,
		Impact:       r.Impact,
		Problem:      r.Problem,
		UpdateOf:     r.UpdateOf,
		Suggestion:   r.Suggestion,
		Sources:      fileSources(r.Sources),
		Supersedes:   r.Supersedes,
		Created:      dateOfTime(r.Created),
		Updated:      dateOfTime(r.Updated),
	})
	if err != nil {
		return nil, fmt.Errorf("memory: rendering frontmatter of %s: %w", r.ID, err)
	}

	var out strings.Builder
	out.WriteString("---\n")
	out.Write(front)
	if body := strings.TrimSpace(r.Body); body != "" {
		out.WriteString("---\n\n")
		out.WriteString(body)
		out.WriteString("\n")
	} else {
		out.WriteString("---\n")
	}

	return []byte(out.String()), nil
}

// fileRecord is the on-disk shape of a record. The dates are strings here: a
// hand-written file carries a day, and a YAML timestamp would read it back as a
// clock the author never wrote.
type fileRecord struct {
	ID           string       `yaml:"id"`
	Type         string       `yaml:"type"`
	Status       string       `yaml:"status"`
	Origin       string       `yaml:"origin"`
	Title        string       `yaml:"title,omitempty"`
	Claim        string       `yaml:"claim,omitempty"`
	Why          string       `yaml:"why,omitempty"`
	Impact       string       `yaml:"impact,omitempty"`
	Problem      string       `yaml:"problem,omitempty"`
	Outcome      string       `yaml:"outcome,omitempty"`
	SessionRef   string       `yaml:"session_ref,omitempty"`
	SupersededBy string       `yaml:"superseded_by,omitempty"`
	UpdateOf     string       `yaml:"update_of,omitempty"`
	Suggestion   *Suggestion  `yaml:"suggestion,omitempty"`
	Sources      []fileSource `yaml:"sources,omitempty"`
	Supersedes   []string     `yaml:"supersedes,omitempty"`
	Created      string       `yaml:"created,omitempty"`
	Updated      string       `yaml:"updated,omitempty"`
}

// fileSource is one source of a record on the disk.
type fileSource struct {
	Path    string   `yaml:"path"`
	Hash    string   `yaml:"hash,omitempty"`
	Blob    string   `yaml:"blob,omitempty"`
	Witness []string `yaml:"witness,omitempty"`
}

// toRecord converts the on-disk shape into a record, keeping the free text.
func (f fileRecord) toRecord(body string) (Record, error) {
	record := Record{
		ID:           f.ID,
		Title:        f.Title,
		Claim:        f.Claim,
		Why:          f.Why,
		Impact:       f.Impact,
		Type:         Type(f.Type),
		Status:       Status(f.Status),
		Origin:       Origin(f.Origin),
		Problem:      f.Problem,
		Outcome:      f.Outcome,
		SessionRef:   f.SessionRef,
		SupersededBy: f.SupersededBy,
		UpdateOf:     f.UpdateOf,
		Suggestion:   f.Suggestion,
		Supersedes:   f.Supersedes,
		Body:         strings.TrimSpace(body),
	}

	for _, source := range f.Sources {
		record.Sources = append(record.Sources, Source(source))
	}

	var err error
	if record.Created, err = dateOf(f.Created); err != nil {
		return record, fmt.Errorf("memory: record %s: %w", f.ID, err)
	}
	if record.Updated, err = dateOf(f.Updated); err != nil {
		return record, fmt.Errorf("memory: record %s: %w", f.ID, err)
	}

	return record, nil
}

// fileSources converts the sources of a record into their on-disk shape.
func fileSources(sources []Source) []fileSource {
	if len(sources) == 0 {
		return nil
	}
	out := make([]fileSource, 0, len(sources))
	for _, source := range sources {
		out = append(out, fileSource(source))
	}

	return out
}

// dateOf reads a date of a record file. An empty date is the zero time, which
// is what a record written by a tool without a clock carries.
func dateOf(value string) (time.Time, error) {
	if strings.TrimSpace(value) == "" {
		return time.Time{}, nil
	}
	parsed, err := time.Parse(dateLayout, strings.TrimSpace(value))
	if err != nil {
		return time.Time{}, fmt.Errorf("date %q is not %s", value, dateLayout)
	}

	return parsed, nil
}

// dateOf renders a date of a record file.
func dateOfTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}

	return value.Format(dateLayout)
}

// splitFrontmatter cuts the --- delimited head off a record file.
func splitFrontmatter(data []byte) (front, body []byte, err error) {
	text := string(data)
	const marker = "---"

	if !strings.HasPrefix(text, marker+"\n") {
		return nil, nil, errors.New("memory: a record file opens with a --- frontmatter line")
	}
	rest := text[len(marker)+1:]

	end := strings.Index(rest, "\n"+marker)
	if end < 0 {
		return nil, nil, errors.New("memory: a record file closes its frontmatter with a --- line")
	}

	return []byte(rest[:end]), []byte(rest[end+len("\n"+marker):]), nil
}

// knownType reports a type the harness knows.
func knownType(value Type) bool {
	switch value {
	case TypeDecision, TypeConvention, TypeGotcha, TypeAttempt, TypePointer:
		return true
	}

	return false
}

// knownStatus reports a status the harness knows.
func knownStatus(value Status) bool {
	switch value {
	case StatusActive, StatusSuperseded, StatusArchived:
		return true
	}

	return false
}

// knownOrigin reports an origin the harness knows.
func knownOrigin(value Origin) bool {
	switch value {
	case OriginUser, OriginAgent, OriginAgentWeb, OriginConsolidator, OriginImport:
		return true
	}

	return false
}

// DetailFields is what a record says beyond its title, in the order a review
// reads it. An empty field is left out: a screen shows what a record carries,
// not the shape of the format. The labels are display text and they live here:
// a client that named the fields of a record on its own would drift from it.
func DetailFields(view RecordView) []DetailField {
	record := view.Record
	fields := []DetailField{
		{Label: "суть", Value: record.Claim},
		{Label: "почему", Value: record.Why},
		{Label: "эффект", Value: record.Impact},
		{Label: "задача", Value: record.Problem},
		{Label: "итог", Value: record.Outcome},
		{Label: "обновляет", Value: record.UpdateOf},
		{Label: "устарела", Value: view.Stale},
		{Label: "подсказка консолидатора", Value: suggestionText(record.Suggestion)},
	}
	if len(record.Sources) > 0 {
		paths := make([]string, 0, len(record.Sources))
		for _, source := range record.Sources {
			paths = append(paths, source.Path)
		}
		fields = append(fields, DetailField{Label: "источники", Value: strings.Join(paths, ", ")})
	}
	fields = append(fields,
		DetailField{Label: "текст", Value: record.Body},
		DetailField{Label: "файл", Value: view.Path})

	out := make([]DetailField, 0, len(fields))
	for _, field := range fields {
		if trimmed := strings.TrimSpace(field.Value); trimmed != "" {
			out = append(out, DetailField{Label: field.Label, Value: trimmed})
		}
	}

	return out
}

// EditableFields is the part of a record a human may rewrite, in the order a
// form shows it. The name is what a client posts back and the label is what it
// prints, so the field set of a record stays owned by this package. An empty
// field is kept: a record that carries no why yet is a record whose why is
// waiting to be written.
func EditableFields(record Record) []DetailField {
	return []DetailField{
		{Name: "title", Label: "заголовок", Value: record.Title},
		{Name: "claim", Label: "суть", Value: record.Claim},
		{Name: "why", Label: "почему", Value: record.Why},
		{Name: "impact", Label: "эффект", Value: record.Impact},
		{Name: "body", Label: "текст", Value: record.Body},
	}
}

// suggestionText is the advice of the consolidator as the one line a review shows.
func suggestionText(suggestion *Suggestion) string {
	if suggestion == nil {
		return ""
	}

	text := suggestion.Action
	if suggestion.Target != "" {
		text += " -> " + suggestion.Target
	}
	if suggestion.Reason != "" {
		text += " (" + suggestion.Reason + ")"
	}

	return text
}
