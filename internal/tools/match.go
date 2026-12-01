package tools

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// The matching behind edit_file: text in, text out.
//
// A replacement is made where the old text is found exactly. When it is not found, whole lines are compared again
// without the differences a model gets wrong when it copies text: trailing white space, typographic quotes, and
// Unicode dashes and spaces. The first and last lines of the edit that the model left unchanged are then taken from
// the file as they are, so that a curly quote in an untouched line is not rewritten.

const (
	maxListedMatches = 10  // line numbers named when a text is found too often
	hintLines        = 5   // lines of the file shown when nothing matches
	hintWidth        = 200 // bytes of each of them
)

// editText replaces old with new in the text of a file and says how many places changed. A text with CRLF line
// endings is edited as LF and given CRLF again; one that mixes the two gets the one it has most of. path names the
// file in errors, which tell the model how to correct the call.
func editText(text, old, new string, all bool, path string) (string, int, error) {
	switch {
	case old == "":
		return "", 0, errors.New("old_text must not be empty; to create a file, use write_file")
	case old == new:
		return "", 0, errors.New("no change: old_text and new_text are the same. Put the text as it should read in new_text; " +
			"if the file already reads that way, this edit is done")
	}
	crlf := strings.Count(text, "\r\n")*2 > strings.Count(text, "\n")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	old = strings.ReplaceAll(old, "\r\n", "\n")
	new = strings.ReplaceAll(new, "\r\n", "\n")

	var result string
	var count int
	// Two places that overlap are still two places the model might have meant.
	if found := find(text, old, !all); len(found) > 0 {
		if len(found) > 1 && !all {
			return "", 0, ambiguous(lineNumbers(text, found), len(found))
		}
		result, count = strings.ReplaceAll(text, old, new), len(found)
	} else {
		var err error
		if result, count, err = editLines(text, old, new, all, path); err != nil {
			return "", 0, err
		}
	}

	if result == text {
		return "", 0, fmt.Errorf("no change: the edit leaves %s as it was", path)
	}
	if crlf {
		result = strings.ReplaceAll(result, "\n", "\r\n")
	}
	return result, count, nil
}

// find returns where old starts in text: every place with overlapping, to tell whether there is only one, and else
// the places that can all be replaced.
func find(text, old string, overlapping bool) []int {
	step := len(old)
	if overlapping {
		step = 1
	}
	var found []int
	for from := 0; from <= len(text); {
		i := strings.Index(text[from:], old)
		if i < 0 {
			break
		}
		found = append(found, from+i)
		from += i + step
	}
	return found
}

// lineNumbers are the lines on which the first maxListedMatches of the places start. It reads the text once: counting
// from the start for each of tens of thousands of places took seconds.
func lineNumbers(text string, places []int) []int {
	var numbers []int
	line, counted := 1, 0
	for _, at := range places[:min(len(places), maxListedMatches)] {
		line, counted = line+strings.Count(text[counted:at], "\n"), at
		numbers = append(numbers, line)
	}
	return numbers
}

// editLines is the second try: whole lines, compared in their plain form.
func editLines(text, old, new string, all bool, path string) (string, int, error) {
	lines := strings.Split(text, "\n")
	trimmed := strings.TrimRight(old, "\n")
	oldLines := strings.Split(trimmed, "\n")

	var starts []int
	// Blank text matches only exactly: in plain form it would equal any blank line.
	if strings.TrimSpace(old) != "" {
		for i := 0; i+len(oldLines) <= len(lines); {
			if !samePlain(lines[i:i+len(oldLines)], oldLines) {
				i++
				continue
			}
			starts = append(starts, i)
			if all {
				i += len(oldLines)
			} else {
				i++
			}
		}
	}
	switch {
	case len(starts) == 0:
		return "", 0, notMatched(lines, old, path)
	case len(starts) > 1 && !all:
		numbers := make([]int, min(len(starts), maxListedMatches))
		for i := range numbers {
			numbers[i] = starts[i] + 1
		}
		return "", 0, ambiguous(numbers, len(starts))
	}

	// The newlines old ends with are not compared, so as many are taken off new: the file keeps its own, and any new
	// has beyond those are blank lines it adds.
	shared := min(len(old)-len(trimmed), len(new)-len(strings.TrimRight(new, "\n")))
	var newLines []string // none deletes the matched lines
	if new != "" {
		newLines = strings.Split(new[:len(new)-shared], "\n")
	}
	// From the last, so that the earlier numbers stay right.
	for i := len(starts) - 1; i >= 0; i-- {
		start, end := starts[i], starts[i]+len(oldLines)
		replacement := keepLines(oldLines, newLines, lines[start:end])
		lines = append(lines[:start], append(replacement, lines[end:]...)...)
	}
	return strings.Join(lines, "\n"), len(starts), nil
}

