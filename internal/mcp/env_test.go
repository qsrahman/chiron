package mcp

import (
	"slices"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A server is another program, often one just downloaded: it gets the model's key only if its configuration says so.
func TestAStdioServerGetsTheAPIKeyOnlyWhenItsConfigNamesIt(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret")
	t.Setenv("TEST_INHERITED", "kept")
	tests := map[string]struct {
		env  []string
		want []string
	}{
		"not configured": {nil, nil},
		"configured":     {[]string{"OPENAI_API_KEY=sk-for-the-server"}, []string{"OPENAI_API_KEY=sk-for-the-server"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			transport, _, closeLog, err := stdioTransport(launch{command: "true", env: tt.env}, t.TempDir(), "x", false)
			if err != nil {
				t.Fatal(err)
			}
			defer closeLog()
			env := transport.(*sdk.CommandTransport).Command.Env

			var keys []string
			for _, entry := range env {
				if len(entry) > 15 && entry[:15] == "OPENAI_API_KEY=" {
					keys = append(keys, entry)
				}
			}
			if !slices.Equal(keys, tt.want) {
				t.Errorf("keys in the server's environment = %v, want %v", keys, tt.want)
			}
			if !slices.Contains(env, "TEST_INHERITED=kept") {
				t.Error("the rest of the environment must be inherited")
			}
		})
	}
}
