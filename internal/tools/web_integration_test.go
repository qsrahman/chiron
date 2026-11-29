//go:build integration

package tools

import (
	"context"
	"testing"
)

// TestRealWeb makes real requests, which the other tests never do: the search page is not an API and may change, and
// the conversion is only as good as it is on real pages.
//
//	go test -tags=integration -run TestRealWeb -v -count=1 ./internal/tools
func TestRealWeb(t *testing.T) {
	web := WebTools(WebOptions{UserAgent: "chiron/dev"})
	for _, call := range []struct {
		tool Tool
		args any
	}{
		{web[0], fetchArgs{URL: "https://example.com/"}},
		{web[0], fetchArgs{URL: "https://go.dev/doc/effective_go", MaxLength: 2500}},
		{web[0], fetchArgs{URL: "https://pkg.go.dev/net/netip", MaxLength: 2500}},
		{web[1], searchArgs{Query: "Go net/netip package documentation", MaxResults: 5}},
	} {
		out, err := call.tool.Run(context.Background(), arguments(t, call.args))
		if err != nil {
			t.Errorf("%s %+v: %v", call.tool.Name(), call.args, err)
			continue
		}
		t.Logf("%s %+v:\n%s", call.tool.Name(), call.args, out)
	}
}
