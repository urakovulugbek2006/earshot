package queue

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// together is how many tracks follow one by the same artist.
func together(artists []string, order []int) (n int) {
	for i := 1; i < len(order); i++ {
		if artists[order[i]] == artists[order[i-1]] {
			n++
		}
	}
	return n
}

// closeBy is how many have another by the same artist among the three before.
func closeBy(artists []string, order []int) (n int) {
	for i := range order {
		for j := max(0, i-3); j < i; j++ {
			if artists[order[i]] == artists[order[j]] {
				n++
				break
			}
		}
	}
	return n
}

// avoidable is whether it can be done at all: whether the others are enough to
// go in every gap between somebody's tracks.
func avoidable(artists []string, first int) bool {
	count, left := map[string]int{}, len(artists)
	for i, a := range artists {
		if i == first {
			left--
		} else {
			count[a]++
		}
	}
	for a, theirs := range count {
		gaps := theirs - 1
		if first >= 0 && artists[first] == a {
			gaps++
		}
		if left-theirs < gaps {
			return false
		}
	}
	return true
}

func split(s string) []string { return strings.Split(s, "") }

func TestAShuffleKeepsAnArtistsTracksApartWhereItCanBeDone(t *testing.T) {
	for _, artists := range [][]string{
		split("AAAABBBBCCCCDDDD"),
		split("AAAAABCDEF"),
		split("AAAAABBBB"),
		split("AAAB"),
		split("AAAAAAAAB"),
		split("AAAAAA"),
		split("ABCDEFGH"),
		split("A"),
	} {
		for range 2000 {
			for _, first := range []int{-1, 0, len(artists) - 1} {
				order := shuffle(artists, first)
				sorted := slices.Sorted(slices.Values(order))
				for i := range artists {
					if len(sorted) != len(artists) || sorted[i] != i {
						t.Fatalf("%v is not all of %v", order, artists)
					}
				}
				if first >= 0 && order[0] != first {
					t.Fatalf("%d is not first in %v", first, order)
				}
				if got := together(artists, order); got > 0 && avoidable(artists, first) {
					t.Fatalf("%v: %d together in %v", artists, got, order)
				}
			}
		}
	}
}

// Nine of ten by one artist cannot be kept apart, but the tenth can still be
// anywhere and not always be in the same place.
func TestOneOtherAmongManyIsNotAlwaysInTheSamePlace(t *testing.T) {
	artists, seen := split("AAAAAAAAAB"), map[int]int{}
	for range 5000 {
		seen[slices.Index(shuffle(artists, -1), 9)]++
	}
	for at := range artists {
		// 240 or so at either end, and twice that in between.
		if seen[at] < 100 {
			t.Errorf("place %d came up %d times in 5000", at, seen[at])
		}
	}
}

// Kept apart is no good if it is predictable. With nobody to keep apart, or
// nobody to keep them apart from, every track is in every place as often as in
// any other.
func TestAShuffleWithNothingToKeepApartIsFair(t *testing.T) {
	const n, rounds = 8, 40000
	for _, artists := range []string{"ABCDEFGH", "AAAAAAAA"} {
		var seen [n][n]int
		for range rounds {
			for at, track := range shuffle(split(artists), -1) {
				seen[track][at]++
			}
		}
		for track := range seen {
			for at, got := range seen[track] {
				// Six standard deviations.
				if want := rounds / n; got < want-400 || got > want+400 {
					t.Errorf("%s: track %d was in place %d %d times, about %d expected", artists, track, at, got, want)
				}
			}
		}
	}
}

// Twelve artists, twelve tracks each.
func TestSpreadingIsWorthDoing(t *testing.T) {
	var artists []string
	for i := range 144 {
		artists = append(artists, string(rune('a'+i%12)))
	}
	const rounds = 2000
	var fair, fairClose, spread, spreadClose int
	for range rounds {
		f := rand.Perm(len(artists))
		s := shuffle(artists, -1)
		fair, fairClose = fair+together(artists, f), fairClose+closeBy(artists, f)
		spread, spreadClose = spread+together(artists, s), spreadClose+closeBy(artists, s)
	}
	t.Logf("out of 144, a fair shuffle puts %.1f next to one by the same artist and %.1f within three; this one %.1f and %.1f",
		float64(fair)/rounds, float64(fairClose)/rounds, float64(spread)/rounds, float64(spreadClose)/rounds)
	if spread != 0 || spreadClose*4 > fairClose {
		t.Errorf("no better than it was")
	}
}

func BenchmarkShuffleAFullQueue(b *testing.B) {
	artists := make([]string, MaxItems)
	for i := range artists {
		artists[i] = string(rune('a' + i%20))
	}
	for b.Loop() {
		shuffle(artists, 0)
	}
}
