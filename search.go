package drawdown

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/sley"
	"github.com/heedle-ai/treadle"
)

// Find anything (roadmap 12.4): the palette. GET /api/search?q= finds, as
// you type, among what the UI already lists: runs and their programs (the
// records the runs list reads), skills, schedules, connectors and, on this
// machine, memories. Matching and ranking are sley's Score, here in Go, so
// the order is tested. After them come the runs whose steps said the
// query's words (loom.Search). It only reads: the store through History, which
// can't write, Temporal's list of schedules, the connectors file and the
// memory file as they are. It never asks the keychain anything.

const (
	// MaxSearchQuery bounds a query, in bytes.
	MaxSearchQuery = 200
	// MaxSearchResults bounds how many results one search answers with.
	MaxSearchResults = 50
	// maxSearchText is how much of a title or a detail is matched and
	// sent, in runes: a palette row is a line or two.
	maxSearchText = 300
	// searchSchedulesFor is how long a search's list of schedules is kept:
	// a query typed letter by letter asks Temporal once, not once a letter.
	searchSchedulesFor = 5 * time.Second
)

// SearchKinds are the kinds of thing a search finds, in the order equally
// good matches are listed.
var SearchKinds = []string{"skill", "schedule", "program", "run", "connector", "memory"}

// searchResult is one thing a search found.
type searchResult struct {
	Kind string `json:"kind"` // one of SearchKinds
	// Title is what matched, or what the thing is called; Detail says more.
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	// Route is the page that shows it: the segments of its #/ link.
	Route []string `json:"route"`
	// Said marks a run found by what it said: Title is then a line of a
	// step's output, and Step that step's node ("" if its program said it).
	Said bool   `json:"said,omitempty"`
	Step string `json:"step,omitempty"`
	// At is when a run was recorded (a program: its latest run).
	At    *time.Time `json:"at,omitempty"`
	Score int        `json:"score"`
	// Marks are the runes of Title the query matched, by index, rising;
	// DetailMarks those of Detail, when it was the detail that matched.
	Marks       []int `json:"marks,omitempty"`
	DetailMarks []int `json:"detailMarks,omitempty"`
}

// searchAnswer is what GET /api/search answers.
type searchAnswer struct {
	Query   string         `json:"query"`
	Results []searchResult `json:"results"`
	// Stopped says, a sentence each, where the search stopped early or
	// what it couldn't look at: more records than it reads, more matches
	// than it lists, schedules Temporal didn't give.
	Stopped []string `json:"stopped,omitempty"`
}

// candidate is one thing a search may find. The best match among titles
// becomes the result's title (a run has three: its commit, workflow and
// run IDs); failing that, detail is matched if matchDetail says so.
type candidate struct {
	kind        string
	titles      []string
	detail      string
	matchDetail bool
	route       []string
	at          *time.Time
}

// searchState is what a server keeps between searches: the skills, until
// one of their refs moves, and the schedules, for searchSchedulesFor.
type searchState struct {
	mu           sync.Mutex
	skillsKey    string
	skills       []candidate
	skillsOK     bool
	schedules    []candidate
	schedulesErr string
	schedulesAt  time.Time
	runs         loom.SearchCache // which files each record holds
}

