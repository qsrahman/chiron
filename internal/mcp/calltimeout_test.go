package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qsrahman/chiron/internal/config"
)

// slowTool is a tool whose calls never answer, on a server configured with cfg.
func slowTool(t *testing.T, cfg config.MCPServer) *tool {
	t.Helper()
	srv := sdk.NewServer(&sdk.Implementation{Name: "slow", Version: "1"}, nil)
	sdk.AddTool(srv, &sdk.Tool{Name: "wait"}, func(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	clientSide, serverSide := sdk.NewInMemoryTransports()
	session, err := srv.Connect(context.Background(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	s := &server{name: "slow", cfg: cfg, life: context.Background()}
	s.attach(context.Background(), clientSide, "test")
	if s.err != nil {
		t.Fatal(s.err)
	}
	t.Cleanup(s.stop)
	a, err := newTool(s, s.tools[0], "slow__wait", false)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestACallThatTakesTooLongSaysWhichLimitEndedIt(t *testing.T) {
	a := slowTool(t, config.MCPServer{CallTimeout: new(1)})

	_, err := a.Run(context.Background(), `{}`)

	if err == nil {
		t.Fatal("the call should have been ended")
	}
	for _, want := range []string{"slow did not answer within 1s", "call_timeout", "may have done part of its work"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestACancelledCallIsNotReportedAsATimeout(t *testing.T) {
	a := slowTool(t, config.MCPServer{CallTimeout: new(60)})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	_, err := a.Run(ctx, `{}`)

	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "call_timeout") {
		t.Errorf("error = %v, want the cancellation", err)
	}
}

func TestTheCallTimeoutDefaultsToFiveMinutes(t *testing.T) {
	if got := (&server{}).callTimeout(); got != 5*time.Minute {
		t.Errorf("timeout = %v", got)
	}
}
