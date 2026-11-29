package tui

import (
	"testing"

	"github.com/qsrahman/chiron/internal/agent"
)

func TestTheSizeShownAfterATurnLeavesOutWhatWasDropped(t *testing.T) {
	for _, tt := range []struct {
		name      string
		pruned    int
		want      int64
		estimated bool
	}{
		{"nothing dropped: the server's count stays", 0, 9000, false},
		{"tool work dropped", 6000, 3000, true},
		{"never below the estimate of what is left", 8900, 1000, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := &fakeAgent{
				events:   []agent.Event{agent.Usage{InputTokens: 8800, OutputTokens: 200}, agent.Done{}},
				estimate: agent.ContextEstimate{History: 1000, Pruned: tt.pruned},
			}
			m, cmd := typeAndEnter(t, newTestModel(a), "go")
			m = pump(t, m, cmd)

			if m.contextTokens != tt.want || m.contextEstimated != tt.estimated {
				t.Errorf("shown %d (estimated %v), want %d (%v)", m.contextTokens, m.contextEstimated, tt.want, tt.estimated)
			}
		})
	}
}