// search is GET /api/search?q=&ref=.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	raw := r.URL.Query().Get("q")
	if len(raw) > MaxSearchQuery || !utf8.ValidString(raw) {
		writeJSON(w, http.StatusBadRequest, apiError{Error: fmt.Sprintf("a search is at most %d bytes of text", MaxSearchQuery)})
		return
	}
	ref, err := s.ref(ctx, r.URL.Query().Get("ref"))
	if badRef(w, err) {
		return
	}
	ans := searchAnswer{Query: strings.TrimSpace(raw), Results: []searchResult{}}
	if ans.Query == "" {
		writeJSON(w, http.StatusOK, ans)
		return
	}
	// What heedle remembers is searched only from this machine, as it is
	// shown only there (review 47).
	cands, stopped, err := s.searchable(ctx, ref, fromThisMachine(r, s.Hosts))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	results := rankSearch(ans.Query, cands)
	// Then the runs whose steps said the query's words (loom.Search, in which
	// git finds the records that hold them and sley's Rank orders those; their
	// programs are searched above): each run once, one already found by its
	// ID as it was.
	// If that search fails, the answer says so and keeps what was found by
	// name: one kind of result never costs the others (review of roadmap
	// 12, A1).
	said, err := loom.Search(ctx, s.Store, ref, ans.Query, loom.SearchOptions{Cache: &s.finding.runs, StepsOnly: true})
	if err != nil {
		said = loom.Found{}
		stopped = append(stopped, "Runs weren't searched by what their steps said: "+oneLine(err.Error()))
	}
	listed := map[string]bool{}
	for _, r := range results {
		if r.Kind == "run" {
			listed[strings.Join(r.Route, "/")] = true
		}
	}
	for _, h := range said.Hits {
		at, route := h.At, []string{"run", h.Workflow, h.Run}
		if listed[strings.Join(route, "/")] {
			continue
		}
		title := oneLine(h.Said)
		results = append(results, searchResult{Kind: "run", Title: title, Detail: oneLine(h.Program), Said: true, Step: h.Step, Route: route, At: &at, Marks: wordMarks(title, ans.Query)})
	}
	for _, why := range said.Stopped {
		if !slices.Contains(stopped, why) {
			stopped = append(stopped, why)
		}
	}
	if len(results) > MaxSearchResults {
		stopped = append(stopped, fmt.Sprintf("Only the first %d of %d results are listed.", MaxSearchResults, len(results)))
		results = results[:MaxSearchResults]
	}
	ans.Results, ans.Stopped = append(ans.Results, results...), stopped
	writeJSON(w, http.StatusOK, ans)
}

// rankSearch matches every candidate against query and orders what
// matched: best score first, then a match in a title before one in a
// detail, then by kind in SearchKinds' order, then by title and route, so the same things and the same query always give the
// same list.
func rankSearch(query string, cands []candidate) []searchResult {
	order := map[string]int{}
	for i, k := range SearchKinds {
		order[k] = i
	}
	var out []searchResult
	for _, c := range cands {
		res := searchResult{Kind: c.kind, Detail: c.detail, Route: c.route, At: c.at}
		for _, t := range c.titles {
			if score, marks := matchSearch(query, t); score > res.Score {
				res.Title, res.Score, res.Marks = t, score, marks
			}
		}
		if res.Score == 0 && c.matchDetail {
			res.Score, res.DetailMarks = matchSearch(query, c.detail)
			res.Title = c.titles[0]
		}
		if res.Score > 0 {
			out = append(out, res)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Score != b.Score:
			return a.Score > b.Score
		case (len(a.Marks) > 0) != (len(b.Marks) > 0):
			return len(a.Marks) > 0 // a title that matched before a detail
		case a.Kind != b.Kind:
			return order[a.Kind] < order[b.Kind]
		case a.Title != b.Title:
			return a.Title < b.Title
		}
		return strings.Join(a.Route, "/") < strings.Join(b.Route, "/")
	})
	return out
}

// matchSearch is sley.Score of query in text, kept only when the match is
// tight: after its first rune, each matched rune follows the one before
// it or starts a word. So "lisb" finds Lisbon and "wd" weekday-digest,
// but letters scattered through a long text find nothing. marks are the
// runes of text matched.
func matchSearch(query, text string) (score int, marks []int) {
	score, marks = sley.Score(query, text)
	if score <= 0 {
		return 0, nil
	}
	runes := []rune(text)
	for i := 1; i < len(marks); i++ {
		if j := marks[i]; j != marks[i-1]+1 && !startsWord(runes, j) {
			return 0, nil
		}
	}
	return score, marks
}

