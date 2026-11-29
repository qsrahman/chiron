package tools

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"code.dny.dev/ssrf"
)

// onlyServer lets the test server through and vets every other address as the program does.
func onlyServer(server *httptest.Server) func(string, string, syscall.RawConn) error {
	allowed := server.Listener.Addr().String()
	return func(network, address string, c syscall.RawConn) error {
		if address == allowed {
			return nil
		}
		return ssrf.New().Safe(network, address, c)
	}
}

// webServer serves the pages of a test and counts the requests.
func webServer(t *testing.T, pages map[string]func(http.ResponseWriter, *http.Request)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if page, ok := pages[r.URL.Path]; ok {
			page(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func serve(contentType, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = []string{contentType}
		if contentType == "" {
			w.Header()["Content-Type"] = nil // and no guess by the server
		}
		_, _ = w.Write([]byte(body))
	}
}

func fetcher(server *httptest.Server, o WebOptions) Tool {
	o.UserAgent = "chiron/test"
	if o.control == nil && !o.AllowPrivate {
		o.control = onlyServer(server)
	}
	return WebTools(o)[0]
}

func fetch(t *testing.T, tool Tool, args fetchArgs) (string, error) {
	t.Helper()
	raw := arguments(t, args)
	if err := tool.(Validator).Validate(raw); err != nil {
		return "", err
	}
	return tool.Run(context.Background(), raw)
}

const article = `<!doctype html><html><head><title>Widgets guide</title><style>p{}</style></head><body>
<nav><a href="/home">Home menu</a></nav>
<div role="navigation">Side menu</div>
<main>
  <h2>Installing</h2>
  <p>Run the <a href="setup">setup</a> then read <a href="/docs/more?x=1">more</a>.</p>
  <table><tr><th>Name</th><th>Size</th></tr><tr><td>bolt</td><td>4</td></tr></table>
  <div hidden>secret hidden</div>
  <div aria-hidden="true">secret aria</div>
  <p style="display: none">secret style</p>
  <script>alert("secret script")</script>
  <aside>Related adverts</aside>
  <img src="data:image/png;base64,AAAA" alt="pixel">
  <img src="/logo.png" alt="logo">
</main>
<footer>Copyright footer</footer></body></html>`

func TestFetchHTML(t *testing.T) {
	server, _ := webServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/docs/page": serve("text/html; charset=utf-8", article),
	})

	out, err := fetch(t, fetcher(server, WebOptions{}), fetchArgs{URL: server.URL + "/docs/page"})

	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Contents of " + server.URL + "/docs/page:\n# Widgets guide\n\n## Installing",
		"[setup](" + server.URL + "/docs/setup)",
		"[more](" + server.URL + "/docs/more?x=1)",
		"![logo](" + server.URL + "/logo.png)",
		"| bolt",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, gone := range []string{"menu", "secret", "adverts", "footer", "base64", "<"} {
		if strings.Contains(out, gone) {
			t.Errorf("%q should be left out:\n%s", gone, out)
		}
	}
}

