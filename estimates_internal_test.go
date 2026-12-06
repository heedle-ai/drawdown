package drawdown

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/api/common/v1"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/history/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/mocks"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
)

// failing is a history that can't be read: Temporal answers err.
type failing struct{ err error }

func (f *failing) HasNext() bool                        { return f.err != nil }
func (f *failing) Next() (*history.HistoryEvent, error) { err := f.err; f.err = nil; return nil, err }

// TestInv_TheCardAndLoomAskTimeARunAlike: the page's estimate reads a
// run's step times through Temporal.Steps (runTimes, as a run's timeline
// reads them), and a worker's, for heedle ask, through loom's
// TemporalTimes. They are two readings of one history, and they agree on
// it: the same steps, the same time for each, from scheduled to done with
// retries included; a step that failed, never completed, isn't a plan
// step, or ended before it was scheduled has no time in either; loom's
// own activities around the plan (the budget check, a write, the record)
// are in neither. A run Temporal no longer has, or whose plan it no
// longer has, or none of whose steps completed, has no times in either
// and is no error; Temporal failing is an error in both. So the card and
// heedle ask can't say different times for the same program.
func TestInv_TheCardAndLoomAskTimeARunAlike(t *testing.T) {
	all := enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT
	planStarted := &history.HistoryEvent{EventTime: at(20), EventType: enums.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_STARTED,
		Attributes: &history.HistoryEvent_ChildWorkflowExecutionStartedEventAttributes{ChildWorkflowExecutionStartedEventAttributes: &history.ChildWorkflowExecutionStartedEventAttributes{
			WorkflowType: &common.WorkflowType{Name: plan.WorkflowName}, WorkflowExecution: &common.WorkflowExecution{WorkflowId: "wf/plan", RunId: "child-run"}}}}
	done := func(ms int) *history.HistoryEvent {
		return &history.HistoryEvent{EventTime: at(ms), EventType: enums.EVENT_TYPE_WORKFLOW_EXECUTION_COMPLETED}
	}
	parent := func() *events {
		return &events{[]*history.HistoryEvent{
			scheduled(t, 3, "3", loom.BudgetName, loom.BudgetInput{Schedule: "news"}, 0), started(3, 1, "", 2), completed(3, 15),
			planStarted,
			scheduled(t, 40, "40", pirn.WriteActivityName, pirn.Write{ID: "w1", Connector: "calendar", Tool: "add"}, 95000), started(40, 1, "", 95010), completed(40, 96000),
			scheduled(t, 50, "50", loom.RecordName, loom.RecordInput{}, 96100), started(50, 1, "", 96110), completed(50, 97000),
			done(97010),
		}}
	}
	child := func() *events {
		return &events{[]*history.HistoryEvent{
			scheduled(t, 5, "5", "Ask", plan.Input{NodeID: "n0"}, 100),
			scheduled(t, 6, "6", "Agent", plan.Input{NodeID: "n1"}, 100),
			scheduled(t, 7, "7", "Ask", plan.Input{NodeID: "n2"}, 100),
			scheduled(t, 8, "8", "Ask", plan.Input{NodeID: "n3"}, 100),
			scheduled(t, 9, "9", "SomethingElse", "not a plan input", 100),
			scheduled(t, 10, "10", "Echo", plan.Input{NodeID: "n5"}, 5000),
			started(5, 1, "", 110), completed(5, 2100), // 2 s
			started(6, 3, "429 Too Many Requests", 60000), completed(6, 90100), // 90 s, its retries and waiting included
			started(7, 3, "", 120), failed(7, "refused", 900), // failed: no time
			started(8, 1, "", 130),                    // never completed: no time
			started(9, 1, "", 140), completed(9, 300), // not a plan step
			completed(10, 4000), // a clock that went back: done before it was scheduled
			done(91000),
		}}
	}
	serve := func(c *mocks.Client, wf, run string, h func() client.HistoryEventIterator) {
		c.On("GetWorkflowHistory", mock.Anything, wf, run, false, all).Return(func(context.Context, string, string, bool, enums.HistoryEventFilterType) client.HistoryEventIterator {
			return h()
		})
	}
	gone := func() client.HistoryEventIterator {
		return &failing{serviceerror.NewNotFound("workflow execution not found")}
	}
	down := func() client.HistoryEventIterator { return &failing{errors.New("connection refused")} }
	for name, tc := range map[string]struct {
		parent, child func() client.HistoryEventIterator
		want          map[string]time.Duration
		err           bool
	}{
		"a run with every kind of step": {func() client.HistoryEventIterator { return parent() }, func() client.HistoryEventIterator { return child() },
			map[string]time.Duration{"n0": 2 * time.Second, "n1": 90 * time.Second}, false},
		"no step completed": {func() client.HistoryEventIterator { return parent() }, func() client.HistoryEventIterator {
			return &events{[]*history.HistoryEvent{scheduled(t, 5, "5", "Ask", plan.Input{NodeID: "n0"}, 100), started(5, 1, "", 110), failed(5, "refused", 900), done(1000)}}
		}, nil, false},
		"the run is gone":        {gone, func() client.HistoryEventIterator { return child() }, nil, false},
		"its plan's run is gone": {func() client.HistoryEventIterator { return parent() }, gone, nil, false},
		"Temporal is down":       {down, func() client.HistoryEventIterator { return child() }, nil, true},
		"Temporal goes down":     {func() client.HistoryEventIterator { return parent() }, down, nil, true},
	} {
		c := &mocks.Client{}
		serve(c, "wf", "run", tc.parent)
		serve(c, "wf/plan", "child-run", tc.child)
		c.On("DescribeWorkflowExecution", mock.Anything, mock.Anything, mock.Anything).Return(&workflowservice.DescribeWorkflowExecutionResponse{}, nil)
		ctx := context.Background()
		page, pageOK, pageErr := runTimes{TemporalClient{Client: c}}.StepTimes(ctx, "wf", "run")
		ask, askOK, askErr := loom.TemporalTimes{Client: c}.StepTimes(ctx, "wf", "run")
		if (pageErr != nil) != tc.err || (askErr != nil) != tc.err {
			t.Errorf("%s: the page's error %v, loom's %v; want an error: %v", name, pageErr, askErr, tc.err)
			continue
		}
		if pageOK != askOK || pageOK != (tc.want != nil) {
			t.Errorf("%s: the page has times: %v, loom: %v; want %v", name, pageOK, askOK, tc.want != nil)
		}
		if tc.want == nil {
			if len(page) != 0 || len(ask) != 0 {
				t.Errorf("%s: times %v and %v, want none", name, page, ask)
			}
			continue
		}
		if !reflect.DeepEqual(page, ask) || !reflect.DeepEqual(ask, tc.want) {
			t.Errorf("%s: the page reads %v, loom reads %v; want both %v", name, page, ask, tc.want)
		}
	}
}