// startsWord says whether the rune at j starts a word of runes: the first
// rune, one after something that isn't a letter or a digit, or a capital
// after a small letter.
func startsWord(runes []rune, j int) bool {
	if j <= 0 || j >= len(runes) {
		return j == 0
	}
	prev := runes[j-1]
	return !unicode.IsLetter(prev) && !unicode.IsDigit(prev) || unicode.IsLower(prev) && unicode.IsUpper(runes[j])
}

// wordMarks are the runes of text in its words that are words of query,
// ignoring case: what a search of what steps said marks.
func wordMarks(text, query string) []int {
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	want := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !isWord(r) }) {
		want[w] = true
	}
	var marks []int
	runes := []rune(text)
	for i := 0; i < len(runes); {
		j := i
		for j < len(runes) && isWord(runes[j]) {
			j++
		}
		if j > i && want[strings.ToLower(string(runes[i:j]))] {
			for k := i; k < j; k++ {
				marks = append(marks, k)
			}
		}
		i = max(j, i+1)
	}
	return marks
}

// oneLine is text on one line, its runs of white space each one space, at
// most maxSearchText runes.
func oneLine(text string) string {
	line := strings.Join(strings.Fields(strings.ToValidUTF8(text, "�")), " ")
	if r := []rune(line); len(r) > maxSearchText {
		line = string(r[:maxSearchText])
	}
	return line
}

