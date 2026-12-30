package search

import (
	"slices"
	"testing"
)

// The database answers in an order of its own, and leaves out what is gone.
func TestWhatIsShownKeepsTheOrderItWasFoundIn(t *testing.T) {
	got := ranked([]string{"c", "gone", "a", "b"}, []string{"a", "b", "c"}, func(s string) string { return s })
	if !slices.Equal(got, []string{"c", "a", "b"}) {
		t.Fatalf("%v", got)
	}
}
