package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// keyPattern is the shape of the key of a proposal: an ASCII slug of at most 60
// characters. The identifier becomes a file name, so anything else is refused
// before it reaches the disk.
var keyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,59}$`)

// keyMaxChars is the length the key of a proposal may reach.
const keyMaxChars = 60

// Proposal is what a writer offers the memory. The Gate checks a proposal and
// never a record: a record already carries an identifier and a status, a
// proposal carries the type and the key a writer chose.
type Proposal struct {
	Type    Type
	Key     string
	Title   string
	Claim   string
	Why     string
	Impact  string
	Sources []Source
	Problem string
	Outcome string
	Body    string
	Origin  Origin
	// SessionRef names one entry of a previous session, as
	// "<session file>.db#<entry id>". Empty when the record does not stand on
	// a past conversation.
	SessionRef string
	// Target is where the writer wants the record to land. A change of the core
	// is a proposal too: it waits for a human like any other.
	Target Tier
}

// ID is the identifier the proposal asks for. It is the type and the key, so
// the same entity written twice is one record and not two.
func (p Proposal) ID() string {
	return string(p.Type) + "-" + p.Key
}

// Record builds the record a proposal asks for. The dates are left to the
// caller: a proposal is checked before it is written, and the write is what
// stamps it.
func (p Proposal) Record() Record {
	return Record{
		ID:         p.ID(),
		Title:      p.Title,
		Claim:      p.Claim,
		Why:        p.Why,
		Impact:     p.Impact,
		Type:       p.Type,
		Status:     StatusActive,
		Origin:     p.Origin,
		Sources:    p.Sources,
		Problem:    p.Problem,
		Outcome:    p.Outcome,
		Body:       p.Body,
		SessionRef: p.SessionRef,
	}
}

// witnessText is the text a record names identifiers in: the fields a writer
// authors, not the body a human keeps for a human.
func (p Proposal) witnessText() string {
	return p.Title + "\n" + p.Claim + "\n" + p.Why + "\n" + p.Impact +
		"\n" + p.Problem + "\n" + p.Outcome
}

// Violation is one rule that refused a proposal. It names the field of the form
// so a review screen can highlight it, and the rule so a metric can count it.
type Violation struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// Gate is what refuses a proposal. It returns every violation it found and not
// the first one: a writer that learns the rules one at a time writes the same
// record five times.
type Gate interface {
	Check(p Proposal) []Violation
	// Hashes fills the hash of every source that exists on the disk. A source
	// is a claim about a file as it is now, and only the Gate knows the project
	// root the path is named from.
	Hashes(p Proposal) Proposal
}

// GateConfig is what the Gate is configured with.
type GateConfig struct {
	// ClaimMaxChars is how long a claim may be. A claim is one sentence of what
	// is true, not an essay.
	ClaimMaxChars int
	// RequireExistingSourcePath refuses a source whose file is not on the disk.
	// A record about a file that does not exist is a record about nothing.
	RequireExistingSourcePath bool
	// MinCyrillicShare is the share of Cyrillic letters among the letters of a
	// text, outside code spans. The memory is written in Russian, and a record
	// in another language is a record the next agent will not read.
	MinCyrillicShare float64
}

// DefaultGateConfig returns the configuration of a Gate nobody configured.
func DefaultGateConfig() GateConfig {
	return GateConfig{
		ClaimMaxChars:             500,
		RequireExistingSourcePath: true,
		MinCyrillicShare:          0.5,
	}
}

// RuleGate is the Gate of one project. It resolves a source path against the
// project root, because a source is named from the repository and not from the
// memory directory.
type RuleGate struct {
	cfg  GateConfig
	root string
	base *baselineSet
}

// NewGate returns the Gate of one project root.
func NewGate(cfg GateConfig, root string) *RuleGate {
	return &RuleGate{cfg: cfg, root: root, base: newBaseline(root)}
}

// Check implements Gate.
func (g *RuleGate) Check(p Proposal) []Violation {
	var out []Violation

	out = append(out, g.checkType(p)...)
	out = append(out, g.checkKey(p)...)
	out = append(out, g.checkTitle(p)...)
	out = append(out, g.checkClaim(p)...)
	out = append(out, g.checkImpact(p)...)
	out = append(out, g.checkWhy(p)...)
	out = append(out, g.checkSources(p)...)
	out = append(out, g.checkAttempt(p)...)
	out = append(out, g.checkSecrets(p)...)
	out = append(out, g.checkLanguage(p)...)
	out = append(out, g.checkCJK(p)...)
	out = append(out, g.checkSessionRef(p)...)

	return out
}

// checkType refuses a type the harness does not know.
func (g *RuleGate) checkType(p Proposal) []Violation {
	if knownType(p.Type) {
		return nil
	}

	return []Violation{{
		Field:   "type",
		Rule:    RuleType,
		Message: msgType(string(p.Type)),
	}}
}

// checkKey refuses a key that is not an ASCII slug.
func (g *RuleGate) checkKey(p Proposal) []Violation {
	key := strings.TrimSpace(p.Key)
	switch {
	case key == "":
		return []Violation{{Field: "key", Rule: RuleKeyEmpty, Message: msgKeyEmpty()}}
	case len(key) > keyMaxChars:
		return []Violation{{
			Field:   "key",
			Rule:    RuleKeyLong,
			Message: msgKeyLong(len(key), keyMaxChars),
		}}
	case !keyPattern.MatchString(key):
		return []Violation{{
			Field:   "key",
			Rule:    RuleKeyShape,
			Message: msgKeyShape(),
		}}
	}

	return nil
}

// checkTitle refuses a record without a title: the title is what a search shows
// and what a review lists.
func (g *RuleGate) checkTitle(p Proposal) []Violation {
	if strings.TrimSpace(p.Title) != "" {
		return nil
	}

	return []Violation{{Field: "title", Rule: RuleTitleRequired, Message: msgTitleRequired()}}
}

// checkClaim refuses a claim that is empty or too long.
func (g *RuleGate) checkClaim(p Proposal) []Violation {
	claim := strings.TrimSpace(p.Claim)
	if claim == "" {
		return []Violation{{Field: "claim", Rule: RuleClaimRequired, Message: msgClaimRequired()}}
	}
	if limit := g.cfg.ClaimMaxChars; limit > 0 && utf8.RuneCountInString(claim) > limit {
		return []Violation{{
			Field:   "claim",
			Rule:    RuleClaimLong,
			Message: msgClaimLong(utf8.RuneCountInString(claim), limit),
		}}
	}

	return nil
}

// checkImpact refuses a record that says nothing about how a future agent acts
// differently. This is the whole point of the memory: a record that changes no
// action is a note.
func (g *RuleGate) checkImpact(p Proposal) []Violation {
	if strings.TrimSpace(p.Impact) != "" {
		return nil
	}

	return []Violation{{Field: "impact", Rule: RuleImpactRequired, Message: msgImpactRequired()}}
}

// checkWhy refuses a decision or a convention without its reason.
func (g *RuleGate) checkWhy(p Proposal) []Violation {
	switch p.Type {
	case TypeDecision, TypeConvention:
		if strings.TrimSpace(p.Why) != "" {
			return nil
		}

		return []Violation{{Field: "why", Rule: RuleWhyRequired, Message: msgWhyRequired(string(p.Type))}}
	}

	return nil
}

// checkSources refuses a record that must name its sources, and a source whose
// file is not on the disk.
func (g *RuleGate) checkSources(p Proposal) []Violation {
	// An import record cites wiki pages the user deletes after the run, so it
	// keeps no sources at all: the import loop checks the provenance itself.
	required := p.Type == TypeConvention || p.Type == TypeGotcha || p.Type == TypePointer
	if required && len(p.Sources) == 0 && p.Origin != OriginImport {
		return []Violation{{Field: "sources", Rule: RuleSourcesRequired, Message: msgSourcesRequired(string(p.Type))}}
	}

	var out []Violation
	for index, source := range p.Sources {
		field := fmt.Sprintf("sources.%d.path", index)
		if strings.TrimSpace(source.Path) == "" {
			out = append(out, Violation{Field: field, Rule: RuleSourceEmpty, Message: msgSourceEmpty()})

			continue
		}
		// The root check runs whatever the config says about existence: a
		// source outside the project is a path a writer must not name at all.
		resolved, err := resolveSource(g.root, source.Path)
		if err != nil {
			out = append(out, Violation{Field: field, Rule: RuleSourceOutsideRoot, Message: msgSourceOutsideRoot(source.Path)})

			continue
		}
		if !g.cfg.RequireExistingSourcePath {
			continue
		}
		if _, err := os.Stat(resolved); err != nil {
			out = append(out, Violation{
				Field:   field,
				Rule:    RuleSourceMissing,
				Message: msgSourceMissing(source.Path),
			})
		}
	}

	return out
}

// checkAttempt refuses an attempt that does not say what was tried and how it
// ended. An attempt without an outcome is a story, not a memory.
func (g *RuleGate) checkAttempt(p Proposal) []Violation {
	if p.Type != TypeAttempt {
		return nil
	}

	var out []Violation
	if strings.TrimSpace(p.Problem) == "" {
		out = append(out, Violation{Field: "problem", Rule: RuleProblemRequired, Message: msgProblemRequired()})
	}
	if !knownOutcome(p.Outcome) {
		out = append(out, Violation{Field: "outcome", Rule: RuleOutcomeRequired, Message: msgOutcomeRequired(p.Outcome)})
	}

	return out
}

// checkSecrets refuses a record that carries a credential. A memory is read on
// every turn and committed to the repository: a token in it is a token in git.
func (g *RuleGate) checkSecrets(p Proposal) []Violation {
	var out []Violation
	for _, field := range []struct{ name, value string }{
		{"title", p.Title},
		{"claim", p.Claim},
		{"why", p.Why},
		{"impact", p.Impact},
		{"problem", p.Problem},
		{"outcome", p.Outcome},
		{"body", p.Body},
	} {
		if kind := secretKind(field.value); kind != "" {
			out = append(out, Violation{
				Field:   field.name,
				Rule:    RuleSecret,
				Message: msgSecret(field.name, kind),
			})
		}
	}

	return out
}

// secretPatterns are the shapes of a credential. They are deliberately narrow:
// a false positive refuses a record a human would have accepted, and a miss is
// caught by the review.
var secretPatterns = []struct {
	kind    string
	pattern *regexp.Regexp
}{
	{"ключ в присваивании", regexp.MustCompile(`(?i)\b(?:api[_-]?key|secret|token|password|passwd|pwd|credential)\b\s*[:=]\s*\S{6,}`)},
	{"ключ доступа AWS", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"токен GitHub", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`)},
	{"токен Slack", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
	{"блок закрытого ключа", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"ключ сервиса", regexp.MustCompile(`\bsk-[A-Za-z0-9]{20,}\b`)},
}

