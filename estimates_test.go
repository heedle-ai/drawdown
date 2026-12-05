package drawdown_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heedle-ai/drawdown"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/treadle"
)

// estimateWorld is a server on w's store and Temporal, with Claude's
// commands, whose worker's steps ask model.
func estimateWorld(t *testing.T, w *world, model string) *world {
	s := &drawdown.Server{Skills: &treadle.Library{Store: w.store}, Commands: claudeCommands, Store: w.store, Ref: loom.DefaultRef, Registry: claudeCommands(), Temporal: w.fake, Model: model}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return &world{t: t, srv: srv, fake: w.fake, sources: w.sources, store: w.store}
}

// estimateOf asks the page's API what program may use on ref.
func (w *world) estimateOf(program, ref string) loom.Estimate {
	w.t.Helper()
	body := map[string]string{"program": program}
	if ref != "" {
		body["ref"] = ref
	}
	code, m, raw := w.call("POST", "/api/estimate", body)
	if code != 200 {
		w.t.Fatalf("estimate: %d %s", code, raw)
	}
	var e loom.Estimate
	b, _ := json.Marshal(m)
	if err := json.Unmarshal(b, &e); err != nil {
		w.t.Fatal(err)
	}
	return e
}

const newsProgram = `(pipe (ask "What's new in Lisbon this week?") (echo "done"))`

// TestInv_EstimateBeforeARun: the page's API says what a program may use
// before it runs, of exactly the program Run would start, on the history
// it would be recorded on: "at most", from its steps' limits and the
// worker's model's price, and, once the same program has recorded runs
// there, "usually", the medians of those runs, with times only from the
// steps Temporal's history still has (a run it no longer has gives none;
// loom's record step isn't a plan step). With Temporal unreachable there
// are no times and the answer says why. A program that doesn't compile,
// a ref that isn't a history and a body that isn't the request are
// refused. Asking changes nothing in the store. (Roadmap 12.5.)
func TestInv_EstimateBeforeARun(t *testing.T) {
	w := estimateWorld(t, newWorld(t), "")
	ctx := context.Background()
	e := w.estimateOf(newsProgram, "")
	if e.Usual != nil || e.Problem != "" || e.Most.Model != pirn.DefaultModel || e.Most.Requests != 3 || e.Most.Output != 3*pirn.MaxTokens ||
		e.Most.OutputUSD == nil || math.Abs(*e.Most.OutputUSD-3*pirn.MaxTokens*10/1e6) > 1e-9 || e.Most.AsOf != "2026-11-05" {
		t.Fatalf("before any run: %+v", e)
	}
	for i := 0; i < 3; i++ {
		w.submit(newsProgram)
	}
	refs := fmt.Sprint(must(w.store.Refs(ctx, "refs/")))
	// Temporal still has the last two runs' histories.
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	step := func(node, activity, status string, from, to time.Duration) drawdown.Step {
		return drawdown.Step{Node: node, Activity: activity, Status: status, Scheduled: t0.Add(from), Closed: t0.Add(to)}
	}
	w.fake.mu.Lock()
	runs := w.fake.execs
	w.fake.steps = map[string][]drawdown.Step{
		runs[1].WorkflowID + "/" + runs[1].RunID: {step("n0", "Ask", "Completed", 0, 2*time.Second), step("n1", "Echo", "Completed", 2*time.Second, 2100*time.Millisecond), step("record", loom.RecordName, "Completed", 3*time.Second, 9*time.Second)},
		runs[2].WorkflowID + "/" + runs[2].RunID: {step("n0", "Ask", "Completed", 0, 4*time.Second), step("n1", "Echo", "Completed", 4*time.Second, 4300*time.Millisecond), step("n9", "Ask", "Failed", 0, time.Hour)},
	}
	w.fake.mu.Unlock()
	e = w.estimateOf(newsProgram, "")
	u := e.Usual
	// The stand-in Claude answers an ask with 1,200 + 40 a byte of its instruction in, 300 + 3 a byte out.
	n := int64(len("What's new in Lisbon this week?"))
	want := loom.Tokens{Input: 1200 + 40*n, Output: 300 + 3*n}
	if u == nil || u.Runs != 3 || u.Counted != 3 || *u.Tokens != want || u.USD == nil || math.Abs(*u.USD-(float64(want.Input)*2+float64(want.Output)*10)/1e6) > 1e-9 {
		t.Fatalf("usually %+v", u)
	}
	if u.Time == nil || u.Time.Runs != 2 || u.Time.Ms != 3200 || !reflect.DeepEqual(u.Time.Path, []string{"n0", "n1"}) || *u.Steps[0].Ms != 3000 || *u.Steps[1].Ms != 200 || len(u.Steps) != 2 {
		t.Errorf("times %+v, steps %+v", u.Time, u.Steps)
	}
	// The same program on a history where it never ran: only "at most".
	if e := w.estimateOf(newsProgram, "refs/loom/elsewhere"); e.Usual != nil || e.Most.Requests != 3 {
		t.Errorf("another history: %+v", e)
	}
	// Another program: only "at most", though the store has runs.
	if e := w.estimateOf(`(ask "Something else entirely.")`, ""); e.Usual != nil {
		t.Errorf("another program: %+v", e.Usual)
	}
	// Temporal unreachable: the runs' usage still, no times, and why.
	w.fake.down = true
	if u := w.estimateOf(newsProgram, "").Usual; u == nil || u.Runs != 3 || u.Time != nil || !strings.Contains(u.NoTime, "Temporal can't be asked for them now") || u.Steps[0].Ms != nil {
		t.Errorf("Temporal down: %+v", u)
	}
	w.fake.down = false
	for name, bad := range map[string]struct {
		body any
		code int
	}{
		"doesn't compile":  {map[string]string{"program": "(pipe (ask"}, 422},
		"not a history":    {map[string]string{"program": newsProgram, "ref": "refs/heads/main"}, 400},
		"not a ref":        {map[string]string{"program": newsProgram, "ref": "refs/loom/a b"}, 400},
		"an unknown field": {map[string]any{"program": newsProgram, "model": "claude-fable-5-1"}, 400},
	} {
		if code, _, raw := w.call("POST", "/api/estimate", bad.body); code != bad.code {
			t.Errorf("%s: %d %s, want %d", name, code, raw, bad.code)
		}
	}
	if after := fmt.Sprint(must(w.store.Refs(ctx, "refs/"))); after != refs {
		t.Errorf("estimating changed the store: %s, then %s", refs, after)
	}
}

