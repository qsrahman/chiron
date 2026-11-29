package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

const (
	// maxBodyBytes is the largest response read, counted after decompression, so that a small body that expands
	// enormously is stopped too.
	maxBodyBytes = 5 << 20
	// A result of web_fetch stays under the cut the agent makes at 20 KiB, so that where to go on is never lost.
	defaultPageBytes = 10_000
	maxPageBytes     = 15_000
	maxURLBytes      = 2048
	// A page is kept for a while, so that reading it in parts fetches it once, and every part is of the same page.
	pageKept    = 5 * time.Minute
	pagesCached = 5
)

type fetchArgs struct {
	URL        string `json:"url" jsonschema:"the http or https address of the page"`
	StartIndex int    `json:"start_index,omitempty" jsonschema:"where to continue from, as an earlier result said (default 0)"`
	MaxLength  int    `json:"max_length,omitempty" jsonschema:"the most bytes of text to return (default 10000, at most 15000)"`
}

// page is a fetched page, converted.
type page struct {
	final   string // where it came from, after redirects
	text    string
	fetched time.Time
}

// fetchTool gets web pages. Its calls run one at a time, as the calls of every tool that asks do, so the cache needs
// no lock.
type fetchTool struct {
	typedTool[fetchArgs]
	client    *http.Client
	userAgent string
	pages     map[string]page
}

func newFetchTool(client *http.Client, o WebOptions) Tool {
	t := &fetchTool{client: client, userAgent: o.UserAgent, pages: map[string]page{}}
	t.typedTool = MustNew("web_fetch", description("web_fetch"), false, t.fetch).(typedTool[fetchArgs])
	return t
}

// checkURL returns the address if it is one that can be fetched.
func checkURL(address string) (*url.URL, error) {
	if len(address) > maxURLBytes {
		return nil, fmt.Errorf("the URL is longer than %d bytes", maxURLBytes)
	}
	u, err := url.Parse(address)
	switch {
	case err != nil:
		return nil, fmt.Errorf("not a URL: %w", err)
	case u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "":
		return nil, fmt.Errorf("%q is not an http:// or https:// URL", address)
	case u.User != nil:
		return nil, errors.New("a URL with a user name or password in it is not fetched")
	}
	return u, nil
}

func (t *fetchTool) arguments(arguments string) (fetchArgs, *url.URL, error) {
	a, err := t.check(arguments)
	if err != nil {
		return a, nil, err
	}
	u, err := checkURL(a.URL)
	switch {
	case err != nil:
		return a, nil, err
	case a.StartIndex < 0:
		return a, nil, errors.New("start_index must not be negative")
	case a.MaxLength < 0 || a.MaxLength > maxPageBytes:
		return a, nil, fmt.Errorf("max_length must be from 1 to %d", maxPageBytes)
	}
	return a, u, nil
}

// Validate refuses a call that is bound to fail, before the user is asked about it.
func (t *fetchTool) Validate(arguments string) error {
	_, _, err := t.arguments(arguments)
	return err
}

// Describe is the approval prompt: the address exactly. Allow for session covers its host.
func (t *fetchTool) Describe(arguments string) Prompt {
	a, u, err := t.arguments(arguments)
	if err != nil {
		return Prompt{Summary: "Call web_fetch", Details: FormatArguments(arguments), GrantKey: arguments}
	}
	return Prompt{Summary: "Fetch a web page from " + u.Host, Details: a.URL, GrantKey: strings.ToLower(u.Host)}
}

// RequestedByUser reports that the address is one the user wrote in a message, so that fetching it needs no question.
// Only the whole address counts: a longer or shorter one could carry something the user did not write.
func (t *fetchTool) RequestedByUser(arguments string, messages []string) bool {
	_, u, err := t.arguments(arguments)
	if err != nil {
		return false
	}
	want := comparableURL(u)
	for _, message := range messages {
		if slices.ContainsFunc(urlsIn(message), func(found *url.URL) bool { return comparableURL(found) == want }) {
			return true
		}
	}
	return false
}

// comparableURL is an address as it goes out: the scheme and host without regard to case, "/" for no path, and
// without the fragment, which is not sent.
func comparableURL(u *url.URL) string {
	c := *u
	c.Scheme, c.Host, c.Fragment, c.RawFragment = strings.ToLower(c.Scheme), strings.ToLower(c.Host), "", ""
	if c.Path == "" {
		c.Path = "/"
	}
	return c.String()
}

var urlInText = regexp.MustCompile("(?i)https?://[^\\s<>\"'`]+")

// urlsIn finds the addresses written in a text, without the punctuation that follows one in a sentence.
func urlsIn(text string) []*url.URL {
	var found []*url.URL
	for _, s := range urlInText.FindAllString(text, -1) {
		for {
			trimmed := strings.TrimRight(s, ".,;:!?*_|")
			// A closing bracket belongs to the address only if it was opened in it.
			for _, pair := range []string{"()", "[]", "{}"} {
				if strings.HasSuffix(trimmed, pair[1:]) && strings.Count(trimmed, pair[1:]) > strings.Count(trimmed, pair[:1]) {
					trimmed = trimmed[:len(trimmed)-1]
				}
			}
			if trimmed == s {
				break
			}
			s = trimmed
		}
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			found = append(found, u)
		}
	}
	return found
}