// secretKind names the shape of a credential without naming the credential: the
// refusal travels into the session file, and a refusal that carries the secret
// would write the very thing the rule exists to keep out.
func secretKind(text string) string {
	for _, secret := range secretPatterns {
		if secret.pattern.MatchString(text) {
			return secret.kind
		}
	}

	return ""
}

// checkLanguage refuses a record written in another language. The memory is
// read by the next agent of this project, and a record it does not read is a
// record that was not written.
// A title is a short label; technical Latin terms do not make it prose.
func (g *RuleGate) checkLanguage(p Proposal) []Violation {
	share := g.cfg.MinCyrillicShare
	if share <= 0 {
		return nil
	}

	var out []Violation
	for _, field := range []struct{ name, value string }{
		{"claim", p.Claim},
		{"why", p.Why},
		{"impact", p.Impact},
	} {
		cyrillic, latin := letterShare(field.value)
		if cyrillic+latin == 0 {
			// A field of identifiers and paths only carries no language to check.
			continue
		}
		if float64(cyrillic)/float64(cyrillic+latin) < share {
			out = append(out, Violation{
				Field:   field.name,
				Rule:    RuleLanguage,
				Message: msgLanguage(field.name, share),
			})
		}
	}

	return out
}

// checkCJK refuses a record with accidental CJK in its prose. A Russian note
// with a stray CJK run is unreadable to the next search, and code spans are
// exempt because an identifier can name anything.
func (g *RuleGate) checkCJK(p Proposal) []Violation {
	var out []Violation
	for _, field := range []struct{ name, value string }{
		{"claim", p.Claim},
		{"why", p.Why},
		{"impact", p.Impact},
	} {
		if hasCJKOutsideCode(field.value) {
			out = append(out, Violation{
				Field:   field.name,
				Rule:    RuleCJK,
				Message: msgCJK(field.name),
			})
		}
	}

	return out
}