// searchable is everything a search looks through: for ref's history, the
// runs the runs list reads and their programs; the skills; the schedules;
// the connectors; and, with memories, what heedle remembers. stopped says
// what it couldn't look at.
func (s *Server) searchable(ctx context.Context, ref string, memories bool) (cands []candidate, stopped []string, err error) {
	recs, more, err := s.searchRecords(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	cands = append(cands, recs...)
	if more {
		stopped = append(stopped, fmt.Sprintf("Only the latest %d records of this history were searched.", ListLimit))
	}
	skills, err := s.searchSkills(ctx)
	if err != nil {
		return nil, nil, err
	}
	cands = append(cands, skills...)
	schedules, why := s.searchSchedules(ctx)
	cands = append(cands, schedules...)
	if why != "" {
		stopped = append(stopped, "Schedules weren't searched: Temporal: "+why)
	}
	if s.Connectors != nil {
		// A file that fails its check offers no connector (review 27).
		// Only the file is read: a connector's keys are never looked up.
		cs, err := s.Connectors()
		if err != nil {
			stopped = append(stopped, "Connectors weren't searched: "+err.Error())
		}
		for _, c := range cs {
			detail := c.URL
			if detail == "" {
				detail = c.Image
			}
			if detail == "" {
				detail = strings.Join(c.Command, " ")
			}
			cands = append(cands, candidate{kind: "connector", titles: []string{oneLine(c.Name)}, detail: oneLine(detail), matchDetail: true, route: []string{"connectors"}})
		}
	}
	if memories && s.MemoryFile != "" {
		ms, err := loom.ReadMemoryAsIs(s.MemoryFile)
		if err != nil {
			// Why is the Memory page's to say: the error may quote the file.
			stopped = append(stopped, "What heedle remembers wasn't searched: its file can't be read (the Memory page says why).")
		}
		for _, m := range ms {
			if t := oneLine(m.Text); t != "" {
				cands = append(cands, candidate{kind: "memory", titles: []string{t}, route: []string{"memory"}})
			}
		}
	}
	return cands, stopped, nil
}

// searchRecords are the runs on ref among the latest ListLimit records,
// as the runs list reads them: each run, found by its commit, workflow or
// run ID, and each program among them once, with its latest run. more
// says the history has older records that weren't read.
func (s *Server) searchRecords(ctx context.Context, ref string) (cands []candidate, more bool, err error) {
	head, ok, err := s.Store.Resolve(ctx, ref)
	if err != nil || !ok {
		return nil, false, err
	}
	recs, err := s.Store.Log(ctx, head, ListLimit)
	if err != nil {
		return nil, false, err
	}
	seen := map[string]bool{}
	for _, c := range recs {
		wf, run := trailer(c, loom.TrailerWorkflow), trailer(c, loom.TrailerRun)
		if wf == "" || run == "" || trailer(c, loom.TrailerMerge) != "" {
			continue // a merge's files are its first parent's run, listed in its own right
		}
		program, at, route := oneLine(s.program(ctx, c.Tree)), c.Time, []string{"run", wf, run}
		cands = append(cands, candidate{kind: "run", titles: []string{string(c.ID), wf, run}, detail: program, route: route, at: &at})
		if program != "" && !seen[program] {
			seen[program] = true
			cands = append(cands, candidate{kind: "program", titles: []string{program}, route: route, at: &at})
		}
	}
	return cands, len(recs) == ListLimit && len(recs[len(recs)-1].Parents) > 0, nil
}

// searchSkills are the skills the Skills page lists: the newest version of
// each, and the imports waiting for review. They are read again only when
// one of treadle's refs has moved (one git process to tell), as the
// commands are (review 18).
func (s *Server) searchSkills(ctx context.Context) ([]candidate, error) {
	if s.Skills == nil {
		return nil, nil
	}
	refs, err := s.Store.Refs(ctx, strings.TrimSuffix(treadle.RefPrefix, "skills/"))
	if err != nil {
		return nil, err
	}
	var key strings.Builder
	for _, r := range refs {
		fmt.Fprintf(&key, "%s %s\n", r.Name, r.Commit)
	}
	s.finding.mu.Lock()
	defer s.finding.mu.Unlock()
	if s.finding.skillsOK && s.finding.skillsKey == key.String() {
		return s.finding.skills, nil
	}
	var cands []candidate
	list, _, err := s.Skills.Skills(ctx)
	if err != nil {
		return nil, err
	}
	for _, sk := range list {
		cands = append(cands, candidate{kind: "skill", titles: []string{sk.Name}, detail: oneLine(sk.Description), matchDetail: true, route: []string{"skill", sk.Name}})
	}
	pending, _, err := s.Skills.Pending(ctx)
	if err != nil {
		return nil, err
	}
	for _, sk := range pending {
		cands = append(cands, candidate{kind: "skill", titles: []string{sk.Name}, detail: oneLine("Waiting for review. " + sk.Description), matchDetail: true, route: []string{"review", sk.Name}})
	}
	s.finding.skills, s.finding.skillsKey, s.finding.skillsOK = cands, key.String(), true
	return cands, nil
}

// searchSchedules are loom's schedules, as the Schedules page lists them,
// asked of Temporal at most once every searchSchedulesFor; why says why
// Temporal didn't give them.
func (s *Server) searchSchedules(ctx context.Context) (cands []candidate, why string) {
	s.finding.mu.Lock()
	defer s.finding.mu.Unlock()
	if !s.finding.schedulesAt.IsZero() && time.Since(s.finding.schedulesAt) < searchSchedulesFor {
		return s.finding.schedules, s.finding.schedulesErr
	}
	tctx, cancel := context.WithTimeout(ctx, temporalTimeout)
	defer cancel()
	ss, err := s.Temporal.Schedules(tctx)
	if err != nil {
		why = err.Error()
	}
	for _, sc := range ss {
		cands = append(cands, candidate{kind: "schedule", titles: []string{sc.Name}, detail: oneLine(sc.Program), matchDetail: true, route: []string{"schedules"}})
	}
	if ctx.Err() == nil { // an answer cut short by the request's own end isn't kept
		s.finding.schedules, s.finding.schedulesErr, s.finding.schedulesAt = cands, why, time.Now()
	}
	return cands, why
}
