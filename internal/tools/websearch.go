package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
)

// The search reads DuckDuckGo's HTML page of results. It is not an API: the page may change, and a client DuckDuckGo
// dislikes gets an empty page or a refusal, which is said aloud and never read as "no results".

const (
	defaultResults  = 10
	maxResults      = 20
	maxQueryRunes   = 400
	maxTitleRunes   = 200
	maxSnippetRunes = 500
	// maxResultBytes keeps the list under the cut the agent makes.
	maxResultBytes = 15_000
)

type searchArgs struct {
	Query      string `json:"query" jsonschema:"what to search for, in a few specific words"`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"the most results to return, from 1 to 20 (default 10)"`
}

type searchTool struct {
	typedTool[searchArgs]
	client         *http.Client
	userAgent, url string
}

type searchResult struct{ title, address, snippet string }

func newSearchTool(client *http.Client, o WebOptions) Tool {
	t := &searchTool{client: client, userAgent: o.UserAgent, url: o.searchURL}
	t.typedTool = MustNew("web_search", description("web_search"), false, t.search).(typedTool[searchArgs])
	return t
}

func checkSearch(a searchArgs) error {
	switch {
	case strings.TrimSpace(a.Query) == "":
		return errors.New("query is empty")
	case utf8.RuneCountInString(a.Query) > maxQueryRunes:
		return fmt.Errorf("query is longer than %d characters", maxQueryRunes)
	case a.MaxResults < 0 || a.MaxResults > maxResults:
		return fmt.Errorf("max_results must be from 1 to %d", maxResults)
	}
	return nil
}

// Validate refuses a search that is bound to fail, before the user is asked about it.
func (t *searchTool) Validate(arguments string) error {
	a, err := t.check(arguments)
	if err != nil {
		return err
	}
	return checkSearch(a)
}

// Describe is the approval prompt: the query, which leaves the machine.
func (t *searchTool) Describe(arguments string) Prompt {
	a, err := t.check(arguments)
	if err != nil {
		return Prompt{Summary: "Call web_search", Details: FormatArguments(arguments)}
	}
	return Prompt{Summary: "Search the web with DuckDuckGo", Details: a.Query}
}

func (t *searchTool) search(ctx context.Context, a searchArgs) (string, error) {
	if err := checkSearch(a); err != nil {
		return "", err
	}
	form := url.Values{"q": {a.Query}, "kl": {""}, "kp": {"-1"}} // any region, moderate safe search
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("searching: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("User-Agent", t.userAgent)
	request.Header.Set("Accept", "text/html")
	response, err := t.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("searching: %w", requestError(ctx, t.client.Timeout, err))
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBodyBytes))
	if err != nil {
		return "", fmt.Errorf("searching: %w", requestError(ctx, t.client.Timeout, err))
	}

	switch status := response.StatusCode; {
	case status == http.StatusAccepted || status == http.StatusForbidden || status == http.StatusTooManyRequests || strings.TrimSpace(string(body)) == "":
		return "", fmt.Errorf("the search was refused or returned nothing (HTTP %d); DuckDuckGo may be turning automated searches away. Try again later, or fetch a page you know with web_fetch", status)
	case status >= 400:
		return "", fmt.Errorf("the search failed: HTTP %s", response.Status)
	}
	limit := a.MaxResults
	if limit == 0 {
		limit = defaultResults
	}
	results, err := parseResults(string(body), limit)
	if err != nil {
		return "", err
	}
	if len(results) == 0 {
		return fmt.Sprintf("No web results for %q. Try other words.", a.Query), nil
	}
	return listResults(a.Query, results), nil
}

// parseResults reads at most limit results from a page, leaving out advertisements.
func parseResults(source string, limit int) ([]searchResult, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(strings.ToValidUTF8(source, "�")))
	if err != nil {
		return nil, fmt.Errorf("reading the results: %w", err)
	}
	var found []searchResult
	doc.Find(".result").Not(".result--ad").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		link := s.Find(".result__a, .result__title a").First()
		address, ok := resultAddress(link.AttrOr("href", ""))
		if !ok {
			return true
		}
		found = append(found, searchResult{
			title:   clip(link.Text(), maxTitleRunes),
			address: address,
			snippet: clip(s.Find(".result__snippet").First().Text(), maxSnippetRunes),
		})
		return len(found) < limit
	})
	return found, nil
}

// resultAddress is where a result's link leads: DuckDuckGo's own redirect unwrapped. It reports false for an
// advertisement and for anything that is not an http or https address.
func resultAddress(link string) (string, bool) {
	if strings.HasPrefix(link, "//") {
		link = "https:" + link
	}
	u, err := url.Parse(link)
	if err != nil {
		return "", false
	}
	if host := u.Hostname(); host == "duckduckgo.com" || strings.HasSuffix(host, ".duckduckgo.com") {
		switch u.Path {
		case "/y.js":
			return "", false
		case "/l/":
			if link = u.Query().Get("uddg"); link == "" {
				return "", false
			}
			if u, err = url.Parse(link); err != nil {
				return "", false
			}
		}
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || len(link) > maxURLBytes {
		return "", false
	}
	return u.String(), true
}

// clip puts a text on one line and cuts it to at most limit characters.
func clip(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return text
}

// listResults numbers the results, leaving out those that would not fit.
func listResults(query string, results []searchResult) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Web results for %q:", query)
	for i, r := range results {
		entry := fmt.Sprintf("\n\n%d. %s\n   %s", i+1, r.title, r.address)
		if r.snippet != "" {
			entry += "\n   " + r.snippet
		}
		if out.Len()+len(entry) > maxResultBytes {
			fmt.Fprintf(&out, "\n\n[%d more results left out]", len(results)-i)
			break
		}
		out.WriteString(entry)
	}
	return out.String()
}
