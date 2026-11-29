package tools

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"

	"code.dny.dev/ssrf"
)

const (
	fetchTimeout  = 30 * time.Second
	searchTimeout = 15 * time.Second
	maxRedirects  = 10
	searchURL     = "https://html.duckduckgo.com/html"
)

// WebOptions are the settings of the web tools.
type WebOptions struct {
	UserAgent    string // what the program calls itself; honest, since a search that poses as a browser is turned away
	AllowPrivate bool   // lets web_fetch reach loopback and private addresses

	// Tests replace these: what vets each address before it is connected to, where searches are posted, and how long
	// either may take.
	control      func(network, address string, c syscall.RawConn) error
	searchURL    string
	fetchTimeout time.Duration
}

// WebTools returns web_fetch and web_search. Both ask before each call: a page the model has read can tell it to send
// what it knows to an address, or to search for it.
func WebTools(o WebOptions) []Tool {
	if o.searchURL == "" {
		o.searchURL = searchURL
	}
	if o.fetchTimeout == 0 {
		o.fetchTimeout = fetchTimeout
	}
	// The address is checked as it is connected to, so a DNS answer that changes between a check and the connection
	// gets no chance. Only public addresses and the web's ports pass.
	vet := o.control
	if vet == nil {
		vet = ssrf.New().Safe
	}
	fetchControl := vet
	if o.AllowPrivate {
		fetchControl = nil
	}
	return []Tool{
		newFetchTool(newWebClient(fetchControl, o.fetchTimeout), o),
		newSearchTool(newWebClient(vet, searchTimeout), o),
	}
}

// newWebClient is an HTTP client whose every connection, the hops of redirects included, goes through control.
func newWebClient(control func(string, string, syscall.RawConn) error, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: control}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			// No proxy, on purpose: through one, the address that is checked would be the proxy's and not the target's.
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			ForceAttemptHTTP2:   true,
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			// Go would tell the next host the address that sent it there, query and all.
			r.Header.Del("Referer")
			switch {
			case len(via) > maxRedirects:
				return fmt.Errorf("more than %d redirects", maxRedirects)
			case r.URL.Scheme != "http" && r.URL.Scheme != "https":
				return fmt.Errorf("redirected to a %s address", r.URL.Scheme)
			}
			return nil
		},
	}
}

// requestError words a failed request for the model.
func requestError(ctx context.Context, timeout time.Duration, err error) error {
	var network net.Error
	switch {
	case ctx.Err() != nil:
		return ctx.Err() // the user cancelled
	case errors.Is(err, ssrf.ErrProhibitedIP):
		return fmt.Errorf("refused: the host resolves to an address that is not public (loopback, private or reserved): %w. The user can allow this with allow_private_fetch in the config file", err)
	case errors.Is(err, ssrf.ErrProhibitedPort):
		return fmt.Errorf("refused: only ports 80 and 443 are fetched from: %w", err)
	case errors.As(err, &network) && network.Timeout():
		return fmt.Errorf("timed out after %s: %w", timeout, err)
	}
	return err
}
