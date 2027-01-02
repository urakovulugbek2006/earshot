package meili

import "testing"

func TestFold(t *testing.T) {
	for in, want := range map[string]string{
		"Oʻzbegim":           "Ozbegim",
		"O‘zbegim":           "Ozbegim",
		"O'zbegim":           "Ozbegim",
		`"exactly this"`:     "exactly this",
		"love -you":          "love you",
		"AC/DC":              "AC DC",
		"  Назира   Ёлка ":   "Назира Ёлка",
		"हिन्दी 2":           "हिन्दी 2",
		"\x00?!":             "",
		"Beyonce\u0301 — №1": "Beyonce\u0301 1",
	} {
		if got := Fold(in); got != want {
			t.Errorf("Fold(%q) = %q, want %q", in, got, want)
		}
	}
}