// entryIDPattern is the shape of a session entry id: the clock and the random
// suffix newID writes. A session_ref naming anything else is not an entry.
var entryIDPattern = regexp.MustCompile(`^[0-9]+-[0-9a-f]+$`)

// checkSessionRef refuses a session_ref that is not
// "<database>.db#<session id>#<entry id>" or the legacy
// "<session file>.db#<entry id>". Existence is checked by the caller that
// knows the session database; the Gate only guards the shape, so a hand-written
// record is refused the same way.
func (g *RuleGate) checkSessionRef(p Proposal) []Violation {
	ref := strings.TrimSpace(p.SessionRef)
	if ref == "" {
		return nil
	}
	if !validSessionRef(ref) {
		return []Violation{{
			Field:   "session_ref",
			Rule:    RuleSessionRef,
			Message: msgSessionRef(ref),
		}}
	}
	return nil
}

func validSessionRef(ref string) bool {
	parts := strings.Split(ref, "#")
	if len(parts) != 2 && len(parts) != 3 {
		return false
	}
	file := parts[0]
	if file == "" || strings.ContainsAny(file, `/\`) || !strings.HasSuffix(file, ".db") {
		return false
	}
	if len(parts) == 3 {
		sessionID := parts[1]
		if sessionID == "" || strings.ContainsAny(sessionID, `/\#`) {
			return false
		}
	}

	return entryIDPattern.MatchString(parts[len(parts)-1])
}