func TestFetchContent(t *testing.T) {
	tests := []struct {
		name, contentType, body string
		want                    string // the text after the heading
		wantErr                 string
	}{
		{name: "JSON as it is", contentType: "application/json", body: `{"a": "<b>"}`, want: `{"a": "<b>"}`},
		{name: "a JSON subtype", contentType: "application/vnd.api+json", body: `[]`, want: `[]`},
		{name: "plain text", contentType: "text/plain", body: "<main>not a page</main>", want: "<main>not a page</main>"},
		{name: "markdown as it is", contentType: "text/markdown", body: "# T\n<br>", want: "# T\n<br>"},
		{name: "no type, HTML", body: "<!DOCTYPE html><html><body><p>hi</p></body></html>", want: "hi"},
		{name: "no type, text", body: "just text", want: "just text"},
		{name: "the only article", contentType: "text/html", body: "<body><div>around</div><article><p>inside</p></article></body>", want: "inside"},
		{name: "two articles", contentType: "text/html", body: "<body><article>one</article><article>two</article></body>", want: "one\n\ntwo"},
		{name: "a base address", contentType: "text/html", body: `<head><base href="https://other.example/d/"></head><body><a href="p">x</a></body>`, want: "[x](https://other.example/d/p)"},
		{name: "latin-1 by the header", contentType: "text/plain; charset=iso-8859-1", body: "caf\xe9", want: "café"},
		{name: "latin-1 by the page", contentType: "text/html", body: `<meta charset="iso-8859-1"><body><p>caf` + "\xe9</p></body>", want: "café"},
		{name: "byte order mark", contentType: "text/plain", body: byteOrderMark + "x", want: "x"},
		{name: "a picture", contentType: "image/png", body: "\x89PNG", wantErr: `it is "image/png", not text`},
		{name: "SVG is a picture too", contentType: "image/svg+xml", body: "<svg/>", wantErr: "not text"},
		{name: "a PDF", contentType: "application/pdf", body: "%PDF", wantErr: "not text"},
		{name: "unknown bytes", contentType: "application/octet-stream", body: "x", wantErr: "not text"},
		{name: "binary under a text type", contentType: "text/plain", body: "a\x00b", wantErr: "binary"},
		{name: "built by JavaScript", contentType: "text/html", body: `<html><body><div id="root"></div><script>app()</script></body></html>`, wantErr: "no readable content"},
		{name: "empty", contentType: "text/plain", body: " \n", wantErr: "empty"},
	}
	pages := map[string]func(http.ResponseWriter, *http.Request){}
	for i, tt := range tests {
		pages[fmt.Sprintf("/%d", i)] = serve(tt.contentType, tt.body)
	}
	server, _ := webServer(t, pages)
	tool := fetcher(server, WebOptions{})
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			address := fmt.Sprintf("%s/%d", server.URL, i)
			out, err := fetch(t, tool, fetchArgs{URL: address})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("%q, %v; want an error with %q", out, err, tt.wantErr)
				}
				return
			}
			if want := "Contents of " + address + ":\n" + tt.want; err != nil || out != want {
				t.Errorf("%q, %v; want %q", out, err, want)
			}
		})
	}
}

func TestFetchRequestAndStatus(t *testing.T) {
	var accept, agent string
	server, _ := webServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/who": func(w http.ResponseWriter, r *http.Request) {
			accept, agent = r.Header.Get("Accept"), r.Header.Get("User-Agent")
			_, _ = w.Write([]byte("ok"))
		},
		"/forbidden": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		"/brotli": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write([]byte("xx"))
		},
	})
	tool := fetcher(server, WebOptions{})

	if _, err := fetch(t, tool, fetchArgs{URL: server.URL + "/who"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(accept, "text/markdown") || agent != "chiron/test" {
		t.Errorf("Accept %q, User-Agent %q", accept, agent)
	}
	for path, want := range map[string]string{"/forbidden": "HTTP 403 Forbidden", "/gone": "HTTP 404", "/brotli": `content encoding "br"`} {
		if _, err := fetch(t, tool, fetchArgs{URL: server.URL + path}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
}

// The address that redirects may carry something in its query that the next host has no business seeing.
func TestFetchSendsNoRefererOnARedirect(t *testing.T) {
	var referers []string
	next, _ := webServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/": func(w http.ResponseWriter, r *http.Request) {
			referers = append(referers, r.Header.Get("Referer"))
			_, _ = w.Write([]byte("ok"))
		},
	})
	first, _ := webServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/hop": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, next.URL+"/", http.StatusFound) },
	})

	if _, err := fetch(t, fetcher(first, WebOptions{AllowPrivate: true}), fetchArgs{URL: first.URL + "/hop?token=abc"}); err != nil {
		t.Fatal(err)
	}

	if len(referers) != 1 || referers[0] != "" {
		t.Errorf("Referer = %q", referers)
	}
}

