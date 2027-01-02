package meili

import (
	"strings"
	"unicode"
)

// Fold is what text goes through on its way into an index, and a query on its
// way to one.
//
// Apostrophes go first. The same Uzbek name is written O'zbek, O‘zbek and
// Oʻzbek, and only the last of those is right, but to the engine two of them
// are a word break and the right one is a letter: measured on v1.11, the
// correct spelling found nothing.
//
// Then everything that is not part of a word. In a query a quote and a leading
// minus are operators, and somebody looking for a song did not mean one.
func Fold(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune("'`´ʻʼʹ‘’‛′", r):
			return -1
		case unicode.IsLetter(r), unicode.IsMark(r), unicode.IsNumber(r):
			return r
		default:
			return ' '
		}
	}, s)), " ")
}