// resolveSource joins a repository-relative path onto the project root and
// refuses the paths that leave it: a record is a claim about a file of the
// project, never about a file of the machine.
func resolveSource(root, path string) (string, error) {
	if filepath.IsAbs(path) {
		return "", fmt.Errorf("memory: источник %q не относителен корню проекта", path)
	}

	cleaned := filepath.Clean(path)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("memory: источник %q выходит за пределы проекта", path)
	}

	return filepath.Join(root, cleaned), nil
}

// Hashes implements Gate. A source whose file is gone keeps the path and loses
// the hash: the record is still about that path, and the stale check is what
// says the file is gone.
func (g *RuleGate) Hashes(p Proposal) Proposal {
	if len(p.Sources) == 0 {
		return p
	}

	kind, blobs, err := g.base.snapshot(context.Background())
	if err != nil {
		// The record keeps the comparison of the working copy: a baseline
		// that could not be read is not a clean result.
		kind, blobs = "", nil
	}

	text := p.witnessText()
	out := p
	out.Sources = make([]Source, 0, len(p.Sources))
	for _, source := range p.Sources {
		hashed := source
		if path, err := resolveSource(g.root, source.Path); err == nil {
			// The blob is the content the record stands on: what the tree of
			// HEAD carries, never the uncommitted scratch of the working copy.
			// A source the tree does not carry yet falls back to its content.
			hashed.Blob = ""
			if kind == BaselineCommit {
				hashed.Blob = blobs[source.Path]
			}
			if hashed.Blob == "" {
				hashed.Blob = HashObject(context.Background(), g.root, path)
			}
			if content, err := os.ReadFile(path); err == nil {
				hashed.Hash = hashOf(content)
				hashed.Witness = witnesses(text, content)
			}
		}
		out.Sources = append(out.Sources, hashed)
	}

	return out
}

