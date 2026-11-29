package tools

import "strings"

// similarEnough is how alike two texts must be to be offered as what the model may have meant.
const similarEnough = 0.6

// similarity is the share of neighbouring character pairs that two texts have in common (the Sørensen-Dice
// coefficient), from 0 to 1, ignoring case. It takes time in proportion to their lengths, so comparing a line with
// every line of a large file stays fast.
func similarity(a, b string) float64 {
	x, y := []rune(strings.ToLower(a)), []rune(strings.ToLower(b))
	if string(x) == string(y) {
		return 1
	}
	if len(x) < 2 || len(y) < 2 {
		return 0
	}
	pairs := make(map[[2]rune]int, len(x))
	for i := range len(x) - 1 {
		pairs[[2]rune{x[i], x[i+1]}]++
	}
	shared := 0
	for i := range len(y) - 1 {
		if p := [2]rune{y[i], y[i+1]}; pairs[p] > 0 {
			pairs[p]--
			shared++
		}
	}
	return float64(2*shared) / float64(len(x)+len(y)-2)
}
