package drawdown_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heedle-ai/drawdown"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/loom/examples/hello/shipment"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/treadle"
)

// found is one result of a search, as the API sends it.
type found struct {
	Kind        string   `json:"kind"`
	Title       string   `json:"title"`
	Detail      string   `json:"detail"`
	Route       []string `json:"route"`
	At          string   `json:"at"`
	Score       int      `json:"score"`
	Said        bool     `json:"said"`
	Step        string   `json:"step"`
	Marks       []int    `json:"marks"`
	DetailMarks []int    `json:"detailMarks"`
}

type answer struct {
	Query   string   `json:"query"`
	Results []found  `json:"results"`
	Stopped []string `json:"stopped"`
	Error   string   `json:"error"`
}

// searchAt asks base's /api/search for q, with any headers given in pairs.
func searchAt(t *testing.T, base, q string, headers ...string) (int, answer, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", base+"/api/search?q="+url.QueryEscape(q), nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var a answer
	json.Unmarshal(raw, &a)
	return res.StatusCode, a, string(raw)
}

// kinds are the results of one kind.
func kinds(a answer, kind string) []found {
	var out []found
	for _, r := range a.Results {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// marked is the runes of text that marks name.
func marked(text string, marks []int) string {
	r := []rune(text)
	var b strings.Builder
	for _, m := range marks {
		b.WriteRune(r[m])
	}
	return b.String()
}

// spyKeys is a keychain that counts every time it is asked anything.
type spyKeys struct{ asked atomic.Int64 }

func (k *spyKeys) Lookup(context.Context, string) (string, bool, error) {
	k.asked.Add(1)
	return "sk-secret-value", true, nil
}
func (k *spyKeys) Store(context.Context, string, string) error { k.asked.Add(1); return nil }
func (k *spyKeys) Delete(context.Context, string) error        { k.asked.Add(1); return nil }

// searchWorld is a world with something of every kind a search finds:
// two runs of two programs, a skill and an import waiting for review, a
// schedule, two connectors and two memories; its keychain counts what it
// is asked.
func searchWorld(t *testing.T) (*world, *httptest.Server, *spyKeys) {
	t.Helper()
	w := newWorld(t)
	ctx := context.Background()
	w.submit(shipment.Program)
	w.submit(`(echo "tiles in Lisbon")`)
	lib := &treadle.Library{Store: w.store}
	if _, err := lib.Add(ctx, skillFolder("weather", "v1"), time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.Add(ctx, skillFolder("tile-hunt", "v1"), time.Unix(1700000100, 0)); err != nil {
		t.Fatal(err)
	}
	if code, _, raw := w.call("POST", "/api/schedules", map[string]string{"name": "weekday-digest", "program": `(echo "the weekly digest")`, "cron": "0 9 * * 1-5", "timeZone": "Europe/Lisbon"}); code != 201 {
		t.Fatalf("schedule: %d %s", code, raw)
	}
	for _, text := range []string{"Vegetarian.", "Home airport: LIS."} {
		if code, _, raw := w.call("POST", "/api/memory/add", map[string]string{"text": text}); code != 200 {
			t.Fatalf("remember: %d %s", code, raw)
		}
	}
	keys := &spyKeys{}
	cs := pirn.Connectors{{Name: "maps", URL: "https://maps.example/mcp", TokenEnv: "MAPS_KEY"}, {Name: "linear", URL: "https://mcp.linear.example/sse", TokenEnv: "HEEDLE_CONNECTOR_LINEAR_TOKEN"}}
	s := &drawdown.Server{Skills: lib, Commands: shipment.Registry, Store: w.store, Ref: loom.DefaultRef, Registry: shipment.Registry(), Temporal: w.fake,
		MemoryFile: w.memory, Secrets: keys, Connectors: func() (pirn.Connectors, error) { return cs, nil }}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return w, srv, keys
}

// TestSearch_FindsWhatTheUILists: GET /api/search finds, among what the
// pages list, runs (by commit, workflow or run ID), programs, skills (the
// ones waiting for review too), schedules, connectors and memories; each
// result says its kind, the page that shows it and the runes that matched.
// An empty query finds nothing. (Roadmap 12.4.)
func TestSearch_FindsWhatTheUILists(t *testing.T) {
	w, srv, _ := searchWorld(t)
	_, list, _ := w.call("GET", "/api/runs", nil)
	var lisbon map[string]any
	for _, r := range list["runs"].([]any) {
		if row := r.(map[string]any); strings.Contains(row["program"].(string), "Lisbon") {
			lisbon = row
		}
	}
	commit, wf, run := lisbon["commit"].(string), lisbon["workflowId"].(string), lisbon["runId"].(string)

	code, a, raw := searchAt(t, srv.URL, "lisb")
	if code != 200 || a.Query != "lisb" || len(a.Stopped) != 0 {
		t.Fatalf("lisb: %d %s", code, raw)
	}
	p := kinds(a, "program")
	if len(p) != 1 || p[0].Title != `(echo "tiles in Lisbon")` || !reflect.DeepEqual(p[0].Route, []string{"run", wf, run}) || marked(p[0].Title, p[0].Marks) != "Lisb" || p[0].At == "" {
		t.Errorf("lisb: programs %+v", p)
	}
	// The schedule's time zone isn't searched, only its name and program.
	if len(a.Results) != 1 {
		t.Errorf("lisb found more than the program: %s", raw)
	}

	// A run, by the start of its commit, by its workflow ID and by its run ID.
	for _, id := range []string{commit[:9], wf, run} {
		_, a, raw := searchAt(t, srv.URL, id)
		r := kinds(a, "run")
		if len(r) < 1 || r[0].Said || !strings.Contains(r[0].Title, id) || marked(r[0].Title, r[0].Marks) != id || r[0].Detail != `(echo "tiles in Lisbon")` || !reflect.DeepEqual(r[0].Route, []string{"run", wf, run}) {
			t.Errorf("%s: runs %s", id, raw)
		}
	}

	// A skill by its name, and by its description; one waiting for review
	// opens its review.
	_, a, raw = searchAt(t, srv.URL, "tile")
	if sk := kinds(a, "skill"); len(sk) != 1 || sk[0].Title != "tile-hunt" || !reflect.DeepEqual(sk[0].Route, []string{"skill", "tile-hunt"}) || !reflect.DeepEqual(sk[0].Marks, []int{0, 1, 2, 3}) {
		t.Errorf("tile: skills %s", raw)
	}
	if len(kinds(a, "program")) != 1 {
		t.Errorf("tile: no program %s", raw)
	}
	_, a, raw = searchAt(t, srv.URL, "says the w")
	if sk := kinds(a, "skill"); len(sk) != 2 || sk[0].Detail != "Says the weather." || marked(sk[0].Detail, sk[0].DetailMarks) != "Says the w" || len(sk[0].Marks) != 0 {
		t.Errorf("a description: %s", raw)
	}

	_, a, raw = searchAt(t, srv.URL, "wd")
	if sc := kinds(a, "schedule"); len(sc) != 1 || sc[0].Title != "weekday-digest" || !reflect.DeepEqual(sc[0].Marks, []int{0, 8}) || !reflect.DeepEqual(sc[0].Route, []string{"schedules"}) || sc[0].Detail != `(echo "the weekly digest")` {
		t.Errorf("wd: %s", raw)
	}
	_, a, raw = searchAt(t, srv.URL, "weekly dig")
	if sc := kinds(a, "schedule"); len(sc) != 1 || marked(sc[0].Detail, sc[0].DetailMarks) != "weekly dig" {
		t.Errorf("a schedule's program: %s", raw)
	}

	_, a, raw = searchAt(t, srv.URL, "maps")
	if c := kinds(a, "connector"); len(c) != 1 || c[0].Title != "maps" || c[0].Detail != "https://maps.example/mcp" || !reflect.DeepEqual(c[0].Route, []string{"connectors"}) {
		t.Errorf("maps: %s", raw)
	}
	_, a, raw = searchAt(t, srv.URL, "linear.example")
	if c := kinds(a, "connector"); len(c) != 1 || c[0].Title != "linear" || marked(c[0].Detail, c[0].DetailMarks) != "linear.example" {
		t.Errorf("a connector's address: %s", raw)
	}

	_, a, raw = searchAt(t, srv.URL, "veg")
	if m := kinds(a, "memory"); len(a.Results) != 1 || len(m) != 1 || m[0].Title != "Vegetarian." || !reflect.DeepEqual(m[0].Route, []string{"memory"}) || marked(m[0].Title, m[0].Marks) != "Veg" {
		t.Errorf("veg: %s", raw)
	}

	// Nothing typed, nothing found; letters scattered through a text aren't
	// a match (v…g…n is in "Vegetarian", but not as a word's start or a run).
	for _, q := range []string{"", "   ", "vgn", "zzzz"} {
		if code, a, raw := searchAt(t, srv.URL, q); code != 200 || a.Results == nil || len(a.Results) != 0 || !strings.Contains(raw, `"results":[]`) {
			t.Errorf("%q: %d %s", q, code, raw)
		}
	}
	// Another history has its own runs; a ref outside refs/loom/ is refused.
	if code, raw := get(t, srv.URL+"/api/search?q=lisb&ref=refs/loom/other"); code != 200 || !strings.Contains(raw, `"results":[]`) {
		t.Errorf("another history: %d %s", code, raw)
	}
	if code, _ := get(t, srv.URL+"/api/search?q=lisb&ref=refs/heads/main"); code != 400 {
		t.Errorf("a ref outside refs/loom/: %d", code)
	}
}

// get is a GET's status and body.
func get(t *testing.T, url string) (int, string) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

// noSchedules is a Temporal that can't list schedules.
type noSchedules struct{ *fakeTemporal }

func (noSchedules) Schedules(context.Context) ([]loom.Schedule, error) {
	return nil, fmt.Errorf("connection refused")
}

// TestInv_SearchRankingIsFixed: results come best match first (a name's
// start before letters inside it, an unbroken run before a jump), equal
// scores a title before a detail, then by kind in SearchKinds' order, then
// by title; and the same query
// over the same things gives byte for byte the same answer. (Roadmap
// 12.4.)
func TestInv_SearchRankingIsFixed(t *testing.T) {
	w, srv, _ := searchWorld(t)
	lib := &treadle.Library{Store: w.store}
	for i, name := range []string{"digest", "weekly", "news-digest", "indigestion"} {
		if _, err := lib.Add(context.Background(), skillFolder(name, "v1"), time.Unix(1700000200+int64(i), 0)); err != nil {
			t.Fatal(err)
		}
	}
	_, a, raw := searchAt(t, srv.URL, "digest")
	var got []string
	for _, r := range a.Results {
		got = append(got, r.Kind+" "+r.Title)
	}
	// "digest" whole and first; then at a word's start, equal scores in
	// kind order (skill, schedule, program) and by title; inside a word last.
	want := []string{"skill digest", "skill news-digest", "schedule weekday-digest", "skill indigestion"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("digest:\n got %q\nwant %q\n%s", got, want, raw)
	}
	for i := 1; i < len(a.Results); i++ {
		if a.Results[i].Score > a.Results[i-1].Score {
			t.Errorf("result %d scores more than the one before it: %s", i, raw)
		}
	}
	if a.Results[1].Score != a.Results[2].Score {
		t.Errorf("news-digest and weekday-digest match alike, so kind decides: %d, %d", a.Results[1].Score, a.Results[2].Score)
	}
	for _, q := range []string{"digest", "we", "e", "tile", "s"} {
		_, _, first := searchAt(t, srv.URL, q)
		for i := 0; i < 3; i++ {
			if _, _, again := searchAt(t, srv.URL, q); again != first {
				t.Fatalf("%q answered differently:\n%s\n%s", q, first, again)
			}
		}
		var a answer
		json.Unmarshal([]byte(first), &a)
		seen := map[string]bool{}
		for _, r := range a.Results {
			key := r.Kind + "\x00" + r.Title + "\x00" + strings.Join(r.Route, "/")
			if seen[key] {
				t.Errorf("%q lists %s twice", q, key)
			}
			seen[key] = true
			if !validMarks(r.Title, r.Marks) || !validMarks(r.Detail, r.DetailMarks) || !r.Said && ((len(r.Marks) == 0) == (len(r.DetailMarks) == 0) || r.Score <= 0) || len(r.Route) == 0 {
				t.Errorf("%q: a result that isn't well formed: %+v", q, r)
			}
		}
	}
}

// validMarks says whether marks are runes of text, rising.
func validMarks(text string, marks []int) bool {
	n := len([]rune(text))
	for i, m := range marks {
		if m < 0 || m >= n || i > 0 && m <= marks[i-1] {
			return false
		}
	}
	return true
}

// TestInv_SearchIsBounded: a query is at most MaxSearchQuery bytes; a
// search reads at most the records the runs list reads (ListLimit) and
// answers at most MaxSearchResults results; and it says, in "stopped",
// each time it stopped early. (Roadmap 12.4.)
func TestInv_SearchIsBounded(t *testing.T) {
	w := newWorld(t)
	if code, a, _ := searchAt(t, w.srv.URL, strings.Repeat("a", drawdown.MaxSearchQuery+1)); code != 400 || !strings.Contains(a.Error, "at most 200 bytes") {
		t.Errorf("a query over the bound: %d %+v", code, a)
	}
	if code, _, _ := searchAt(t, w.srv.URL, strings.Repeat("a", drawdown.MaxSearchQuery)); code != 200 {
		t.Errorf("a query at the bound: %d", code)
	}
	req, _ := http.NewRequest("GET", w.srv.URL+"/api/search?q=%ff%fe", nil)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 400 {
		t.Errorf("a query that isn't text: %v %v", res, err)
	}
	for i := 0; i < drawdown.ListLimit+5; i++ {
		w.submit(fmt.Sprintf(`(echo "%d")`, i))
	}
	code, a, raw := searchAt(t, w.srv.URL, "echo")
	if code != 200 || len(a.Results) != drawdown.MaxSearchResults {
		t.Fatalf("echo: %d, %d results", code, len(a.Results))
	}
	want := []string{
		fmt.Sprintf("Only the latest %d records of this history were searched.", drawdown.ListLimit),
		fmt.Sprintf("Only the first %d of %d results are listed.", drawdown.MaxSearchResults, drawdown.ListLimit),
	}
	if !reflect.DeepEqual(a.Stopped, want) {
		t.Errorf("stopped = %q, want %q", a.Stopped, want)
	}
	// The oldest five records are past the bound: never read, never found.
	for _, r := range a.Results {
		if r.Kind != "program" {
			t.Errorf("echo found %+v", r)
		}
	}
	// Its program isn't found; what its step said still is, since runs are
	// searched by what they said further back (loom.MaxSearchWalk).
	if _, a, _ := searchAt(t, w.srv.URL, `(echo "4")`); len(kinds(a, "program")) != 0 || len(a.Stopped) != 1 {
		t.Errorf("a record past the bound was found: %+v", a)
	}
	if _, a, _ := searchAt(t, w.srv.URL, `(echo "5")`); len(kinds(a, "program")) != 1 {
		t.Errorf("the oldest record within the bound wasn't found: %+v", a.Stopped)
	}
	if len(raw) > 64<<10 {
		t.Errorf("the answer is %d bytes", len(raw))
	}
}

// gitState is everything in a store a search could change: every ref and
// what it points to, and how many objects there are.
func gitState(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	for _, args := range [][]string{{"for-each-ref", "--format=%(refname) %(objectname)"}, {"count-objects", "-v"}} {
		out, err := exec.Command("git", append([]string{"--git-dir", dir}, args...)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.HasPrefix(line, "size") { // packing may change sizes, never counts
				b.WriteString(line + "\n")
			}
		}
	}
	return b.String()
}

// TestInv_SearchChangesNothing: searching moves no ref and writes no
// object to the store, leaves the memory file byte for byte (no memory is
// marked used), and never asks the keychain anything, though the
// connectors it lists have keys there. (Roadmap 12.4.)
func TestInv_SearchChangesNothing(t *testing.T) {
	w, srv, keys := searchWorld(t)
	before, memory := gitState(t, w.store.Dir()), readFile(t, w.memory)
	info, err := os.Stat(w.memory)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(before, "refs/loom/runs") || !strings.Contains(before, "refs/treadle/skills/weather") {
		t.Fatalf("the store has no runs or skills to change: %s", before)
	}
	n := 0
	for _, q := range []string{"lisb", "tile", "wd", "maps", "MAPS_KEY", "veg", "LIS", "weather", "e", "sk-secret", strings.Repeat("x", drawdown.MaxSearchQuery), "refs/loom"} {
		for i := 0; i < 2; i++ {
			code, a, raw := searchAt(t, srv.URL, q)
			if code != 200 {
				t.Fatalf("%q: %d %s", q, code, raw)
			}
			n += len(a.Results)
			if listed := fmt.Sprint(a.Results, a.Stopped); strings.Contains(listed, "sk-secret-value") || strings.Contains(listed, "MAPS_KEY") {
				t.Errorf("%q: the answer holds a key or its name: %s", q, raw)
			}
		}
	}
	if n < 10 {
		t.Fatalf("the searches found only %d things: the check would be vacuous", n)
	}
	if after := gitState(t, w.store.Dir()); after != before {
		t.Errorf("searching changed the store:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if after := readFile(t, w.memory); after != memory {
		t.Errorf("searching changed the memory file:\n%s\n%s", memory, after)
	}
	if now, err := os.Stat(w.memory); err != nil || !now.ModTime().Equal(info.ModTime()) {
		t.Errorf("searching rewrote the memory file: %v %v", now, err)
	}
	if got := keys.asked.Load(); got != 0 {
		t.Errorf("searching asked the keychain %d times", got)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestInv_SearchKeepsMemoryToThisMachine: what heedle remembers is found
// only by a search from this machine, as it is shown only there: not
// through a proxy, not on a server given -hosts; everything else is found
// as before. And a search is refused to another site's page and to a
// rebound name, as every request is. (Roadmap 12.4.)
func TestInv_SearchKeepsMemoryToThisMachine(t *testing.T) {
	w, srv, _ := searchWorld(t)
	if _, a, raw := searchAt(t, srv.URL, "veg"); len(kinds(a, "memory")) != 1 {
		t.Fatalf("this machine doesn't find its memory: %s", raw)
	}
	lib := &treadle.Library{Store: w.store}
	hosts := httptest.NewServer((&drawdown.Server{Skills: lib, Store: w.store, Ref: loom.DefaultRef, Registry: shipment.Registry(), Temporal: w.fake,
		MemoryFile: w.memory, Hosts: []string{"heedle.example"}}).Handler())
	defer hosts.Close()
	for name, ask := range map[string]func(q string) (int, answer, string){
		"through a proxy":    func(q string) (int, answer, string) { return searchAt(t, srv.URL, q, "X-Forwarded-For", "203.0.113.9") },
		"forwarded":          func(q string) (int, answer, string) { return searchAt(t, srv.URL, q, "Forwarded", "for=203.0.113.9") },
		"a server with host": func(q string) (int, answer, string) { return searchAt(t, hosts.URL, q) },
	} {
		for _, q := range []string{"veg", "Vegetarian.", "home airport", "LIS", "a", "e"} {
			code, a, raw := ask(q)
			if listed := fmt.Sprint(a.Results, a.Stopped); code != 200 || len(kinds(a, "memory")) != 0 || strings.Contains(listed, "Vegetarian") || strings.Contains(listed, "airport") {
				t.Errorf("%s, %q: %d %s", name, q, code, raw)
			}
		}
		// The rest is found as from here.
		if _, a, raw := ask("tile"); len(kinds(a, "skill")) != 1 || len(kinds(a, "program")) != 1 {
			t.Errorf("%s: tile %s", name, raw)
		}
	}
	// Another site's page, and a name rebound to this machine.
	if code, _, _ := searchAt(t, srv.URL, "veg", "Origin", "https://evil.example"); code != 403 {
		t.Errorf("cross-origin search: %d", code)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/api/search?q=veg", nil)
	req.Host = "evil.example"
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 403 {
		t.Errorf("a rebound name: %v %v", res, err)
	}
}

// TestSearch_SaysWhatItCouldntSearch: with Temporal down, schedules aren't
// searched and the answer says so, still finding the rest; a connectors
// file that fails its check, or a memory file that can't be read, is said
// the same way, without the file's words.
func TestSearch_SaysWhatItCouldntSearch(t *testing.T) {
	w := newWorld(t)
	w.submit(`(echo "tiles in Lisbon")`)
	os.WriteFile(w.memory, []byte(`[{"id":"m000000000001","text":"Vegetarian."} trailing`), 0o600)
	s := &drawdown.Server{Store: w.store, Ref: loom.DefaultRef, Registry: shipment.Registry(), Temporal: noSchedules{w.fake}, MemoryFile: w.memory,
		Connectors: func() (pirn.Connectors, error) { return nil, fmt.Errorf("connectors.json: line 3: no name") }}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	code, a, raw := searchAt(t, srv.URL, "lisb")
	if code != 200 || len(kinds(a, "program")) != 1 || len(a.Stopped) != 3 ||
		a.Stopped[0] != "Schedules weren't searched: Temporal: connection refused" ||
		a.Stopped[1] != "Connectors weren't searched: connectors.json: line 3: no name" ||
		a.Stopped[2] != "What heedle remembers wasn't searched: its file can't be read (the Memory page says why)." || strings.Contains(raw, "Vegetarian") {
		t.Errorf("%d %s", code, raw)
	}
}

// TestSearch_FindsRunsByWhatTheirStepsSaid: after what matched by name, a
// search lists the runs whose steps said the query's words (loom.Search):
// each with the step, a line of what it said with those words marked, its
// program and its page; a run found by its ID isn't listed again.
// (Roadmap 12.4.)
func TestSearch_FindsRunsByWhatTheirStepsSaid(t *testing.T) {
	w, srv, _ := searchWorld(t)
	_, a, raw := searchAt(t, srv.URL, "Maintenance until friday")
	if len(a.Results) != 1 {
		t.Fatalf("maintenance: %s", raw)
	}
	r := a.Results[0]
	if r.Kind != "run" || !r.Said || r.Step != "n2" || r.Title != "factory: delay: Factory line 2 is down for maintenance until Friday." ||
		marked(r.Title, r.Marks) != "maintenanceuntilFriday" || !strings.HasPrefix(r.Detail, "(pipe (par (source") || len(r.Route) != 3 || r.Route[0] != "run" || r.At == "" {
		t.Errorf("maintenance: %+v", r)
	}
	// By name first, then by what was said.
	_, a, raw = searchAt(t, srv.URL, "weather")
	if len(a.Results) != 4 || a.Results[0].Kind != "skill" || a.Results[0].Title != "weather" || a.Results[1].Kind != "program" || a.Results[2].Title != "tile-hunt" ||
		!a.Results[3].Said || a.Results[3].Step != "n0" || marked(a.Results[3].Title, a.Results[3].Marks) != "weather" {
		t.Errorf("weather: %s", raw)
	}
	// The run's own ID finds it once, as a run by its ID.
	_, list, _ := w.call("GET", "/api/runs", nil)
	for _, row := range list["runs"].([]any) {
		id := row.(map[string]any)["runId"].(string)
		_, a, raw := searchAt(t, srv.URL, id)
		n := 0
		for _, r := range kinds(a, "run") {
			if r.Route[2] == id {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s lists its run %d times: %s", id, n, raw)
		}
	}
}
