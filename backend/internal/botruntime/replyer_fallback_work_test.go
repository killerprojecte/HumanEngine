package botruntime

import (
	"context"
	"sync/atomic"
	"testing"
)

type replyerRecallProbe struct {
	*testAuthority
	replyerStarted atomic.Bool
	lateReads      atomic.Int32
}

func (p *replyerRecallProbe) IsRecalled(s Scene, id string) (bool, error) {
	if p.replyerStarted.Load() {
		p.lateReads.Add(1)
	}
	return p.testAuthority.IsRecalled(s, id)
}

func TestReplyerSkipsFallbackRecallWithoutRejection(t *testing.T) {
	var probe *replyerRecallProbe
	r, a, _ := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
		switch req.Stage {
		case "decision":
			done(fixtureDecision("reply"), nil)
		case "plan":
			done(fixturePlan(req, "reply", nil), nil)
		case "replyer":
			probe.replyerStarted.Store(true)
			done(completion(nil, "Terminal text is not a send."), nil)
		}
	}))
	probe = &replyerRecallProbe{testAuthority: a}
	r.services.Authority = probe
	topic := registerFixture(t, r)
	handle, err := r.Run("scene", topic, false)
	if err != nil {
		t.Fatal(err)
	}
	result := awaitTurn(t, handle)
	if result.Reason != "terminal_text_not_delivered" || result.Counts["sentSegments"] != 0 || probe.lateReads.Load() != 0 {
		t.Fatalf("unexpected result %+v, fallback reads %d", result, probe.lateReads.Load())
	}
}
