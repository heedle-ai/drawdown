package drawdown_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heedle-ai/drawdown"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/loom/examples/hello/shipment"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
	"github.com/heedle-ai/treadle"
	"github.com/heedle-ai/warp"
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

// noSchedules, a Temporal that can't list its schedules, is estimates_test.go's:
// roadmap 12.4 and 12.5 each wrote the same one.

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

// importRuns records n runs on top of ref in one git process (git
// fast-import), as loom lays a record out: program.draft, outputs/n0 and
// the workflow's and run's trailers, run i an hour after run i-1.
// (Recording through loom costs a dozen git processes a run.)
func importRuns(t *testing.T, dir, ref, workflow string, n int, program string, said func(i int) string) {
	t.Helper()
	var in bytes.Buffer
	for i := 0; i < n; i++ {
		msg := fmt.Sprintf("run\n\n%s: %s\n%s: imported-%d\n", loom.TrailerWorkflow, workflow, loom.TrailerRun, i)
		fmt.Fprintf(&in, "commit %s\nmark :%d\ncommitter loom <loom@heedle.ai> %d +0000\ndata %d\n%s\n", ref, i+1, 1800000000+3600*i, len(msg), msg)
		if i == 0 {
			fmt.Fprintf(&in, "from %s^0\n", ref)
		} else {
			fmt.Fprintf(&in, "from :%d\n", i)
		}
		out := said(i)
		fmt.Fprintf(&in, "deleteall\nM 100644 inline program.draft\ndata %d\n%s\nM 100644 inline outputs/n0\ndata %d\n%s\n", len(program), program, len(out), out)
	}
	cmd := exec.Command("git", "--git-dir", dir, "fast-import", "--quiet")
	cmd.Stdin = &in
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import: %v\n%s", err, out)
	}
}

// noGrep is a store whose git can't search.
type noGrep struct{ drawdown.History }

func (noGrep) Grep(context.Context, []warp.ID, []string, []string) ([]warp.ID, int, error) {
	return nil, 0, errors.New("git grep: signal: killed")
}

// TestInv_SearchAnswersWhenRunsCantBeRanked: a history where every run
// repeats one output (a schedule that fetches the same 40 KiB page 450
// times: one blob in the store) is still searched: the answer is 200, with
// what was found by name, the runs that said the words, and a sentence
// saying where the search of what steps said stopped. And if that search
// fails outright, the answer says so in a sentence and keeps the rest:
// never a 500 for every query because one kind of result couldn't be had.
// (Review of roadmap 12, A1.)
func TestInv_SearchAnswersWhenRunsCantBeRanked(t *testing.T) {
	w, srv, _ := searchWorld(t)
	page := strings.Repeat("the weather in lisbon today ", (40<<10)/28)
	importRuns(t, w.store.Dir(), loom.DefaultRef, "wf-watch", 450, `(echo "watch the page")`, func(int) string { return page })
	for _, q := range []string{"weather", "tile-hunt", "lisbon today"} {
		code, a, raw := searchAt(t, srv.URL, q)
		if code != 200 || q != "lisbon today" && len(kinds(a, "skill")) == 0 {
			t.Fatalf("%q after 450 runs of one page: %d %.300s", q, code, raw)
		}
		said, stopped := 0, 0
		for _, r := range a.Results {
			if r.Said && r.Route[1] == "wf-watch" {
				said++
			}
		}
		for _, why := range a.Stopped {
			if strings.HasSuffix(why, "records were searched: they hold the 8 MiB a search reads.") {
				stopped++
			}
		}
		if (q != "tile-hunt") != (said > 0) || (q != "tile-hunt") != (stopped == 1) {
			t.Errorf("%q: %d runs by what they said, stopped %q", q, said, a.Stopped)
		}
	}
	// A search of what steps said that fails is a sentence, not a 500.
	lib := &treadle.Library{Store: w.store}
	broken := &drawdown.Server{Skills: lib, Commands: shipment.Registry, Store: noGrep{w.store}, Ref: loom.DefaultRef, Registry: shipment.Registry(), Temporal: w.fake}
	bsrv := httptest.NewServer(broken.Handler())
	defer bsrv.Close()
	code, a, raw := searchAt(t, bsrv.URL, "weather")
	if code != 200 || len(kinds(a, "skill")) == 0 || !slices.Contains(a.Stopped, "Runs weren't searched by what their steps said: git grep: signal: killed") {
		t.Errorf("with a search that fails: %d %.400s", code, raw)
	}
	for _, r := range a.Results {
		if r.Said {
			t.Errorf("a run by what it said, from a search that failed: %+v", r)
		}
	}
}