func TestFetchRedirects(t *testing.T) {
	var server *httptest.Server
	redirect := func(to string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusFound) }
	}
	server, requests := webServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/old":      redirect("/new"),
		"/new":      serve("text/plain", "moved here"),
		"/loop":     redirect("/loop"),
		"/internal": redirect("http://127.0.0.2/secret"),
		"/lan":      redirect("http://192.168.1.1/"),
		"/metadata": redirect("http://169.254.169.254/latest/meta-data/"),
		"/file":     redirect("file:///etc/passwd"),
	})
	tool := fetcher(server, WebOptions{})

	out, err := fetch(t, tool, fetchArgs{URL: server.URL + "/old"})
	if want := "Contents of " + server.URL + "/new (redirected from " + server.URL + "/old):\nmoved here"; err != nil || out != want {
		t.Errorf("%q, %v", out, err)
	}
	requests.Store(0)
	if _, err := fetch(t, tool, fetchArgs{URL: server.URL + "/loop"}); err == nil || !strings.Contains(err.Error(), "more than 10 redirects") {
		t.Errorf("loop: %v", err)
	}
	if n := requests.Load(); n != maxRedirects+1 {
		t.Errorf("%d requests for a loop", n)
	}
	for path, want := range map[string]string{
		"/internal": "not public", "/lan": "not public", "/metadata": "not public", "/file": "redirected to a file address",
	} {
		if _, err := fetch(t, tool, fetchArgs{URL: server.URL + path}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
}

// The program's own checks, with nothing replaced.
func TestFetchRefusesAddressesThatAreNotPublic(t *testing.T) {
	server, requests := webServer(t, map[string]func(http.ResponseWriter, *http.Request){"/": serve("text/plain", "internal")})
	tool := WebTools(WebOptions{})[0]
	port := server.Listener.Addr().String()[strings.LastIndex(server.Listener.Addr().String(), ":"):]
	for address, want := range map[string]string{
		"http://127.0.0.1/":                   "not public",
		"http://localhost/":                   "not public",
		"http://[::1]/":                       "not public",
		"http://[::ffff:127.0.0.1]/":          "not public",
		"http://10.1.2.3/":                    "not public",
		"http://100.64.0.1/":                  "not public",
		"http://169.254.169.254/":             "not public",
		"http://198.18.0.1/":                  "not public",
		"http://[64:ff9b::7f00:1]/":           "not public",
		"http://[fd00::1]/":                   "not public",
		"http://0.0.0.0/":                     "not public",
		server.URL:                            "refused",
		"http://example.invalid" + port + "/": "no such host",
	} {
		if _, err := fetch(t, tool, fetchArgs{URL: address}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", address, err, want)
		}
	}
	if requests.Load() != 0 {
		t.Error("a request reached the server")
	}

	allowed := WebTools(WebOptions{AllowPrivate: true})[0]
	if out, err := fetch(t, allowed, fetchArgs{URL: server.URL + "/"}); err != nil || !strings.HasSuffix(out, "internal") {
		t.Errorf("with allow_private_fetch: %q, %v", out, err)
	}
}

// Through a proxy, the address that is checked would be the proxy's.
func TestFetchUsesNoProxy(t *testing.T) {
	proxy, requests := webServer(t, nil)
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY"} {
		t.Setenv(name, proxy.URL)
	}
	for _, tool := range WebTools(WebOptions{AllowPrivate: true}) {
		var client *http.Client
		switch tool := tool.(type) {
		case *fetchTool:
			client = tool.client
			_, _ = fetch(t, tool, fetchArgs{URL: "http://nothing.invalid/"})
		case *searchTool:
			client = tool.client
		}
		if client.Transport.(*http.Transport).Proxy != nil {
			t.Errorf("%s has a proxy", tool.Name())
		}
	}
	if requests.Load() != 0 {
		t.Error("a request went to the proxy")
	}
}

func TestFetchStopsLargeResponses(t *testing.T) {
	server, _ := webServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/exact": serve("text/plain", strings.Repeat("x", maxBodyBytes)),
		"/over":  serve("text/plain", strings.Repeat("x", maxBodyBytes+1)),
		"/bomb": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			chunk := []byte(strings.Repeat("0", 1<<20))
			for range 200 {
				if _, err := z.Write(chunk); err != nil {
					return
				}
			}
			_ = z.Close()
		},
		"/endless": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			for {
				if _, err := w.Write([]byte(strings.Repeat("y", 1<<16))); err != nil {
					return
				}
			}
		},
	})
	tool := fetcher(server, WebOptions{})
	if _, err := fetch(t, tool, fetchArgs{URL: server.URL + "/exact"}); err != nil {
		t.Errorf("a response of exactly the limit: %v", err)
	}
	for _, path := range []string{"/over", "/bomb", "/endless"} {
		started := time.Now()
		if _, err := fetch(t, tool, fetchArgs{URL: server.URL + path}); err == nil || !strings.Contains(err.Error(), "larger than 5 MiB") {
			t.Errorf("%s: %v", path, err)
		}
		if took := time.Since(started); took > 20*time.Second {
			t.Errorf("%s took %s", path, took)
		}
	}
}

