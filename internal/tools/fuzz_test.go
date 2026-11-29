//go:build unix

package tools

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// Properties of the tools that must hold for any input. The sibling projects found most of their bugs this way: in
// lines cut through a character, line numbers that disagreed, and edits that did not do what was written.

func FuzzEditText(f *testing.F) {
	for _, s := range [][3]string{
		{"a\nb\nc\n", "b", "B"}, {"a  \r\nb\r\n", "a\nb", ""}, {"x x x", "x", "y"}, {"\n\n", "\n", "z"},
		{"q = \u2018v\u2019\n", "q = 'v'", "q"}, {"2| a\n", "1| a", "b"}, {"é\u4e16\n", "é", "\u4e16"}, {"a", "a\n\n\n", "b\n"},
	} {
		f.Add(s[0], s[1], s[2], false)
		f.Add(s[0], s[1], s[2], true)
	}
	f.Fuzz(func(t *testing.T, text, old, new string, all bool) {
		// The file was checked to be text, and the arguments come from JSON, so each of the three is valid by itself.
		valid := utf8.ValidString(text) && utf8.ValidString(old) && utf8.ValidString(new)
		got, count, err := editText(text, old, new, all, "f")
		if err != nil {
			if valid && !utf8.ValidString(err.Error()) {
				t.Fatalf("the error is not UTF-8: %q", err)
			}
			return
		}
		if count < 1 {
			t.Fatalf("%d replacements and no error", count)
		}
		if valid && !utf8.ValidString(got) {
			t.Fatalf("the result is not UTF-8: %q", got)
		}
		// Without carriage returns, text that is there once is replaced as written.
		if !strings.Contains(text+old+new, "\r") && len(find(text, old, true)) == 1 {
			if want := strings.Replace(text, old, new, 1); got != want || count != 1 {
				t.Fatalf("editText(%q, %q, %q) = %q (%d), want %q", text, old, new, got, count, want)
			}
		}
	})
}

// Reading a file in parts gives every line once, whole and in order.
func FuzzReadFile(f *testing.F) {
	f.Add([]byte("one\ntwo\r\nthree"), 1)
	f.Add([]byte("\n\n\n"), 2)
	f.Add([]byte(strings.Repeat("é", 9000)+"\n"+strings.Repeat("x", 12000)+"\r\n"), 1)
	f.Add([]byte("a\rb\u2028c\n"), 1)
	f.Fuzz(func(t *testing.T, data []byte, limit int) {
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || limit < 1 || len(data) > 200_000 {
			return
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "f"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		files, err := OpenFiles(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer files.Close()

		want := strings.Split(strings.TrimSuffix(strings.TrimPrefix(string(data), byteOrderMark), "\n"), "\n")
		if len(data) == 0 || string(data) == byteOrderMark {
			return
		}
		number := 1
		for offset := 1; ; offset = number {
			out, err := files.read(context.Background(), readArgs{Path: "f", Offset: offset, Limit: limit})
			if err != nil || len(out) > maxReadBytes+200 || !utf8.ValidString(out) {
				t.Fatalf("%d bytes, %v", len(out), err)
			}
			body, _, more := strings.Cut(out, "\n[showing lines ")
			for _, line := range strings.Split(body, "\n") {
				shown, found := strings.CutPrefix(line, fmt.Sprintf("%d| ", number))
				if !found || number > len(want) {
					t.Fatalf("line %d of %d is %q", number, len(want), line)
				}
				whole := strings.TrimSuffix(want[number-1], "\r")
				if len(whole) <= maxLineBytes && shown != whole {
					t.Fatalf("line %d: %q, want %q", number, shown, whole)
				}
				number++
			}
			if !more {
				break
			}
		}
		if number-1 != len(want) {
			t.Fatalf("read %d lines of %d", number-1, len(want))
		}
	})
}

// The parts of a page add up to it, each is text, and following the footers always moves on.
func FuzzPageParts(f *testing.F) {
	f.Add("hello \u4e16\u754c, é", 3)
	f.Add("\U0001F600\U0001F600", 1)
	f.Fuzz(func(t *testing.T, text string, length int) {
		if !utf8.ValidString(text) || length < 1 || length > maxPageBytes || len(text) > 20_000 || strings.Contains(text, "[showing bytes ") {
			return
		}
		var got strings.Builder
		for start := 0; start < len(text); {
			out := part("u", page{final: "u", text: text}, start, length)
			body := strings.TrimPrefix(out, "Contents of u:\n")
			body, footer, more := strings.Cut(body, "\n[showing bytes ")
			got.WriteString(body)
			if !more {
				break
			}
			var next int
			if _, err := fmt.Sscanf(footer[strings.Index(footer, "start_index="):], "start_index=%d]", &next); err != nil || next <= start {
				t.Fatalf("from %d the footer is %q", start, footer)
			}
			start = next
		}
		if got.String() != text {
			t.Fatalf("parts give %q, want %q", got.String(), text)
		}
	})
}

// Whatever a command prints, what the model gets is text of a bounded size.
func FuzzCommandOutput(f *testing.F) {
	f.Add([]byte("\x1b[31mred\x1b[0m\r\n10%\r100%\n"), []byte("é\xff"))
	f.Add([]byte("\x1b]0;title\x07\x1b["), []byte(strings.Repeat("\u4e16\n", 9000)))
	f.Fuzz(func(t *testing.T, stdout, stderr []byte) {
		out, errOut := cleanOutput(stdout), cleanOutput(stderr)
		o, e := shares(len(out), len(errOut))
		text := layout(commandResult{status: "exit 1"}, cut(out, o), cut(errOut, e))
		if !utf8.ValidString(text) || len(text) > maxCommandBytes+200 {
			t.Fatalf("%d bytes, valid %v", len(text), utf8.ValidString(text))
		}
	})
}

// An address the user wrote, alone or in a sentence, is theirs; reading any text finds addresses without trouble.
func FuzzRequestedByUser(f *testing.F) {
	f.Add("https://example.com/a_(b)?q=1#f", "see ")
	f.Add("http://[::1]:80/", "(")
	f.Add("https://例え.jp/パス", "go to ")
	tool := WebTools(WebOptions{})[0].(RequestedByUser)
	f.Fuzz(func(t *testing.T, address, before string) {
		urlsIn(before + address)
		u, err := url.Parse(address)
		if err != nil || u.Hostname() == "" || u.User != nil || !strings.HasPrefix(address, "https://") ||
			!utf8.ValidString(address+before) || len(address) > maxURLBytes || urlInText.FindString(address) != address ||
			strings.ContainsAny(address, "()[]{}") || strings.TrimRight(address, ".,;:!?*_|") != address ||
			before != "" && !strings.HasSuffix(before, " ") || urlInText.MatchString(before) {
			return
		}
		args := fmt.Sprintf(`{"url":%q}`, address)
		if tool.(Validator).Validate(args) != nil {
			return
		}
		if !tool.RequestedByUser(args, []string{before + address + "."}) {
			t.Fatalf("%q is not found in %q", address, before+address+".")
		}
	})
}