// TestInv_EstimatesHaveNoFigureWithoutAPrice: with a worker whose model
// has no price, the page's estimate has no dollar figure for "at most"
// (null, never 0, saying why), though its requests and tokens are there;
// with your price for it, there is one. And a program whose runs used a
// model with no price has no "usually" in dollars. (Roadmap 12.5; as
// DRAW-301.)
func TestInv_EstimatesHaveNoFigureWithoutAPrice(t *testing.T) {
	base := newWorld(t)
	w := estimateWorld(t, base, "claude-mythos-5-1")
	code, m, raw := w.call("POST", "/api/estimate", map[string]string{"program": newsProgram})
	most, _ := m["atMost"].(map[string]any)
	if code != 200 || most["outputUSD"] != nil || most["why"] != "no price for claude-mythos-5-1" || most["requests"] != 3.0 || !strings.Contains(raw, `"outputUSD":null`) {
		t.Fatalf("no price: %d %s", code, raw)
	}
	prices := t.TempDir() + "/prices.json"
	if err := os.WriteFile(prices, []byte(`{"models":{"claude-mythos-5-1":{"input":30,"output":150}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &drawdown.Server{Skills: &treadle.Library{Store: base.store}, Commands: claudeCommands, Store: base.store, Ref: loom.DefaultRef, Registry: claudeCommands(), Temporal: base.fake,
		Model: "claude-mythos-5-1", PricesFile: prices}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	yours := &world{t: t, srv: srv, fake: base.fake, sources: base.sources, store: base.store}
	if e := yours.estimateOf(newsProgram, ""); e.Most.OutputUSD == nil || math.Abs(*e.Most.OutputUSD-3*pirn.MaxTokens*150/1e6) > 1e-9 || !e.Most.Yours {
		t.Errorf("your price: %+v", e.Most)
	}
	// Runs recorded with a model that has no price: tokens, no dollars.
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	src := `(ask "Plan three days in Lisbon; I like food and tiles.")`
	for i := 0; i < 2; i++ {
		w.claudeRun(src, map[string]any{"n0": pirn.Answer{Pirn: 1, Model: "claude-mythos-5-1", Text: "x", InputTokens: 9000, OutputTokens: 700}}, at.Add(time.Duration(i)*time.Hour), "")
	}
	code, m, raw = w.call("POST", "/api/estimate", map[string]string{"program": src})
	usually, _ := m["usually"].(map[string]any)
	if code != 200 || usually == nil || usually["usd"] != nil || usually["runs"] != 2.0 || !strings.Contains(fmt.Sprint(usually["why"]), "no price for claude-mythos-5-1") || !strings.Contains(raw, `"usd":null`) {
		t.Errorf("runs with no price: %d %s", code, raw)
	}
}

// browserTrip is the program the browser test estimates (ui/browser.test.js's TRIP).
const browserTrip = `(pipe (ask "Plan three days in Lisbon; I like food, tiles and viewpoints.") (agent "Find the tile museums and their opening hours."))`

// seedEstimates gives the browser's server a program that has run three
// times, with Temporal's history of the last two, so New run and a
// proposal's card have a "usually" with times to show (roadmap 12.5).
func seedEstimates(w *world) error {
	ctx := context.Background()
	p, err := loom.Compile(ctx, claudeCommands(), browserTrip)
	if err != nil {
		return err
	}
	t0 := time.Now().UTC().Truncate(time.Second)
	for i, took := range [][2]time.Duration{{0, 0}, {2 * time.Second, 80 * time.Second}, {4 * time.Second, 100 * time.Second}} {
		wf, run, err := w.fake.Submit(ctx, loom.RunInput{Program: browserTrip, Plan: p, Ref: loom.DefaultRef})
		if err != nil {
			return err
		}
		if i == 0 {
			continue // Temporal no longer has the oldest
		}
		w.fake.mu.Lock()
		if w.fake.steps == nil {
			w.fake.steps = map[string][]drawdown.Step{}
		}
		w.fake.steps[wf+"/"+run] = []drawdown.Step{
			{Node: "n0", Activity: pirn.ActivityName, Status: "Completed", Attempts: 1, Scheduled: t0, Started: t0, Closed: t0.Add(took[0])},
			{Node: "n1", Activity: pirn.AgentActivityName, Status: "Completed", Attempts: 1, Scheduled: t0.Add(took[0]), Started: t0.Add(took[0]), Closed: t0.Add(took[0] + took[1])},
			{Node: drawdown.RecordNode, Activity: loom.RecordName, Status: "Completed", Attempts: 1, Scheduled: t0.Add(took[0] + took[1]), Closed: t0.Add(took[0] + took[1] + time.Second)},
		}
		w.fake.mu.Unlock()
	}
	return nil
}

// browserHandler is the UI's handler for the browser tests, with one
// route of the tests' own: POST /test/seed-estimates records the runs
// the estimate test needs when that test asks, so the pages the tests
// before it look at are as they were.
func browserHandler(w *world, ui http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", ui)
	var once sync.Once
	mux.HandleFunc("POST /test/seed-estimates", func(rw http.ResponseWriter, _ *http.Request) {
		var err error
		once.Do(func() { err = seedEstimates(w) })
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		rw.Write([]byte("{}"))
	})
	return mux
}

// TestInv_TheUIsWorkerEstimates: the UI's worker estimates each proposal
// from its own store, model and prices, with Temporal's times, and the
// server is given the same model and prices file, so a proposal's card
// and heedle ask say the same. (Roadmap 12.5.)
func TestInv_TheUIsWorkerEstimates(t *testing.T) {
	src, err := os.ReadFile("app/app.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"writer.Estimate = loom.Estimator{Records: s, Times: loom.TemporalTimes{Client: c}, Model: *askModel, PricesFile: *pricesFile}.Estimate",
		"Model:          *askModel,",
		"PricesFile:     *pricesFile,",
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("app.go doesn't say %q", want)
		}
	}
}

// TestInv_CostsPageSaysWhereTheMonthIsHeading: the Costs page's answer
// has, for each schedule with a budget, where its month is heading: what
// it has used this month, its runs recorded and still due, this month's
// median run and the month's projected end, over or within the budget;
// a schedule whose month has a step with no price has no spend and no
// projection (null, never 0), saying why. A schedule with no budget
// isn't listed, a past month has no forecasts, and with Temporal
// unreachable the page still answers, saying why there are none. Asking
// pauses nothing and writes nothing. (Roadmap 12.5.)
func TestInv_CostsPageSaysWhereTheMonthIsHeading(t *testing.T) {
	w := newWorldWith(t, newWorld(t), "")
	w.fake.realTime = true
	ctx := context.Background()
	for name, budget := range map[string]float64{"news": 5, "pricey": 0.02, "free": 0, "odd": 1} {
		if code, _, raw := w.call("POST", "/api/schedules", map[string]string{"name": name, "program": `(ask "What's new in Lisbon this week? ` + name + `")`, "cron": "0 9 * * *", "timeZone": "Europe/Lisbon"}); code != 201 {
			t.Fatalf("%s: %d %s", name, code, raw)
		}
		if budget > 0 {
			if code, _, raw := w.call("POST", "/api/schedules/"+name+"/budget", map[string]any{"usd": budget}); code != 200 {
				t.Fatalf("%s: %d %s", name, code, raw)
			}
		}
	}
	for _, name := range []string{"news", "news", "pricey", "free"} {
		if code, _, raw := w.call("POST", "/api/schedules/"+name+"/run", map[string]any{}); code != 200 {
			t.Fatalf("run %s: %d %s", name, code, raw)
		}
	}
	// odd's run this month used a model with no price.
	w.claudeRun(`(ask "odd")`, map[string]any{"n0": pirn.Answer{Pirn: 1, Model: "claude-mythos-5-1", Text: "x", InputTokens: 9000, OutputTokens: 700}}, time.Now().UTC(), "odd")
	refs := fmt.Sprint(must(w.store.Refs(ctx, "refs/")))
	code, m, raw := w.call("GET", "/api/costs?tz=Europe/Lisbon", nil)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	var got struct {
		Forecasts     []loom.Forecast
		ForecastError string
	}
	b, _ := json.Marshal(m)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Forecasts) != 3 || got.ForecastError != "" || got.Forecasts[0].Schedule != "news" || got.Forecasts[1].Schedule != "odd" || got.Forecasts[2].Schedule != "pricey" {
		t.Fatalf("forecasts %s", raw)
	}
	lisbon, _ := time.LoadLocation("Europe/Lisbon")
	_, end := loom.MonthOf(time.Now(), lisbon)
	due := must(loom.RunsDue(loom.ScheduleSpec{Cron: "0 9 * * *", TimeZone: "Europe/Lisbon"}, nil, time.Now(), end))
	news := got.Forecasts[0]
	if news.Runs != 2 || news.Spent == nil || *news.Spent <= 0 || news.PerRun == nil || math.Abs(*news.PerRun-*news.Spent/2) > 1e-9 || news.Zone != "Europe/Lisbon" || news.Budget != 5 ||
		news.Due < due-1 || news.Due > due || news.Projected == nil || math.Abs(*news.Projected-(*news.Spent+float64(news.Due)**news.PerRun)) > 1e-9 || news.Over {
		t.Errorf("news %s (about %d runs due)", jsonOf(news), due)
	}
	// One run of a cent or so against a 2 cent budget: over as soon as another is due.
	if pricey := got.Forecasts[2]; pricey.Runs != 1 || pricey.Projected == nil || pricey.Over != (*pricey.Projected >= 0.02) || (pricey.Due > 0) != pricey.Over {
		t.Errorf("pricey %s", jsonOf(pricey))
	}
	if odd := got.Forecasts[1]; odd.Spent != nil || odd.Projected != nil || odd.Over || !strings.Contains(odd.Why, "no price for claude-mythos-5-1") || !strings.Contains(raw, `"spent":null`) {
		t.Errorf("odd %s", jsonOf(odd))
	}
	// Nothing was paused or written by asking.
	if after := fmt.Sprint(must(w.store.Refs(ctx, "refs/"))); after != refs {
		t.Errorf("the Costs page changed the store")
	}
	for _, sc := range must(w.fake.Schedules(ctx)) {
		if sc.Paused {
			t.Errorf("%s was paused by a forecast: %s", sc.Name, sc.Note)
		}
	}
	// A past month is going nowhere.
	past := time.Now().AddDate(0, -2, 0).Format("2006-01")
	if code, m, raw := w.call("GET", "/api/costs?month="+past, nil); code != 200 || m["forecasts"] != nil {
		t.Errorf("a past month: %d %s", code, raw)
	}
	// Temporal unreachable: the costs still answer, and say why there are no forecasts.
	s := &drawdown.Server{Skills: &treadle.Library{Store: w.store}, Commands: claudeCommands, Store: w.store, Ref: loom.DefaultRef, Registry: claudeCommands(), Temporal: noSchedules{w.fake}}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	down := &world{t: t, srv: srv, fake: w.fake, sources: w.sources, store: w.store}
	code, m, raw = down.call("GET", "/api/costs", nil)
	if fs, _ := m["forecasts"].([]any); code != 200 || len(fs) != 0 || m["months"] == nil || !strings.Contains(fmt.Sprint(m["forecastError"]), "Temporal can't be asked for the schedules: connection refused") {
		t.Errorf("Temporal down: %d %s", code, raw)
	}
}

// noSchedules is a Temporal that can't be asked for its schedules.
type noSchedules struct{ drawdown.Temporal }

func (noSchedules) Schedules(context.Context) ([]loom.Schedule, error) {
	return nil, errors.New("connection refused")
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
