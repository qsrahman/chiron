package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/qsrahman/chiron/internal/config"
	"github.com/qsrahman/chiron/internal/tools"
)

// lostServer is a hub whose one server has died, so that the next call starts it again, in the given mode. asked says
// that a start has asked for its environment; echo is the tool to call.
func lostServer(t *testing.T, mode string) (h *Hub, echo tools.Tool, asked <-chan struct{}) {
	t.Helper()
	env := &switchable{vars: map[string]string{"MODE": "serve"}}
	signal := make(chan struct{}, 100)
	lookup := func(name string) (string, bool) {
		select {
		case signal <- struct{}{}:
		default:
		}
		return env.lookup(name)
	}
	h = startHub(t, map[string]config.MCPServer{"s": modal(nil)}, Options{Lookup: lookup, Timeout: 5 * time.Second})
	list, _ := h.Tools(nil)
	for _, tool := range list {
		if tool.Name() == "s__echo" {
			echo = tool
		}
	}
	if _, err := callTool(t, h, "s__die", `{}`); err == nil {
		t.Fatal("the server should have died during the call")
	}
	for len(signal) > 0 {
		<-signal
	}
	env.set("MODE", mode)
	return h, echo, signal
}

// stillConnected asks the session itself: a call through a tool could start the server again.
func stillConnected(s *server) bool {
	if s.session == nil {
		return false
	}
	_, err := s.session.ListTools(context.Background(), nil)
	return err == nil
}

// Quitting while a call is starting a lost server again must neither wait for it nor leave it running.
func TestCloseEndsARestartMadeByACall(t *testing.T) {
	for _, mode := range []string{"hang", "serve"} {
		for _, delay := range []time.Duration{0, 5 * time.Millisecond, 50 * time.Millisecond} {
			t.Run(mode+" "+delay.String(), func(t *testing.T) {
				h, echo, asked := lostServer(t, mode)
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = echo.Run(context.Background(), `{"text":"x"}`)
				}()
				select {
				case <-asked:
				case <-time.After(5 * time.Second):
					t.Fatal("the call did not start the server again")
				}
				time.Sleep(delay)
				began := time.Now()

				h.Close()

				if took := time.Since(began); took > 3*time.Second {
					t.Errorf("Close took %v", took)
				}
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("the call goes on after Close")
				}
				if stillConnected(h.servers[0]) {
					t.Error("a server is still connected after Close")
				}
			})
		}
	}
}

func TestACallAfterCloseStartsNothing(t *testing.T) {
	h, echo, asked := lostServer(t, "serve")
	h.Close()

	_, err := echo.Run(context.Background(), `{"text":"x"}`)

	if err == nil || len(asked) != 0 || stillConnected(h.servers[0]) {
		t.Errorf("err = %v, started again %v, connected %v", err, len(asked) != 0, stillConnected(h.servers[0]))
	}
}
