package domain

import (
	"strings"
	"unicode/utf8"
)

// maxSearchQueryBytes bounds the q parameter on list routes.
const maxSearchQueryBytes = 1024

// searchWords validates a q parameter and splits it into lowercase words.
// A list matches an item only when every word is a substring of the item's
// search text. Matching runs in Go so that Postgres and SQLite give the
// same Unicode lowercase behavior.
func searchWords(q string) ([]string, error) {
	if len(q) > maxSearchQueryBytes || !utf8.ValidString(q) {
		return nil, Validation("q must be valid UTF-8 of at most %d bytes", maxSearchQueryBytes)
	}
	return strings.Fields(strings.ToLower(q)), nil
}

// matchSearch reports whether every word occurs in one of the fields.
func matchSearch(words []string, fields ...string) bool {
	if len(words) == 0 {
		return true
	}
	text := strings.ToLower(strings.Join(fields, "\n"))
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

// labelSearchFields renders labels as "key" and "key:value" so a search for
// either form matches.
func labelSearchFields(labels map[string]string) []string {
	out := make([]string, 0, len(labels))
	for k, v := range labels {
		out = append(out, k+":"+v)
	}
	return out
}
