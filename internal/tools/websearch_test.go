package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// searcher is web_search posting to a fake server that answers with a status and a page.
func searcher(t *testing.T, status int, page string, form *map[string]string) Tool {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if form != nil {
			_ = r.ParseForm()
			*form = map[string]string{"method": r.Method, "agent": r.Header.Get("User-Agent")}
			for name := range r.PostForm {
				(*form)[name] = r.PostForm.Get(name)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(page))
	}))
	t.Cleanup(server.Close)
	return WebTools(WebOptions{UserAgent: "chiron/test", searchURL: server.URL, control: onlyServer(server)})[1]
}

func search(t *testing.T, tool Tool, args searchArgs) (string, error) {
	t.Helper()
	raw := arguments(t, args)
	if err := tool.(Validator).Validate(raw); err != nil {
		return "", err
	}
	return tool.Run(context.Background(), raw)
}

func TestSearch(t *testing.T) {
	page, err := os.ReadFile("testdata/search.html")
	if err != nil {
		t.Fatal(err)
	}
	var form map[string]string
	tool := searcher(t, http.StatusOK, string(page), &form)

	out, err := search(t, tool, searchArgs{Query: "widgets & co"})

	want := `Web results for "widgets & co":

1. The widget guide
   https://widgets.example/guide?a=1&b=2
   All about widgets & how to fit them.

2. A plain link, no class
   https://plain.example/page

3. Third
   https://third.example/`
	if err != nil || out != want {
		t.Errorf("got %v:\n%s\nwant:\n%s", err, out, want)
	}
	wantForm := map[string]string{"method": "POST", "agent": "chiron/test", "q": "widgets & co", "kl": "", "kp": "-1"}
	if fmt.Sprint(form) != fmt.Sprint(wantForm) {
		t.Errorf("sent %v, want %v", form, wantForm)
	}
	if out, _ := search(t, tool, searchArgs{Query: "w", MaxResults: 1}); strings.Contains(out, "2. ") || !strings.Contains(out, "1. ") {
		t.Errorf("max_results 1:\n%s", out)
	}
}

// A search that is turned away is never read as one that found nothing.
func TestSearchRefusalsAndFailures(t *testing.T) {
	nothing := `<html><body><div class="no-results">No results.</div></body></html>`
	tests := []struct {
		name       string
		status     int
		page, want string
		failed     bool
	}{
		{"no results", 200, nothing, `No web results for "q". Try other words.`, false},
		{"202 with a page", 202, nothing, "refused or returned nothing (HTTP 202)", true},
		{"202 and empty", 202, "", "refused or returned nothing (HTTP 202)", true},
		{"403", 403, "no", "refused or returned nothing (HTTP 403)", true},
		{"429", 429, "slow down", "refused or returned nothing (HTTP 429)", true},
		{"an empty body", 200, " \n", "refused or returned nothing (HTTP 200)", true},
		{"a server error", 500, "oops", "the search failed: HTTP 500", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := search(t, searcher(t, tt.status, tt.page, nil), searchArgs{Query: "q"})
			if tt.failed {
				if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "No web results") {
					t.Errorf("%q, %v", out, err)
				}
				return
			}
			if err != nil || out != tt.want {
				t.Errorf("%q, %v", out, err)
			}
		})
	}
}

func TestSearchListStaysUnderTheCap(t *testing.T) {
	var page strings.Builder
	for i := range 30 {
		fmt.Fprintf(&page, `<div class="result"><a class="result__a" href="https://e.example/%d?%s">%s</a><div class="result__snippet">%s</div></div>`,
			i, strings.Repeat("a", 1500), strings.Repeat("\u4e16", 500), strings.Repeat("\u4e16", 900))
	}

	out, err := search(t, searcher(t, 200, page.String(), nil), searchArgs{Query: "q", MaxResults: maxResults})

	if err != nil || len(out) > maxResultBytes+100 || !strings.Contains(out, "more results left out]") {
		t.Errorf("%d bytes, %v", len(out), err)
	}
}

func TestSearchCancel(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	tool := WebTools(WebOptions{searchURL: server.URL, control: onlyServer(server)})[1]
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)

	_, err := tool.Run(ctx, arguments(t, searchArgs{Query: "q"}))

	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestSearchValidateAndPrompt(t *testing.T) {
	tool := WebTools(WebOptions{})[1]
	for want, args := range map[string]any{
		"query is empty":    searchArgs{Query: "  "},
		"longer than 400":   searchArgs{Query: strings.Repeat("a", 401)},
		"max_results":       searchArgs{Query: "q", MaxResults: 21},
		"invalid arguments": map[string]any{},
	} {
		if err := tool.(Validator).Validate(arguments(t, args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", args, err, want)
		}
	}
	p := tool.(Describer).Describe(arguments(t, searchArgs{Query: "secret query"}))
	if want := (Prompt{Summary: "Search the web with DuckDuckGo", Details: "secret query"}); p != want {
		t.Errorf("prompt = %#v", p)
	}
	if _, asks := tool.(RequestedByUser); asks || tool.ReadOnly() {
		t.Error("every search asks")
	}
}

func TestWebDefinitions(t *testing.T) {
	for _, tool := range WebTools(WebOptions{}) {
		spec := tool.Spec().OfFunction
		if !strings.Contains(spec.Description.Value, "untrusted") {
			t.Errorf("%s does not say that what it returns is untrusted", spec.Name)
		}
		for name, p := range spec.Parameters["properties"].(map[string]any) {
			if d, _ := p.(map[string]any)["description"].(string); d == "" {
				t.Errorf("%s: the parameter %s has no description", spec.Name, name)
			}
		}
	}
}
