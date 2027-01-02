// Package order keeps lists that people rearrange in the order they left them.
package order

import "strings"

// A sort key is a fraction written in base 62, without the "0.": there is
// always another one between any two, so moving one item writes one row.
//
// The digits are in ASCII order, so comparing keys as bytes compares the
// fractions. No key ends in '0', the way no fraction needs a trailing zero;
// one that did would have nothing between it and the same key without it.
const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// Between is a key after a and before b. Empty means there is nothing on that
// side. a must be less than b.
func Between(a, b string) string {
	if b == "" {
		return above(a)
	}
	// Past its end, a goes on in zeros. b cannot run out first: it is greater
	// and does not end in one.
	n := 0
	for digitAt(a, n) == digitAt(b, n) {
		n++
	}
	lo, hi := digitAt(a, n), digitAt(b, n)
	if mid := (lo + hi) / 2; mid > lo {
		return b[:n] + digits[mid:mid+1]
	}
	rest := ""
	if len(a) > n+1 {
		rest = a[n+1:]
	}
	return b[:n] + digits[lo:lo+1] + above(rest)
}

// above is a key after a with nothing above it. One step rather than half of
// what is left, because adding to the end is what people mostly do: halving
// costs a digit every six items, stepping one every sixty.
func above(a string) string {
	if a == "" {
		return "V"
	}
	for i := range len(a) {
		if d := digitAt(a, i); d < len(digits)-1 {
			return a[:i] + digits[d+1:d+2]
		}
	}
	return a + "1"
}

func digitAt(key string, i int) int {
	if i >= len(key) {
		return 0
	}
	return strings.IndexByte(digits, key[i])
}

// Spread is n keys in order with even room between them.
func Spread(n int) []string {
	width, space := 1, len(digits)
	for space < (n+1)*len(digits) {
		width, space = width+1, space*len(digits)
	}
	step := space / (n + 1)
	out := make([]string, n)
	for i := range out {
		buf := make([]byte, width)
		for v, at := (i+1)*step, width-1; at >= 0; at-- {
			buf[at] = digits[v%len(digits)]
			v /= len(digits)
		}
		out[i] = strings.TrimRight(string(buf), "0")
	}
	return out
}
