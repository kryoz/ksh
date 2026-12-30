// Package analyze turns a memory text into the terms the search index stores
// and the terms a query is matched with. Indexing and querying share one
// pipeline: a divergence between the two breaks the search silently, because
// the index simply never contains the term the query asks for.
package analyze

import (
	"strings"
	"unicode"

	"github.com/kljensen/snowball"
)

// Version names the pipeline. The index stores it next to its rows, and a
// change of it means every stored term was produced by a different function,
// so the index is rebuilt instead of searched.
const Version = "1"

// language is the Snowball language of the Cyrillic words.
const language = "russian"

// maxQueryTerms is the ceiling of one MATCH expression. Terms are kept in
// first-seen order, which is the order the query wrote them in.
const maxQueryTerms = 32

// separators join the parts of a compound identifier. They stay inside a raw
// token, so `get_user_id` is one word that is indexed whole and in parts.
const separators = "_-.\\/:"

// Tokens returns the index terms of one text, in first-seen order and without
// repeats. Cyrillic words are stemmed, Latin ones are not: an identifier, a
// path or a package name has no cases to fold away, and stemming it would
// only break the match.
func Tokens(text string) []string {
	var out []string
	seen := make(map[string]bool)

	add := func(term string) {
		term = strings.TrimSpace(term)
		if term == "" || seen[term] {
			return
		}
		seen[term] = true
		out = append(out, term)
	}

	for _, raw := range rawTokens(text) {
		// The whole identifier first: a query that types it verbatim should
		// rank it above a document that only shares one of its parts.
		add(fold(raw))

		for _, part := range parts(raw) {
			add(term(part))
		}
	}

	return out
}

// Query returns the FTS5 MATCH expression of one query. Every term becomes a
// prefix term and the terms are joined with OR: a memory is written in prose,
// and a query that has to contain every word of it finds nothing.
func Query(text string) string {
	terms := Tokens(text)
	if len(terms) == 0 {
		return ""
	}
	// A query is built from one prompt, and a prompt can be a whole document.
	// Past this many terms the OR grows faster than the ranking improves, and a
	// read of the memory has a budget of its own.
	if len(terms) > maxQueryTerms {
		terms = terms[:maxQueryTerms]
	}
	parts := make([]string, 0, len(terms))
	for _, term := range terms {
		parts = append(parts, quote(term)+"*")
	}

	return strings.Join(parts, " OR ")
}

// Fold lowercases a text and folds ё to е, the two things every term of the
// pipeline goes through before anything else.
func Fold(text string) string {
	return fold(text)
}

// fold is Fold without the export noise of the call sites inside the package.
func fold(text string) string {
	return strings.Map(func(r rune) rune {
		if r == 'ё' || r == 'Ё' {
			return 'е'
		}

		return unicode.ToLower(r)
	}, text)
}

// rawTokens splits a text into words: runs of letters and digits, with the
// separator runes kept between two of them so a compound stays one word. The
// case survives here: camelParts reads it, and folding happens per term.
func rawTokens(text string) []string {
	runes := []rune(text)

	var out []string
	var current []rune

	flush := func() {
		if len(current) > 0 {
			out = append(out, string(current))
			current = nil
		}
	}

	for index, r := range runes {
		switch {
		case isWordRune(r):
			current = append(current, r)
		case isSeparator(r) && len(current) > 0 && index+1 < len(runes) && isWordRune(runes[index+1]):
			// A separator inside a word: keep it, the word continues.
			current = append(current, r)
		default:
			flush()
		}
	}
	flush()

	return out
}

// parts splits one raw token into the words it is built of: first by the
// separator runes, then by the case boundaries of a camelCase identifier.
func parts(raw string) []string {
	var out []string

	for _, segment := range strings.FieldsFunc(raw, func(r rune) bool {
		return isSeparator(r)
	}) {
		out = append(out, camelParts(segment)...)
	}

	return out
}

// camelParts splits an identifier on its case boundaries, so `getUserByID`
// yields get, user, by, id. The case is read before folding, which is why the
// pipeline folds a raw token and not a sentence.
func camelParts(segment string) []string {
	runes := []rune(segment)

	var out []string
	var current []rune

	flush := func() {
		if len(current) > 0 {
			out = append(out, string(current))
			current = nil
		}
	}

	for index, r := range runes {
		if len(current) > 0 && startsNewWord(runes, index, r) {
			flush()
		}
		current = append(current, r)
	}
	flush()

	return out
}

// startsNewWord reports the case boundary at index. A boundary is an upper
// rune: one that follows a lower rune starts a new word, and one that follows
// an upper rune and is itself followed by a lower one is the last letter of an
// acronym meeting the word after it, so HTTPServer is HTTP and Server.
func startsNewWord(runes []rune, index int, r rune) bool {
	if !unicode.IsUpper(r) {
		return false
	}
	if unicode.IsLower(runes[index-1]) {
		return true
	}

	return index+1 < len(runes) && unicode.IsLower(runes[index+1])
}

// term is one index term: a Cyrillic word loses its case and its ending, a
// Latin one only its case.
func term(part string) string {
	folded := fold(part)
	if !hasCyrillic(folded) {
		return folded
	}
	stemmed, err := snowball.Stem(folded, language, false)
	if err != nil || stemmed == "" {
		// The stemmer refuses what is not a word. Keeping the folded form is
		// the safe half: the term is still searchable, only not by its stem.
		return folded
	}

	return stemmed
}

// hasCyrillic reports a letter from the Cyrillic block. A word that mixes
// scripts is stemmed as Russian: the stemmer ignores what it does not know.
func hasCyrillic(text string) bool {
	for _, r := range text {
		if r >= 0x0400 && r <= 0x04FF {
			return true
		}
	}

	return false
}

// isWordRune reports a rune that belongs to a word.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// isSeparator reports a rune that joins two words into one identifier.
func isSeparator(r rune) bool {
	return strings.ContainsRune(separators, r)
}

// quote escapes one term as an FTS5 quoted string, so a term that holds a
// query operator is matched as the word it is.
func quote(term string) string {
	return `"` + strings.ReplaceAll(term, `"`, `""`) + `"`
}