// TestInv_SearchListsARunOnceAndSeesNewSkills: a run that a query finds
// both by its ID and by what a step said is listed once, as the run by
// its ID; a merge is never listed as a run, by its ID or by what its first
// parent's steps said; and a skill added after a search is found by the next one (the
// skills a server keeps between searches are read again when one of
// treadle's refs has moved). (Review of roadmap 12, A2: each of these rules
// could be removed with every test passing.)
func TestInv_SearchListsARunOnceAndSeesNewSkills(t *testing.T) {
	w, srv, _ := searchWorld(t)
	ctx := context.Background()
	// A step that says its own run's ID.
	prog := `(echo "which run")`
	p, err := loom.Compile(ctx, shipment.Registry(), prog)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&loom.Recorder{Store: w.store}).Record(ctx, loom.RecordInput{Program: prog, Plan: p, Result: plan.Result{Outputs: map[string]string{"n0": "this is run selfsame-7 speaking"}},
		Ref: loom.DefaultRef, WorkflowID: "wf-self", RunID: "selfsame-7", At: time.Unix(1800000000, 0)}); err != nil {
		t.Fatal(err)
	}
	// By what it said alone, it is found as said.
	_, a, raw := searchAt(t, srv.URL, "speaking")
	if rs := kinds(a, "run"); len(rs) != 1 || !rs[0].Said || rs[0].Route[2] != "selfsame-7" {
		t.Fatalf("speaking: %s", raw)
	}
	// By its ID, which its step also said: once, by its ID.
	_, a, raw = searchAt(t, srv.URL, "selfsame-7")
	if rs := kinds(a, "run"); len(rs) != 1 || rs[0].Said || rs[0].Title != "selfsame-7" || rs[0].Route[1] != "wf-self" {
		t.Errorf("selfsame-7 lists %d runs: %s", len(rs), raw)
	}
	// A merge is no run of its own: its record holds its first parent's
	// run again under the merge's own IDs, and no search lists it, by its
	// ID or by what its steps said.
	rec := &loom.Recorder{Store: w.store}
	head, _, err := w.store.Resolve(ctx, loom.DefaultRef)
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Branch(ctx, loom.BranchRecordInput{To: "refs/loom/side", At: head}); err != nil {
		t.Fatal(err)
	}
	for ref, run := range map[string]string{"refs/loom/side": "side-1", loom.DefaultRef: "main-2"} {
		src := fmt.Sprintf("(echo %q)", run)
		if _, err := rec.Record(ctx, loom.RecordInput{Program: src, Plan: must(loom.Compile(ctx, shipment.Registry(), src)), Result: plan.Result{Outputs: map[string]string{"n0": "a gondola passes"}},
			Ref: ref, WorkflowID: "wf-" + run, RunID: run, At: time.Unix(1800000100, 0)}); err != nil {
			t.Fatal(err)
		}
	}
	side, _, _ := w.store.Resolve(ctx, "refs/loom/side")
	if m, err := rec.Merge(ctx, loom.MergeRecordInput{Into: loom.DefaultRef, Theirs: side, WorkflowID: "wf-joining", RunID: "joining-3", At: time.Unix(1800000200, 0)}); err != nil || m.Kind != loom.MergeCommitted {
		t.Fatalf("merge: %+v %v", m, err)
	}
	for _, q := range []string{"joining-3", "wf-joining"} {
		if _, a, raw := searchAt(t, srv.URL, q); len(kinds(a, "run")) != 0 {
			t.Errorf("%s lists the merge as a run: %s", q, raw)
		}
	}
	_, a, raw = searchAt(t, srv.URL, "gondola")
	if rs := kinds(a, "run"); len(rs) != 1 || rs[0].Route[2] != "main-2" {
		t.Errorf("gondola: want the one run on this history that said it, never the merge: %s", raw)
	}
	// A skill added between two searches.
	if _, a, raw := searchAt(t, srv.URL, "harbour"); len(kinds(a, "skill")) != 0 {
		t.Fatalf("harbour, before: %s", raw)
	}
	if _, err := (&treadle.Library{Store: w.store}).Add(ctx, skillFolder("harbour-watch", "v1"), time.Unix(1700000200, 0)); err != nil {
		t.Fatal(err)
	}
	if _, a, raw := searchAt(t, srv.URL, "harbour"); len(kinds(a, "skill")) != 1 || kinds(a, "skill")[0].Title != "harbour-watch" {
		t.Errorf("harbour, after the skill was added: %s", raw)
	}
}
