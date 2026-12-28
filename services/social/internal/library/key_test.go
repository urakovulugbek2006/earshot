package library

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func between(t *testing.T, a, b string) string {
	t.Helper()
	k := Between(a, b)
	if k <= a || (b != "" && k >= b) || strings.HasSuffix(k, "0") {
		t.Fatalf("Between(%q, %q) = %q", a, b, k)
	}
	return k
}

func TestThereIsAlwaysAKeyBetweenTwoOthers(t *testing.T) {
	for _, c := range [][2]string{
		{"", ""}, {"", "1"}, {"", "01"}, {"1", "2"}, {"1", "11"}, {"1", "101"},
		{"z", ""}, {"zz", ""}, {"1z", "2"}, {"1zz", "2"}, {"a", "b1"}, {"aV", "aa"}, {"Z", "a"},
	} {
		between(t, c[0], c[1])
	}
	// A playlist somebody cannot leave alone.
	keys := []string{Between("", "")}
	for range 5000 {
		i := rand.IntN(len(keys) + 1)
		lo, hi := "", ""
		if i > 0 {
			lo = keys[i-1]
		}
		if i < len(keys) {
			hi = keys[i]
		}
		keys = slices.Insert(keys, i, between(t, lo, hi))
	}
	if !slices.IsSorted(keys) {
		t.Fatal("not in order")
	}
}

func TestAddingToTheEndDoesNotGrowTheKeysMuch(t *testing.T) {
	last := ""
	for range MaxItems {
		last = between(t, last, "")
	}
	if len(last) > 10 {
		t.Fatalf("a full playlist, only ever added to, ends in %q", last)
	}
}

func TestSpreadKeysAreInOrderAndLeaveRoom(t *testing.T) {
	for _, n := range []int{0, 1, 2, 61, 62, 63, MaxItems} {
		keys := Spread(n)
		last := ""
		for _, k := range keys {
			if between(t, last, k); len(k) > 4 || strings.HasSuffix(k, "0") {
				t.Fatalf("%d keys, and one is %q", n, k)
			}
			last = k
		}
	}
}
