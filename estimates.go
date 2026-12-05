package drawdown

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.temporal.io/api/serviceerror"

	"github.com/heedle-ai/loom"
)

// Know before you run (roadmap 12.5): what a program may use of Claude
// and how long it may take, said before it runs. drawdown only reads:
// loom's Estimator over the store's records, with the worker's model and
// prices, and Temporal's own history for times.

// estimateRequest asks what a program may use, on the history it would
// be recorded on.
type estimateRequest struct {
	Program string `json:"program"`
	Ref     string `json:"ref,omitempty"`
}

// estimate is what a program may use and take (loom.Estimator): the most
// its Claude steps can use, from their own limits, and, if the same
// program has recorded runs on the history, what the last of them
// usually did. It compiles the program as a run would, so the estimate
// is of exactly what Run would start.
func (s *Server) estimate(w http.ResponseWriter, r *http.Request) {
	var req estimateRequest
	if !readJSON(w, r, &req) {
		return
	}
	p, ce := s.compileProgram(r.Context(), req.Program)
	if ce != nil {
		writeJSON(w, http.StatusUnprocessableEntity, ce)
		return
	}
	ref, err := s.ref(r.Context(), req.Ref)
	if badRef(w, err) {
		return
	}
	e := loom.Estimator{Records: s.Store, Times: runTimes{s.Temporal}, Model: s.Model, PricesFile: s.PricesFile}
	est, err := e.Estimate(r.Context(), loom.RunInput{Program: req.Program, Plan: p, Ref: ref})
	if err != nil {
		// The most it can use is still there; "usually" says why it isn't.
		est.Problem = err.Error()
	}
	writeJSON(w, http.StatusOK, est)
}

// runTimes is loom's Times from the steps Temporal's history records
// (Temporal.Steps, as the run page's timeline reads them): each plan
// step that completed, from being scheduled to done.
type runTimes struct{ t Temporal }

func (rt runTimes) StepTimes(ctx context.Context, workflowID, runID string) (map[string]time.Duration, bool, error) {
	if rt.t == nil {
		return nil, false, errors.New("no Temporal to ask")
	}
	ctx, cancel := context.WithTimeout(ctx, temporalTimeout)
	defer cancel()
	steps, err := rt.t.Steps(ctx, workflowID, runID)
	var gone *serviceerror.NotFound
	if errors.As(err, &gone) {
		return nil, false, nil // Temporal no longer has the run
	}
	if err != nil {
		return nil, false, err
	}
	took := map[string]time.Duration{}
	for _, st := range steps {
		if st.Activity == loom.RecordName || st.Status != "Completed" || st.Scheduled.IsZero() || st.Closed.Before(st.Scheduled) {
			continue // loom's record isn't a plan step; a step that didn't complete has no time
		}
		took[st.Node] = st.Closed.Sub(st.Scheduled)
	}
	return took, len(took) > 0, nil
}
