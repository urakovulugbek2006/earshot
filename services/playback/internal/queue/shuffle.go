package queue

import (
	"math/rand/v2"
	"slices"
)

// shuffle is an order to play tracks in, as indexes into artists, which says
// whose each track is. If first is one of them, it stays first.
//
// Not Fisher-Yates, which is right and sounds wrong: it puts three by the same
// artist in a row as often as chance does, and people hear that as broken. So
// each artist's tracks are spread over the whole length, in a random order and
// from a random start, and the gaps between them wobble so that two artists do
// not simply take turns. Somebody with a single track lands anywhere, which
// makes a queue of all different artists a plain fair shuffle.
func shuffle(artists []string, first int) []int {
	by := map[string][]int{}
	for i, a := range artists {
		if i != first {
			by[a] = append(by[a], i)
		}
	}
	at := make([]float64, len(artists))
	rest := make([]int, 0, len(artists))
	for _, theirs := range by {
		rand.Shuffle(len(theirs), func(i, j int) { theirs[i], theirs[j] = theirs[j], theirs[i] })
		start := rand.Float64()
		for i, track := range theirs {
			wobble := 0.0
			if len(theirs) > 1 {
				wobble = (rand.Float64() - 0.5) / 2
			}
			at[track] = (start + float64(i) + wobble) / float64(len(theirs))
		}
		rest = append(rest, theirs...)
	}
	slices.SortFunc(rest, func(a, b int) int {
		if at[a] < at[b] {
			return -1
		}
		return 1
	})
	order := make([]int, 0, len(artists))
	if first >= 0 && first < len(artists) {
		order = append(order, first)
	}
	return apart(artists, order, rest)
}

// apart appends rest to order, keeping to its order except where that would put
// two by the same artist next to each other.
func apart(artists []string, order, rest []int) []int {
	left := map[string]int{}
	for _, i := range rest {
		left[artists[i]]++
	}
	isLast := func(a string) bool { return len(order) > 0 && artists[order[len(order)-1]] == a }
	for a, theirs := range left {
		others := len(rest) - theirs
		if gaps := theirs - 1; gaps > others || (isLast(a) && gaps == others) {
			// Too many of theirs to keep apart whatever is done. Spread evenly
			// is then better than apart for a while and one long run at the end.
			return append(order, rest...)
		}
	}
	for len(rest) > 0 {
		next := slices.IndexFunc(rest, func(i int) bool { return !isLast(artists[i]) })
		for i, track := range rest {
			// Somebody with more than half of what is left has to be next, or
			// there will not be enough of the others to go between theirs.
			if left[artists[track]]*2 > len(rest) {
				next = i
				break
			}
		}
		track := rest[next]
		left[artists[track]]--
		order, rest = append(order, track), slices.Delete(rest, next, next+1)
	}
	return order
}
