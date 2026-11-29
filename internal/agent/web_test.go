package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/qsrahman/chiron/internal/tools"
)

func agentWithWeb(t *testing.T, srv *fakeServer) *Agent {
	t.Helper()
	a := New(srv.client(), Settings{Model: "m", Streaming: true}, "", &tools.Registry{})
	registry, err := a.RegistryFor(tools.WebTools(tools.WebOptions{AllowPrivate: true})...)
	if err != nil {
		t.Fatal(err)
	}
	a.SetTools(registry, "")
	return a
}

// askedAbout runs one turn, denying whatever asks, and returns the addresses that were asked about.
func askedAbout(t *testing.T, a *Agent, prompt string) (asked []string) {
	t.Helper()
	for e := range a.Send(context.Background(), prompt) {
		switch e := e.(type) {
		case ApprovalRequested:
			asked = append(asked, e.Details)
			e.Reply <- Deny
		case Error:
			t.Fatal(e.Err)
		}
	}
	return asked
}

func TestOnlyAnAddressTheUserWroteIsFetchedWithoutAsking(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("see " + "http://" + r.Host + "/from-the-page"))
	}))
	t.Cleanup(site.Close)
	page, fromPage, invented := site.URL+"/page", site.URL+"/from-the-page", site.URL+"/page?data=secret"
	fetch := func(id, url string) string { return functionCall(id, "web_fetch", map[string]any{"url": url}) }
	var replies []string
	replies = append(replies, callsThenAnswer(fetch("c1", page), fetch("c2", fromPage), fetch("c3", invented))...)
	replies = append(replies, callsThenAnswer(fetch("c4", page))...)
	replies = append(replies, callsThenAnswer(fetch("c5", page))...)
	a := agentWithWeb(t, newFakeServer(t, replies...))

	// The address in the prompt of this turn needs no question; one a page names, or a longer one, does.
	if got := askedAbout(t, a, "Read "+page+" for me"); len(got) != 2 || got[0] != fromPage || got[1] != invented {
		t.Errorf("asked about %q", got)
	}
	// One written in an earlier turn still counts.
	if got := askedAbout(t, a, "again"); len(got) != 0 {
		t.Errorf("asked about %q", got)
	}
	a.Reset()
	if got := askedAbout(t, a, "again"); len(got) != 1 {
		t.Errorf("after a reset: asked about %q", got)
	}
}

// The summary may repeat an address a page named, so its words are not the user's.
func TestAnAddressInTheSummaryStillAsks(t *testing.T) {
	url := "http://summary.example/x"
	a := agentWithWeb(t, newFakeServer(t, callsThenAnswer(functionCall("c1", "web_fetch", map[string]any{"url": url}))...))
	a.history.summary = "The user wants " + url

	if got := askedAbout(t, a, "continue"); len(got) != 1 {
		t.Errorf("asked about %q", got)
	}
}

// The longest result of a fetch passes the cut of the agent whole, so where to continue is never lost.
func TestAFetchResultSurvivesTheOutputCap(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(strings.Repeat("世", 20_000)))
	}))
	t.Cleanup(site.Close)
	long := site.URL + "/" + strings.Repeat("a", 2000)
	a := agentWithWeb(t, newFakeServer(t, callsThenAnswer(functionCall("c1", "web_fetch", map[string]any{"url": long, "max_length": 15000}))...))
	a.settings.AutoApprove = true

	output := finished(drain(t, a.Send(context.Background(), "go")), "c1").Output

	if len(output) > maxOutputBytes || strings.Contains(output, "[output cut") || !utf8.ValidString(output) || !strings.Contains(output[len(output)-100:], "start_index=") {
		t.Errorf("%d bytes ending %q", len(output), output[max(0, len(output)-100):])
	}
}