// letterShare counts the Cyrillic and the Latin letters of a text outside code
// spans. A code span is an identifier or a command, and its language is not the
// language of the record.
func letterShare(text string) (cyrillic, latin int) {
	for _, span := range codeSpans(text) {
		for _, r := range span {
			switch {
			case unicode.Is(unicode.Cyrillic, r):
				cyrillic++
			case unicode.Is(unicode.Latin, r):
				latin++
			}
		}
	}

	return cyrillic, latin
}

// hasCJKOutsideCode reports whether a text carries CJK letters or punctuation
// outside `...` spans, where identifiers and paths may use any script.
func hasCJKOutsideCode(text string) bool {
	for _, span := range codeSpans(text) {
		for _, r := range span {
			if isCJK(r) {
				return true
			}
		}
	}

	return false
}

// isCJK reports whether a rune belongs to one of the CJK scripts or to their
// ideographic and fullwidth punctuation.
func isCJK(r rune) bool {
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
		return true
	}

	return r >= 0x3001 && r <= 0x303F || r >= 0xFF01 && r <= 0xFF60
}

// codeSpans returns the text outside every `...` span.
func codeSpans(text string) []string {
	var out []string
	rest := text
	for {
		start := strings.IndexByte(rest, '`')
		if start < 0 {
			out = append(out, rest)

			return out
		}
		out = append(out, rest[:start])

		rest = rest[start+1:]
		end := strings.IndexByte(rest, '`')
		if end < 0 {
			// An unterminated span is the rest of the text: a lone backtick is
			// punctuation, not a code span.
			out = append(out, rest)

			return out
		}
		rest = rest[end+1:]
	}
}

// spanContents returns the code spans of a text: the identifiers a record
// names by name, as opposed to the plain text around them.
func spanContents(text string) []string {
	var out []string
	rest := text
	for {
		start := strings.IndexByte(rest, '`')
		if start < 0 {
			return out
		}
		rest = rest[start+1:]
		end := strings.IndexByte(rest, '`')
		if end < 0 {
			// An unterminated span is punctuation, not code.
			return out
		}
		out = append(out, rest[:end])
		rest = rest[end+1:]
	}
}

// The bounds of a witness: a name too short to be an identifier says nothing,
// and a source that names hundreds of them would carry a list nobody reads.
const (
	witnessMinLen       = 4
	witnessMaxPerSource = 8
)

// witnesses returns the identifiers of the record text that live in the
// content of one source: the names whose disappearance says the record no
// longer describes the code. Deterministic: sorted, deduplicated, capped.
func witnesses(text string, content []byte) []string {
	seen := map[string]bool{}
	for _, span := range spanContents(text) {
		for _, token := range strings.FieldsFunc(span, func(r rune) bool {
			return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}) {
			if len(token) < witnessMinLen || !strings.ContainsFunc(token, unicode.IsLetter) {
				continue
			}
			if !bytes.Contains(content, []byte(token)) {
				continue
			}
			seen[token] = true
		}
	}

	out := slices.Sorted(maps.Keys(seen))
	if len(out) > witnessMaxPerSource {
		out = out[:witnessMaxPerSource]
	}

	return out
}

// hashOf is the content hash a source carries: the hash HashFile returns for
// the file that holds the content.
func hashOf(content []byte) string {
	digest := sha256.Sum256(content)

	return hex.EncodeToString(digest[:])
}

// knownOutcome reports an outcome an attempt may carry.
func knownOutcome(value string) bool {
	switch strings.TrimSpace(value) {
	case OutcomeWorked, OutcomeFailed, OutcomePartial:
		return true
	}

	return false
}

// HashFile returns the hash of the content of one file, the hash a source of a
// record carries. It is what makes a record detectably stale.
func HashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("memory: opening %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()

	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", fmt.Errorf("memory: hashing %s: %w", path, err)
	}

	return hex.EncodeToString(digest.Sum(nil)), nil
}
