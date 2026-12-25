package server

import (
	"context"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	pq "github.com/linguo2625469/workbuddy2api-panel/internal/proxyquality"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

func observeChat(ctx context.Context, sink pq.BusinessSink, trace *egress.DispatchTrace, st *chatStat, readFailed bool) {
	id, gen := trace.Last()
	if id == "" {
		return
	}
	sink.Observe(pq.BusinessEvent{Target: pq.Target{ID: id, Generation: gen}, At: time.Now().UTC(), Outcome: chatOutcome(ctx, st, readFailed)})
}

func chatOutcome(ctx context.Context, st *chatStat, readFailed bool) string {
	switch {
	case st.outcome == reqlog.OutcomeSuccess && !readFailed:
		// A disconnect after a completed response cannot undo success.
		return "success"
	case ctx.Err() == context.Canceled:
		return "canceled"
	case readFailed || ctx.Err() == context.DeadlineExceeded:
		return "failure"
	case st.outcome == reqlog.OutcomeInterrupted:
		return "canceled"
	case st.outcome == reqlog.OutcomeHTTPError || st.outcome == reqlog.OutcomeStreamError || st.status >= 400:
		// Some post-dispatch egress failures set only the HTTP status.
		return "failure"
	}
	return "unknown"
}