// plainRune maps a character that looks like one on a keyboard to it.
func plainRune(r rune) rune {
	switch {
	case r >= 0x2018 && r <= 0x201B: // single quotation marks
		return '\''
	case r >= 0x201C && r <= 0x201F: // double quotation marks
		return '"'
	case r >= 0x2010 && r <= 0x2015, r == 0x2212: // dashes and the minus sign
		return '-'
	case r == 0x00A0, r >= 0x2000 && r <= 0x200A, r == 0x202F, r == 0x205F, r == 0x3000: // spaces
		return ' '
	}
	return r
}

// plain is a line as the second try compares it.
func plain(line string) string {
	return strings.Map(plainRune, strings.TrimRightFunc(line, unicode.IsSpace))
}

func samePlain(a, b []string) bool {
	for i := range b {
		if plain(a[i]) != plain(b[i]) {
			return false
		}
	}
	return true
}

// keepLines is what replaces matched: the new lines, except that the unchanged first and last ones are the file's.
func keepLines(old, new, matched []string) []string {
	shared := min(len(old), len(new))
	head := 0
	for head < shared && old[head] == new[head] {
		head++
	}
	tail := 0
	for tail < shared-head && old[len(old)-1-tail] == new[len(new)-1-tail] {
		tail++
	}
	out := append([]string(nil), matched[:head]...)
	out = append(out, new[head:len(new)-tail]...)
	return append(out, matched[len(matched)-tail:]...)
}

// numberPrefix is what read_file puts before each line, at the start of a text copied from its result.
var numberPrefix = regexp.MustCompile(`^\n*(\d+\| )`)

// notMatched is the error for a text that is not in the file. It gives the model what it needs to correct the call.
func notMatched(lines []string, old, path string) error {
	if m := numberPrefix.FindStringSubmatch(old); m != nil {
		return fmt.Errorf("could not find old_text in %s: old_text starts with the line number prefix that read_file adds (%q), which is not part of the file: leave it out of old_text and new_text", path, m[1])
	}
	return fmt.Errorf("could not find old_text in %s. It must match the file's text, including indentation.%s", path, closest(lines, old))
}

// closest shows the lines of the file that look like the start of old, with their numbers, and where the two first
// differ, quoted so that a tab can be told from spaces. It returns nothing if no line is alike.
func closest(lines []string, old string) string {
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1] // what follows the final newline is not a line
	}
	oldLines := strings.Split(strings.TrimRight(old, "\n"), "\n")
	first := 0 // the first line of old that says something
	for first < len(oldLines)-1 && strings.TrimSpace(oldLines[first]) == "" {
		first++
	}
	want := strings.TrimSpace(oldLines[first])
	best, bestScore := -1, 0.0
	for i, line := range lines {
		if score := similarity(strings.TrimSpace(line), want); score >= similarEnough && score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("\n\nThe closest lines in the file:")
	for i := best; i < min(best+hintLines, len(lines)); i++ {
		fmt.Fprintf(&out, "\n%d: %s", i+1, hint(lines[i]))
	}
	for i, line := range oldLines {
		switch at := best - first + i; {
		case at < 0:
		case at >= len(lines):
			fmt.Fprintf(&out, "\n\nThe file ends at line %d, before old_text does.", len(lines))
			return out.String()
		case plain(lines[at]) != plain(line):
			fmt.Fprintf(&out, "\n\nThey first differ in line %d of old_text and line %d of the file:\n  old_text: %q\n  file:     %q", i+1, at+1, hint(line), hint(lines[at]))
			return out.String()
		}
	}
	return out.String()
}

// hint is a line cut to what an error shows of it.
func hint(line string) string {
	return strings.ToValidUTF8(line[:min(len(line), hintWidth)], "")
}

// ambiguous is the error for a text found in more than one place. lines are those of the first of them, total how many
// there are.
func ambiguous(lines []int, total int) error {
	var listed []string
	for _, n := range lines {
		listed = append(listed, strconv.Itoa(n))
	}
	if total > len(lines) {
		listed = append(listed, "...")
	}
	return fmt.Errorf("old_text matches %d places (lines %s). Add surrounding lines to old_text so that it matches once. If the user wants every one changed, set replace_all to true; if it is unclear which one they mean, ask them. Nothing was changed", total, strings.Join(listed, ", "))
}
