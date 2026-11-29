package tools

import (
	"strings"
	"testing"
)

func TestEditText(t *testing.T) {
	tests := []struct {
		name           string
		text, old, new string
		all            bool
		want           string
		count          int
		wantErr        string
	}{
		{name: "exact", text: "a\nb\nc\n", old: "b", new: "B", want: "a\nB\nc\n", count: 1},
		{name: "delete", text: "a\nb\nc\n", old: "b\n", new: "", want: "a\nc\n", count: 1},
		{name: "all", text: "x x x", old: "x", new: "y", all: true, want: "y y y", count: 3},
		{name: "ambiguous", text: "x\ny\nx\n", old: "x", new: "z", wantErr: "matches 2 places (lines 1, 3)"},
		{name: "overlapping matches are ambiguous", text: "aaa", old: "aa", new: "b", wantErr: "matches 2 places"},
		{name: "overlapping with all", text: "aaa", old: "aa", new: "b", all: true, want: "ba", count: 1},
		{name: "many matches", text: strings.Repeat("x\n", 12), old: "x", new: "z", wantErr: "lines 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, ..."},
		{name: "empty old", text: "a", old: "", new: "b", wantErr: "must not be empty"},
		{name: "same", text: "a", old: "a", new: "a", wantErr: "are the same"},
		{name: "not found shows the closest lines", text: "func one() {\n\treturn 1\n}\n", old: "func ona() {", new: "x",
			wantErr: "could not find old_text in f. It must match the file's text, including indentation.\n\nThe closest lines in the file:\n1: func one() {\n2: \treturn 1\n3: }"},
		{name: "not found, nothing close", text: "abc\n", old: "zzzzzz", new: "x", wantErr: "including indentation."},

		{name: "trailing space ignored", text: "a  \nb\t\nc\n", old: "a\nb", new: "A\nB", want: "A\nB\nc\n", count: 1},
		{name: "typographic characters", text: "say “hi” — it’s me\n", old: `say "hi" - it's me`, new: "bye", want: "bye\n", count: 1},
		{name: "indentation is not ignored", text: "\tx := 1\n", old: "    x := 1", new: "y", wantErr: "could not find"},
		{name: "untouched first and last lines come from the file", text: "“top”\nold\nend  \n",
			old: "\"top\"\nold\nend", new: "\"top\"\nnew\nend", want: "“top”\nnew\nend  \n", count: 1},
		{name: "lines added by new_text stay", text: "a \nz\n", old: "a\n", new: "a\nb\n\n", want: "a \nb\n\nz\n", count: 1},
		{name: "normalised delete", text: "a\nb \nc\n", old: "b\n", new: "", want: "a\nc\n", count: 1},
		{name: "newlines after old_text are not compared", text: "a \nq\na\t\n", old: "a\n\n", new: "z", wantErr: "matches 2 places"},
		{name: "normalised twice", text: "k = ‘1’\nq\nk = ‘1’\n", old: "k = '1'", new: "z", wantErr: "matches 2 places (lines 1, 3)"},
		{name: "normalised all", text: "k \nq\nk\t\n", old: "k\n", new: "z\n", all: true, want: "z\nq\nz\n", count: 2},
		{name: "blank text matches only exactly", text: "a\n\nb\n", old: "   ", new: "x", wantErr: "could not find"},
		{name: "an edit that leaves the file as it was", text: "a  \nb\n", old: "a\nb", new: "a  \nb", wantErr: "leaves f as it was"},

		{name: "CRLF kept", text: "a\r\nb\r\n", old: "a\nb", new: "a\nc", want: "a\r\nc\r\n", count: 1},
		{name: "CRLF in the arguments", text: "a\nb\n", old: "a\r\nb", new: "c\r\nd", want: "c\nd\n", count: 1},
		{name: "mixed endings take the dominant one", text: "a\r\nb\r\nc\n", old: "c", new: "C", want: "a\r\nb\r\nC\r\n", count: 1},
		{name: "mostly LF", text: "a\nb\nc\r\n", old: "a", new: "A", want: "A\nb\nc\n", count: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, count, err := editText(tt.text, tt.old, tt.new, tt.all, "f")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("editText = %q, %v; want an error with %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want || count != tt.count {
				t.Fatalf("editText = %q, %d, %v; want %q, %d", got, count, err, tt.want, tt.count)
			}
		})
	}
}
