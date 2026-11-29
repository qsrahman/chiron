package tools

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// maxReadBytes keeps a result of read_file well under the cut the agent makes at 20 KiB, so that the footer,
	// which says where to go on, is never part of what is cut.
	maxReadBytes = 16_000
	// maxLineBytes cuts one line, so that a minified file cannot fill a result. It is long enough for a long row of a
	// table or a paragraph on one line.
	maxLineBytes = 10_000
)

type readArgs struct {
	Path   string `json:"path" jsonschema:"the file: a path relative to the working directory, an absolute one, or one starting with ~/"`
	Offset int    `json:"offset,omitempty" jsonschema:"the line to start from, counting from 1 (default 1)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"the most lines to return (default: as many as fit)"`
}

func (f *Files) readTool() Tool {
	return MustNew("read_file", description("read_file"), true, f.read)
}

func (f *Files) read(ctx context.Context, a readArgs) (string, error) {
	if a.Offset < 0 || a.Limit < 0 {
		return "", errors.New("offset and limit must not be negative")
	}
	first := max(a.Offset, 1)

	l, err := f.roots.find(a.Path)
	if err != nil {
		return "", err
	}
	// The stamp is taken before the content, so that a change made while it is read counts as a later one.
	file, info, err := f.open(l)
	if err != nil {
		return "", err
	}
	defer file.Close()

	var out strings.Builder
	reader := bufio.NewReader(file)
	number, taken, more := 0, 0, false
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		line, err := readLine(reader)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", a.Path, err)
		}
		if number++; number < first {
			continue
		}
		if number == 1 {
			line = strings.TrimPrefix(line, byteOrderMark)
		}
		// The number lets the model say where something is. With a tab after it, models copied the tab into the text
		// of their edits (PLAN.md section 5.7).
		line = strconv.Itoa(number) + "| " + line
		if (a.Limit > 0 && taken == a.Limit) || (taken > 0 && out.Len()+len(line)+1 > maxReadBytes) {
			more = true
			break
		}
		if taken > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(line)
		taken++
	}

	if taken == 0 && number > 0 { // nothing of the file was shown, so it has not been read
		return fmt.Sprintf("[offset %d is past the end of the file, which has %d lines]", first, number), nil
	}
	f.record(l, stampOf(info))
	switch {
	case number == 0:
		return "(empty file)", nil
	case more:
		fmt.Fprintf(&out, "\n[showing lines %d-%d; more lines follow. Continue with offset=%d]", first, first+taken-1, first+taken)
	}
	return out.String(), nil
}

// byteOrderMark starts some UTF-8 files. The model never sees it, and writing a file keeps it.
const byteOrderMark = string(rune(0xFEFF))

var (
	errBinary  = errors.New("it looks like a binary file (it has a NUL byte), not text")
	errNotUTF8 = errors.New("it is not valid UTF-8 text")
)

// readLine returns the next line without its line ending, or io.EOF when there is none. A line over maxLineBytes is
// cut and says how long it was; the rest is read and dropped, so that one enormous line does not fill the memory.
func readLine(r *bufio.Reader) (string, error) {
	var kept []byte
	length := 0
	for {
		chunk, err := r.ReadSlice('\n')
		if bytes.IndexByte(chunk, 0) >= 0 {
			return "", errBinary
		}
		length += len(chunk)
		// A little more than the limit is kept, to tell a whole line from a cut one.
		if room := maxLineBytes + utf8.UTFMax - len(kept); room > 0 {
			kept = append(kept, chunk[:min(room, len(chunk))]...)
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && length > 0: // the last line has no newline
		case err != nil:
			return "", err
		}
		if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
			length--
		}
		break
	}

	kept = kept[:min(len(kept), length)] // drops the newline, if the line was kept whole
	if len(kept) == length && bytes.HasSuffix(kept, []byte("\r")) {
		length--
		kept = kept[:length]
	}
	note := ""
	if length > maxLineBytes {
		end := maxLineBytes
		for end > maxLineBytes-utf8.UTFMax && !utf8.RuneStart(kept[end]) {
			end--
		}
		kept, note = kept[:end], fmt.Sprintf("... [line cut: it is %d bytes long]", length)
	}
	if !utf8.Valid(kept) {
		return "", errNotUTF8
	}
	return string(kept) + note, nil
}