func (t *fetchTool) fetch(ctx context.Context, a fetchArgs) (string, error) {
	if _, err := checkURL(a.URL); err != nil {
		return "", err
	}
	p, ok := t.pages[a.URL]
	if !ok || time.Since(p.fetched) > pageKept {
		var err error
		if p, err = t.get(ctx, a.URL); err != nil {
			return "", err
		}
		t.keep(a.URL, p)
	}
	length := a.MaxLength
	if length == 0 {
		length = defaultPageBytes
	}
	return part(a.URL, p, a.StartIndex, length), nil
}

// keep caches a page, dropping the oldest when there are too many.
func (t *fetchTool) keep(address string, p page) {
	delete(t.pages, address)
	for len(t.pages) >= pagesCached {
		oldest := ""
		for a, other := range t.pages {
			if oldest == "" || other.fetched.Before(t.pages[oldest].fetched) {
				oldest = a
			}
		}
		delete(t.pages, oldest)
	}
	t.pages[address] = p
}

// part is one slice of a page for the model, with where to continue when more follows.
func part(requested string, p page, start, length int) string {
	head := "Contents of " + p.final
	if p.final != requested {
		head += " (redirected from " + requested + ")"
	}
	if start >= len(p.text) {
		return fmt.Sprintf("%s:\n[start_index %d is past the end of the content, which has %d bytes]", head, start, len(p.text))
	}
	for start > 0 && !utf8.RuneStart(p.text[start]) {
		start--
	}
	end := min(start+length, len(p.text))
	for end < len(p.text) && !utf8.RuneStart(p.text[end]) {
		end--
	}
	if end <= start { // a length shorter than the character there: give that character
		_, size := utf8.DecodeRuneInString(p.text[start:])
		end = start + size
	}
	out := head + ":\n" + p.text[start:end]
	if end < len(p.text) {
		out += fmt.Sprintf("\n[showing bytes %d-%d of %d; more follows. Continue with start_index=%d]", start, end, len(p.text), end)
	}
	return out
}

// get fetches an address and turns what comes back into text.
func (t *fetchTool) get(ctx context.Context, address string) (page, error) {
	fail := func(err error) (page, error) { return page{}, fmt.Errorf("fetching %s: %w", address, err) }
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return fail(err)
	}
	request.Header.Set("User-Agent", t.userAgent)
	// A server that can answer in markdown spares the conversion.
	request.Header.Set("Accept", "text/markdown, text/html;q=0.9, text/plain;q=0.8, */*;q=0.5")
	response, err := t.client.Do(request)
	if err != nil {
		return fail(requestError(ctx, t.client.Timeout, err))
	}
	defer response.Body.Close()

	if response.StatusCode >= 400 {
		return fail(fmt.Errorf("HTTP %s", response.Status))
	}
	// A type that is not text is refused before its body is downloaded.
	contentType := response.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if contentType != "" && !isText(mediaType) {
		return fail(fmt.Errorf("it is %q, not text; web_fetch returns text only", contentType))
	}
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return fail(fmt.Errorf("it came with the content encoding %q, which was not asked for", encoding))
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBodyBytes+1))
	if err != nil {
		return fail(requestError(ctx, t.client.Timeout, err))
	}
	if len(body) > maxBodyBytes {
		return fail(fmt.Errorf("the response is larger than %d MiB", maxBodyBytes>>20))
	}

	text, err := decodeBody(body, contentType, params["charset"])
	if err != nil {
		return fail(err)
	}
	if strings.ContainsRune(text, 0) {
		return fail(errors.New("it is binary content, not text"))
	}
	final := response.Request.URL
	if mediaType == "text/html" || mediaType == "application/xhtml+xml" || mediaType == "" && looksLikeHTML(text) {
		if text, err = htmlToMarkdown(text, final); err != nil {
			return fail(err)
		}
	}
	if strings.TrimSpace(text) == "" {
		return fail(errors.New("the response is empty"))
	}
	return page{final: final.String(), text: text, fetched: time.Now()}, nil
}

// isText reports the media types a model can read.
func isText(mediaType string) bool {
	kind, subtype, _ := strings.Cut(mediaType, "/")
	switch {
	case kind == "text":
		return true
	case kind == "image": // SVG is XML, but a picture
		return false
	case strings.HasSuffix(subtype, "+json"), strings.HasSuffix(subtype, "+xml"):
		return true
	}
	return kind == "application" && slices.Contains(textApplications, subtype)
}

// textApplications are the application/ types that are text.
var textApplications = []string{"json", "xml", "javascript", "x-javascript", "ecmascript", "yaml", "x-yaml", "toml", "x-sh", "sql", "graphql", "x-ndjson"}

// decodeBody turns a body into UTF-8 by the charset its header names. Without one, valid UTF-8 is taken as it is, and
// anything else by what the document declares or what it looks like.
func decodeBody(body []byte, contentType, declared string) (string, error) {
	if declared == "" && utf8.Valid(body) {
		return strings.TrimPrefix(string(body), byteOrderMark), nil
	}
	reader, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		return "", fmt.Errorf("reading its characters: %w", err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("reading its characters: %w", err)
	}
	return strings.TrimPrefix(strings.ToValidUTF8(string(decoded), "\uFFFD"), byteOrderMark), nil
}

// looksLikeHTML tells a page served without a type from plain text.
func looksLikeHTML(text string) bool {
	start := strings.ToLower(strings.TrimSpace(text[:min(len(text), 512)]))
	return strings.HasPrefix(start, "<!doctype html") || strings.HasPrefix(start, "<html")
}