// A page of the largest size converts in reasonable time.
func TestFetchConvertsALargePage(t *testing.T) {
	body := "<html><body>" + strings.Repeat(`<div><p>Some <b>words</b> and a <a href="/x">link</a>.</p></div>`, 60_000) + "</body></html>"
	server, _ := webServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/big":  serve("text/html", body),
		"/deep": serve("text/html", "<body>"+strings.Repeat("<div>", 100_000)+"x</body>"),
	})
	tool := fetcher(server, WebOptions{})
	started := time.Now()

	if _, err := fetch(t, tool, fetchArgs{URL: server.URL + "/big"}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 15*time.Second {
		t.Errorf("%d bytes took %s", len(body), took)
	}
	// A page nested far too deeply is an error, not the end of the program.
	if _, err := fetch(t, tool, fetchArgs{URL: server.URL + "/deep"}); err == nil || !strings.Contains(err.Error(), "reading the page") {
		t.Errorf("a deeply nested page: %v", err)
	}
}

func TestFetchInParts(t *testing.T) {
	var text strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&text, "line %d é世\n", i)
	}
	server, requests := webServer(t, map[string]func(http.ResponseWriter, *http.Request){"/long": serve("text/plain", text.String())})
	tool := fetcher(server, WebOptions{})
	address := server.URL + "/long"

	var got strings.Builder
	start, parts := 0, 0
	for ; parts < 100; parts++ {
		out, err := fetch(t, tool, fetchArgs{URL: address, StartIndex: start, MaxLength: maxPageBytes})
		if err != nil || !utf8.ValidString(out) || len(out) > maxPageBytes+500 {
			t.Fatalf("%d bytes, %v", len(out), err)
		}
		body := strings.TrimPrefix(out, "Contents of "+address+":\n")
		body, footer, more := strings.Cut(body, "\n[showing bytes ")
		got.WriteString(body)
		if !more {
			break
		}
		if _, err := fmt.Sscanf(footer[strings.Index(footer, "start_index="):], "start_index=%d]", &start); err != nil {
			t.Fatal(err)
		}
	}
	if got.String() != text.String() {
		t.Errorf("the %d parts give %d bytes of %d", parts, got.Len(), text.Len())
	}
	if requests.Load() != 1 {
		t.Errorf("fetched %d times for one page read in parts", requests.Load())
	}
	if out, err := fetch(t, tool, fetchArgs{URL: address}); err != nil || len(out) < defaultPageBytes || len(out) > defaultPageBytes+500 {
		t.Errorf("the default part: %d bytes, %v", len(out), err)
	}
	if out, _ := fetch(t, tool, fetchArgs{URL: address, StartIndex: 1 << 30}); !strings.Contains(out, "past the end") {
		t.Errorf("past the end: %q", out)
	}
	// A length smaller than the character at the start still moves on.
	at := strings.Index(text.String(), "世")
	if out, _ := fetch(t, tool, fetchArgs{URL: address, StartIndex: at, MaxLength: 1}); !strings.Contains(out, ":\n世\n[showing") {
		t.Errorf("one byte of a wide character: %q", out)
	}
}

