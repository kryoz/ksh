package blackhole

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// BM25+ parameters, the values the reference extension ranks with: a matched
// rare term is worth much, a matched common term a little, and a long entry is
// charged for its length.
const (
	bm25K     = 1.2
	bm25B     = 0.75
	bm25Delta = 0.5
	// relativeFloor drops a hit that scores under a fifth of the best one, so a
	// page of results carries the matches that answer the query.
	relativeFloor = 0.2
)

// regexOps are the characters that say a query is a pattern. A bare dot is left
// out on purpose: file names and versions are prose, not patterns.
const regexOps = `*+?^$()[]{}|\`

// hit is one search result with the line that matched.
type hit struct {
	Entry   Entry
	Snippet string
	Score   float64
	// Session is the file name of the session a hit came from, set only by a
	// cross-session search; empty for a search of the current session.
	Session string
}

// docText is the searchable text of one entry: the message, and what its tool
// calls were about. modeFile narrows the corpus to the content a write stored,
// which is the file content the session put on disk.
func docText(entry Entry, mode string) string {
	if mode == ModeFile {
		var parts []string
		for _, call := range entry.Calls {
			if call.Name == "write" {
				if content := argString(call.Args, "content"); content != "" {
					parts = append(parts, content)
				}
			}
		}

		return strings.Join(parts, "\n")
	}

	parts := make([]string, 0, len(entry.Calls)+2)
	parts = append(parts, entry.Name, entry.Text)
	for _, call := range entry.Calls {
		parts = append(parts, call.Name)
		for _, key := range argKeys {
			if value := argString(call.Args, key); value != "" {
				parts = append(parts, value)
			}
		}
	}

	return strings.Join(parts, "\n")
}

// tokenize splits text into lowercase word terms. Words are runs of letters,
// digits and underscores, so a path and an identifier survive as one term.
func tokenize(text string) []string {
	var terms []string
	start := -1
	runes := []rune(text)
	for i, r := range runes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			if start < 0 {
				start = i
			}

			continue
		}
		if start >= 0 {
			terms = append(terms, strings.ToLower(string(runes[start:i])))
			start = -1
		}
	}
	if start >= 0 {
		terms = append(terms, strings.ToLower(string(runes[start:])))
	}

	return terms
}

// looksRegex reports a query that carries pattern syntax.
func looksRegex(query string) bool {
	return strings.ContainsAny(query, regexOps)
}

// searchEntries ranks the entries of a history against a query. A query with
// pattern syntax is matched as a regular expression; anything else is ranked by
// BM25+ over the corpus.
func searchEntries(entries []Entry, query, mode string) []hit {
	if query == "" {
		return nil
	}
	docs := make([]string, len(entries))
	for i, entry := range entries {
		docs[i] = docText(entry, mode)
	}

	if looksRegex(query) {
		return regexHits(entries, docs, query)
	}

	return bm25Hits(entries, docs, query)
}

// regexHits scores an entry by how many times the pattern matches it, newest
// first among equals.
func regexHits(entries []Entry, docs []string, query string) []hit {
	pattern := compileRegex(query)
	if pattern == nil {
		return nil
	}

	hits := make([]hit, 0, len(entries))
	for i, entry := range entries {
		matches := pattern.FindAllStringIndex(docs[i], -1)
		if len(matches) == 0 {
			continue
		}
		hits = append(hits, hit{
			Entry:   entry,
			Snippet: snippet(docs[i], pattern),
			Score:   float64(len(matches)),
		})
	}
	sortHits(hits)

	return hits
}

// compileRegex builds the case-insensitive matcher of a query, falling back to
// a literal pattern when the query is not valid regular expression syntax.
func compileRegex(query string) *regexp.Regexp {
	pattern, err := regexp.Compile(`(?i)` + query)
	if err != nil {
		pattern, err = regexp.Compile(`(?i)` + regexp.QuoteMeta(query))
		if err != nil {
			return nil
		}
	}

	return pattern
}

// bm25Hits ranks the corpus by BM25+ over the query terms and drops the hits
// whose score is noise next to the best one.
func bm25Hits(entries []Entry, docs []string, query string) []hit {
	terms := uniqueTerms(tokenize(query))
	if len(terms) == 0 {
		return nil
	}

	var totalLen float64
	docTerms := make([][]string, len(docs))
	for i, doc := range docs {
		docTerms[i] = tokenize(doc)
		totalLen += float64(len(docTerms[i]))
	}
	avgLen := totalLen / math.Max(float64(len(docs)), 1)

	df := make(map[string]int, len(terms))
	for _, term := range terms {
		for i := range docs {
			if countTerm(docTerms[i], term) > 0 {
				df[term]++
			}
		}
	}

	hits := make([]hit, 0, len(entries))
	for i, entry := range entries {
		score := bm25Score(docTerms[i], terms, df, len(docs), avgLen)
		if score <= 0 {
			continue
		}
		hits = append(hits, hit{Entry: entry, Snippet: snippet(docs[i], termPattern(terms)), Score: score})
	}
	sortHits(hits)
	if len(hits) > 0 {
		floor := hits[0].Score * relativeFloor
		kept := hits[:0]
		for _, item := range hits {
			if item.Score >= floor {
				kept = append(kept, item)
			}
		}
		hits = kept
	}

	return hits
}

// bm25Score is the BM25+ score of one document: inverse document frequency times
// a saturating term frequency, with a floor that keeps a single match worth
// something in a long document.
func bm25Score(terms []string, query []string, df map[string]int, n int, avgLen float64) float64 {
	if len(terms) == 0 {
		return 0
	}
	score := 0.0
	for _, term := range query {
		tf := countTerm(terms, term)
		if tf == 0 {
			continue
		}
		docFreq := df[term]
		idf := math.Log((float64(n)-float64(docFreq)+0.5)/(float64(docFreq)+0.5) + 1)
		normalized := (float64(tf) * (bm25K + 1)) /
			(float64(tf) + bm25K*(1-bm25B+bm25B*float64(len(terms))/math.Max(avgLen, 1)))
		score += idf * (normalized + bm25Delta)
	}

	return score
}

func countTerm(terms []string, want string) int {
	n := 0
	for _, term := range terms {
		if term == want {
			n++
		}
	}

	return n
}

func uniqueTerms(terms []string) []string {
	seen := make(map[string]bool, len(terms))
	out := make([]string, 0, len(terms))
	for _, term := range terms {
		if len(term) < 2 || seen[term] {
			continue
		}
		seen[term] = true
		out = append(out, term)
	}

	return out
}

// termPattern matches any query term, case-insensitively.
func termPattern(terms []string) *regexp.Regexp {
	quoted := make([]string, 0, len(terms))
	for _, term := range terms {
		quoted = append(quoted, regexp.QuoteMeta(term))
	}

	pattern, err := regexp.Compile(`(?i)` + strings.Join(quoted, "|"))
	if err != nil {
		return nil
	}

	return pattern
}

// snippet is the first line of a document the pattern touches, clipped to one
// line a client can show.
func snippet(doc string, pattern *regexp.Regexp) string {
	for _, line := range strings.Split(doc, "\n") {
		if pattern == nil || pattern.MatchString(line) {
			return clipLine(line, goalClip)
		}
	}

	return ""
}

func sortHits(hits []hit) {
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}

		return hits[i].Entry.Index > hits[j].Entry.Index
	})
}