func TestFetchCache(t *testing.T) {
	pages := map[string]func(http.ResponseWriter, *http.Request){}
	for i := range pagesCached + 1 {
		pages[fmt.Sprintf("/%d", i)] = serve("text/plain", "x")
	}
	server, requests := webServer(t, pages)
	tool := fetcher(server, WebOptions{}).(*fetchTool)
	get := func(i int) {
		t.Helper()
		if _, err := fetch(t, tool, fetchArgs{URL: fmt.Sprintf("%s/%d", server.URL, i)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	for i := range pagesCached + 1 {
		get(i)
	}
	get(pagesCached) // kept
	if n := requests.Load(); n != pagesCached+1 || len(tool.pages) != pagesCached {
		t.Fatalf("%d requests, %d pages kept", n, len(tool.pages))
	}
	get(0) // the oldest was dropped
	if requests.Load() != pagesCached+2 {
		t.Error("the oldest page should have been dropped")
	}
	for address, p := range tool.pages {
		p.fetched = p.fetched.Add(-pageKept - time.Second)
		tool.pages[address] = p
	}
	get(0)
	if requests.Load() != pagesCached+3 {
		t.Error("a page kept too long should be fetched again")
	}
}

func TestFetchCancelAndTimeout(t *testing.T) {
	release := make(chan struct{})
	server, _ := webServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/slow": func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		},
	})
	t.Cleanup(func() { close(release) })
	cancelled, stop := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, stop)

	_, err := fetcher(server, WebOptions{}).Run(cancelled, arguments(t, fetchArgs{URL: server.URL + "/slow"}))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
	_, err = fetcher(server, WebOptions{fetchTimeout: 200 * time.Millisecond}).Run(context.Background(), arguments(t, fetchArgs{URL: server.URL + "/slow"}))
	if err == nil || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "timed out after 200ms") {
		t.Errorf("timeout: %v", err)
	}
}

func TestFetchValidateAndPrompt(t *testing.T) {
	tool := WebTools(WebOptions{})[0]
	for want, args := range map[string]any{
		"not an http":         fetchArgs{URL: "ftp://example.com/"},
		"is not an http://":   fetchArgs{URL: "example.com/page"},
		"user name":           fetchArgs{URL: "https://user:pass@example.com/"},
		"longer than":         fetchArgs{URL: "https://example.com/" + strings.Repeat("a", maxURLBytes)},
		"start_index":         fetchArgs{URL: "https://example.com/", StartIndex: -1},
		"max_length":          fetchArgs{URL: "https://example.com/", MaxLength: maxPageBytes + 1},
		"invalid arguments":   map[string]any{},
		"unexpected addition": map[string]any{"url": "https://example.com", "raw": true},
	} {
		if err := tool.(Validator).Validate(arguments(t, args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", args, err, want)
		}
	}
	p := tool.(Describer).Describe(arguments(t, fetchArgs{URL: "https://Example.COM:8443/a?q=1#x"}))
	want := Prompt{Summary: "Fetch a web page from Example.COM:8443", Details: "https://Example.COM:8443/a?q=1#x", GrantKey: "example.com:8443"}
	if p != want {
		t.Errorf("prompt = %#v", p)
	}
	if tool.ReadOnly() {
		t.Error("web_fetch must ask")
	}
}

func TestRequestedByUser(t *testing.T) {
	tool := WebTools(WebOptions{})[0].(RequestedByUser)
	tests := []struct {
		url, message string
		want         bool
	}{
		{"https://example.com/docs", "read https://example.com/docs please", true},
		{"https://example.com/docs", "See https://example.com/docs.", true},
		{"https://example.com/docs", "(https://example.com/docs)", true},
		{"https://example.com/docs", "[docs](https://example.com/docs), then stop", true},
		{"https://example.com/a_(b)", "https://example.com/a_(b)", true},
		{"https://example.com/a_(b)", "(see https://example.com/a_(b))", true},
		{"https://example.com/", "open <https://example.com>", true},
		{"https://example.com/docs", "HTTPS://Example.Com/docs#part", true},
		{"https://example.com/a?q=1&r=2", "\"https://example.com/a?q=1&r=2\"", true},
		{"https://example.com/docs?data=secret", "read https://example.com/docs", false},
		{"https://example.com/doc", "read https://example.com/docs", false},
		{"https://example.com/docs/more", "read https://example.com/docs", false},
		{"https://example.com/docs", "read https://example.com/docs/more", false},
		{"https://example.com/Docs", "read https://example.com/docs", false},
		{"http://example.com/docs", "read https://example.com/docs", false},
		{"https://example.com:444/docs", "read https://example.com/docs", false},
		{"https://evil.example/docs", "read https://example.com/docs", false},
		{"https://example.com/", "read example.com", false},
		{"https://evil.example/", "https://example.com/?next=https://evil.example/", false},
	}
	for _, tt := range tests {
		if got := tool.RequestedByUser(arguments(t, fetchArgs{URL: tt.url}), []string{"hello", tt.message}); got != tt.want {
			t.Errorf("RequestedByUser(%q, %q) = %v", tt.url, tt.message, got)
		}
	}
}
