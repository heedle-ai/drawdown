package drawdown

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/reed"
)

// fakeWheel is a step's browser a person drives, keeping what reached it;
// with taking set it is a running step instead, whose wheel a person may
// ask for (roadmap 12.3).
type fakeWheel struct {
	keys    []string
	clicks  [][2]int
	handed  bool
	waiting bool
	taking  *pirn.Taking
}

func (f *fakeWheel) Click(x, y int) error {
	if !f.waiting {
		return pirn.ErrNotWaiting
	}
	if _, err := reed.ClickJS(x, y); err != nil {
		return err
	}
	f.clicks = append(f.clicks, [2]int{x, y})
	return nil
}
func (f *fakeWheel) Key(k string) error {
	if !f.waiting {
		return pirn.ErrNotWaiting
	}
	if !reed.IsKey(k) {
		return reed.ErrInvalid
	}
	f.keys = append(f.keys, k)
	return nil
}
func (f *fakeWheel) Frame() reed.Frame {
	return reed.Frame{URL: "https://forms.example.org/x", JPEG: []byte{0xff, 0xd8, 0xff}}
}
func (f *fakeWheel) HandBack() { f.handed, f.waiting = true, false }

type fakeWheels map[string]*fakeWheel

func (m fakeWheels) Wheel(id string) (Wheel, bool) {
	w, ok := m[id]
	if !ok || !w.waiting {
		return nil, false
	}
	return w, true
}

func (m fakeWheels) Take(id string) error {
	w, ok := m[id]
	switch {
	case !ok || w.taking == nil:
		return pirn.ErrNotRunning
	case w.taking.Left == 0:
		return pirn.ErrTakenTooOften
	}
	w.taking.Asked = true
	return nil
}

func (m fakeWheels) Taking(id string) (pirn.Taking, bool) {
	w, ok := m[id]
	if !ok || w.taking == nil {
		return pirn.Taking{}, false
	}
	return *w.taking, true
}

// TestInv_WheelOnlyFromHereWhileWaiting: a person's clicks and keys reach
// a step's browser only from a request on this machine (not one another
// host or a proxy passes on, nor one another site makes), only while that
// step waits for a person here, and only as one click or one key; and
// what they typed is in no answer and no log (roadmap 9.10).
func TestInv_WheelOnlyFromHereWhileWaiting(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	fw := &fakeWheel{waiting: true}
	s := &Server{Wheels: fakeWheels{id: fw}}
	h := s.Handler()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	var answers strings.Builder
	call := func(method, path, body, remote string, headers ...string) int {
		r := httptest.NewRequest(method, "http://127.0.0.1:8090"+path, strings.NewReader(body))
		r.RemoteAddr = remote
		r.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(headers); i += 2 {
			if headers[i] == "Host" {
				r.Host = headers[i+1]
			}
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		answers.WriteString(w.Body.String())
		return w.Code
	}
	const here, there = "127.0.0.1:50000", "100.64.0.7:50000"
	in := "/api/wheel/" + id + "/input"
	for name, c := range map[string]struct {
		remote  string
		headers []string
	}{
		"another host":     {there, nil},
		"through a proxy":  {here, []string{"X-Forwarded-For", "100.64.0.7"}},
		"another site":     {here, []string{"Sec-Fetch-Site", "cross-site"}},
		"another origin":   {here, []string{"Origin", "https://evil.example"}},
		"forwarded header": {here, []string{"Forwarded", "for=100.64.0.7"}},
	} {
		if code := call("POST", in, `{"key":"s"}`, c.remote, c.headers...); code != 403 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code := call("GET", "/api/wheel/"+id+"/frame", "", there); code != 403 {
		t.Errorf("a frame to another host: %d", code)
	}
	// Review 52: a page on another port of this machine, or a name
	// rebound to it, is another site.
	for name, c := range map[string]struct {
		remote  string
		headers []string
	}{
		"another port":            {here, []string{"Origin", "http://127.0.0.1:9999", "Sec-Fetch-Site", "same-site"}},
		"localhost, another port": {"[::1]:50000", []string{"Origin", "http://localhost:9999"}},
		"a rebound name":          {here, []string{"Host", "evil.example:8090"}},
	} {
		if code := call("POST", in, `{"key":"s"}`, c.remote, c.headers...); code < 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if len(fw.keys) != 0 {
		t.Fatalf("a key from another site reached the browser: %v", fw.keys)
	}
	for _, remote := range []string{"[::1]:50000", "[::ffff:127.0.0.1]:50000"} {
		if code := call("POST", in, `{"key":"s"}`, remote); code != 204 {
			t.Errorf("a key from this machine, %s: %d", remote, code)
		}
	}
	fw.keys = nil
	for _, k := range strings.Split("hunter2", "") {
		if code := call("POST", in, `{"key":"`+k+`"}`, here); code != 204 {
			t.Fatalf("a key from here: %d", code)
		}
	}
	if code := call("POST", in, `{"x":10,"y":20}`, here); code != 204 || len(fw.clicks) != 1 {
		t.Errorf("a click: %d %v", code, fw.clicks)
	}
	for _, bad := range []string{`{"x":10}`, `{"x":1,"y":2,"key":"a"}`, `{}`, `{"key":"Control+a"}`, `{"x":99999,"y":1}`, `{"key":"a","extra":1}`} {
		if code := call("POST", in, bad, here); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if code := call("GET", "/api/wheel/"+id+"/frame", "", here); code != 200 {
		t.Errorf("frame: %d", code)
	}
	if code := call("POST", "/api/wheel/"+strings.Repeat("f", 32)+"/input", `{"key":"a"}`, here); code != 409 {
		t.Errorf("a step not waiting: %d", code)
	}
	if code := call("POST", "/api/wheel/"+id+"/handback", "", here); code != 204 || !fw.handed {
		t.Errorf("hand back: %d", code)
	}
	if code := call("POST", in, `{"key":"x"}`, here); code != 409 {
		t.Errorf("a key after hand back: %d", code)
	}
	if strings.Join(fw.keys, "") != "hunter2" {
		t.Errorf("keys %v", fw.keys)
	}
	if strings.Contains(answers.String(), "hunter2") || strings.Contains(logs.String(), "hunter") || strings.Contains(answers.String(), `"h"`) {
		t.Errorf("what was typed came back:\n%s\n%s", answers.String(), logs.String())
	}
}

// liveOnly is a Temporal that only shows live frames: anything else asked
// of it fails the test (a nil interface inside).
type liveOnly struct {
	Temporal
	frames []LiveFrame
}

func (l liveOnly) Live(context.Context, string) ([]LiveFrame, error) {
	return append([]LiveFrame(nil), l.frames...), nil
}

// TestInv_TakeOnlyFromHere: a person asks for a running step's wheel only
// from a request on this machine (not one another host or a proxy passes
// on, nor one another site or origin makes), and only of a step this
// process runs, by the ID its heartbeat carries; the request goes to the
// step in this process and nowhere else (the server here has no Temporal
// at all), and reaches no browser: asking is not driving, and the step
// takes no input until it waits. A step taken as often as it may be, one
// that isn't running here, and anything that isn't such an ID are
// refused. (Roadmap 12.3.)
func TestInv_TakeOnlyFromHere(t *testing.T) {
	const take, wheel = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "0123456789abcdef0123456789abcdef"
	step := &fakeWheel{taking: &pirn.Taking{Left: pirn.MaxTakes}}
	waiting := &fakeWheel{waiting: true}
	s := &Server{Wheels: fakeWheels{take: step, wheel: waiting}} // no Temporal: asking can't go through it
	h := s.Handler()
	call := func(method, path, remote string, headers ...string) (int, string) {
		r := httptest.NewRequest(method, "http://127.0.0.1:8090"+path, strings.NewReader("{}"))
		r.RemoteAddr = remote
		r.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(headers); i += 2 {
			if headers[i] == "Host" {
				r.Host = headers[i+1]
			}
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	const here, there = "127.0.0.1:50000", "100.64.0.7:50000"
	ask := "/api/wheel/" + take + "/take"
	for name, c := range map[string]struct {
		remote  string
		headers []string
	}{
		"another host":            {there, nil},
		"through a proxy":         {here, []string{"X-Forwarded-For", "100.64.0.7"}},
		"another site":            {here, []string{"Sec-Fetch-Site", "cross-site"}},
		"another origin":          {here, []string{"Origin", "https://evil.example"}},
		"forwarded header":        {here, []string{"Forwarded", "for=100.64.0.7"}},
		"another port":            {here, []string{"Origin", "http://127.0.0.1:9999", "Sec-Fetch-Site", "same-site"}},
		"localhost, another port": {"[::1]:50000", []string{"Origin", "http://localhost:9999"}},
		"a rebound name":          {here, []string{"Host", "evil.example:8090"}},
	} {
		if code, _ := call("POST", ask, c.remote, c.headers...); code < 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _ := call("GET", ask, here); code < 400 {
		t.Errorf("asking with GET: %d", code)
	}
	if step.taking.Asked {
		t.Fatal("a request from elsewhere asked for the wheel")
	}
	// Not a running step's ID: another step's wheel, an ID no step has,
	// and something that isn't an ID.
	for _, id := range []string{wheel, strings.Repeat("f", 32), "nope", strings.Repeat("A", 32)} {
		if code, _ := call("POST", "/api/wheel/"+id+"/take", here); code != 409 {
			t.Errorf("asking for %q: %d", id, code)
		}
	}
	// Before it pauses, the step takes no input: its ID is no wheel's.
	if code, _ := call("POST", "/api/wheel/"+take+"/input", here); code != 409 {
		t.Errorf("input to a step that isn't waiting: %d", code)
	}
	if code, _ := call("GET", "/api/wheel/"+take+"/frame", here); code != 409 {
		t.Errorf("a frame of a step that isn't waiting: %d", code)
	}
	if code, body := call("POST", ask, here); code != 204 || body != "" || !step.taking.Asked {
		t.Errorf("asking from here: %d %q", code, body)
	}
	if len(step.keys)+len(step.clicks)+len(waiting.keys)+len(waiting.clicks) != 0 || waiting.handed {
		t.Error("asking for the wheel reached a browser")
	}
	step.taking.Left = 0
	if code, body := call("POST", ask, here); code != 409 || !strings.Contains(body, "as often as it can be") {
		t.Errorf("a step taken too often: %d %s", code, body)
	}
	none := (&Server{}).Handler()
	r := httptest.NewRequest("POST", "http://127.0.0.1:8090"+ask, strings.NewReader("{}"))
	r.RemoteAddr = here
	w := httptest.NewRecorder()
	none.ServeHTTP(w, r)
	if w.Code != 409 {
		t.Errorf("a UI with no worker's steps: %d", w.Code)
	}
}

// TestInv_LiveSaysWhatThisProcessKnows: for an act step this process
// runs, the live view says whether its wheel can be asked for and whether
// it has been, and shows the hand-over open now as the process knows it,
// not as the step's last heartbeat had it (a heartbeat can be a minute
// old): one that began since is shown, to drive here, and one that ended
// since is gone. A step another process runs can't be asked here, and
// its heartbeat's word stands. (Roadmap 12.3.)
func TestInv_LiveSaysWhatThisProcessKnows(t *testing.T) {
	const take, other, wheel = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "0123456789abcdef0123456789abcdef"
	step := &fakeWheel{taking: &pirn.Taking{Left: pirn.MaxTakes}}
	driven := &fakeWheel{}
	stale := &pirn.ActWheel{ID: strings.Repeat("c", 32), Reason: "Sign in.", URL: "https://forms.example.org/x"}
	lt := &liveOnly{frames: []LiveFrame{
		{Activity: "1", Kind: "act", URL: "https://forms.example.org/x", Image: "data:image/jpeg;base64,/9g=", Take: take},
		{Activity: "2", Kind: "act", URL: "https://forms.example.org/y", Image: "data:image/jpeg;base64,/9g=", Take: other, Wheel: stale},
		{Activity: "3", Kind: "browse", URL: "https://a.example/", Image: "data:image/jpeg;base64,/9g=", Take: take},
	}}
	s := &Server{Wheels: fakeWheels{take: step, wheel: driven}, Temporal: lt}
	h := s.Handler()
	live := func() []LiveFrame {
		r := httptest.NewRequest("GET", "http://127.0.0.1:8090/api/live/wf-1", nil)
		r.RemoteAddr = "127.0.0.1:50000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out struct{ Frames []LiveFrame }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || len(out.Frames) != 3 {
			t.Fatalf("live: %d %v %s", w.Code, err, w.Body)
		}
		return out.Frames
	}
	fs := live()
	if !fs[0].CanTake || fs[0].Asked || fs[0].Wheel != nil {
		t.Errorf("a running step of this process: %+v", fs[0])
	}
	// Another process's step: not to be asked here; its heartbeat stands.
	if fs[1].CanTake || fs[1].Asked || fs[1].Wheel == nil || fs[1].Here {
		t.Errorf("a step of another process: %+v", fs[1])
	}
	if fs[2].CanTake || fs[2].Asked {
		t.Errorf("a browse step can be taken: %+v", fs[2])
	}
	step.taking.Asked = true
	if fs = live(); !fs[0].Asked || fs[0].Wheel != nil {
		t.Errorf("asked: %+v", fs[0])
	}
	// It paused for them since its last heartbeat, which still shows the
	// form it was waiting to send: that question is withdrawn.
	step.taking.Asked, step.taking.Left, step.taking.Wheel = false, pirn.MaxTakes-1, &pirn.ActWheel{ID: wheel, Reason: pirn.TakenReason, URL: "https://forms.example.org/x", By: pirn.ByPerson}
	driven.waiting = true
	lt.frames[0].Pending = &pirn.ActPending{ID: "f00d", Summary: "Name Ada.", URL: "https://forms.example.org/x"}
	if fs = live(); fs[0].Wheel == nil || fs[0].Wheel.By != pirn.ByPerson || !fs[0].Here || fs[0].CanTake || fs[0].Viewport != [2]int{reed.Width, reed.Height} || fs[0].Pending != nil {
		t.Errorf("paused for them: %+v", fs[0])
	}
	lt.frames[0].Pending = nil
	// They handed back since: the heartbeat still says it waits.
	lt.frames[0].Wheel = step.taking.Wheel
	step.taking.Wheel, driven.waiting = nil, false
	if fs = live(); fs[0].Wheel != nil || !fs[0].CanTake {
		t.Errorf("handed back: %+v", fs[0])
	}
	step.taking.Left = 0
	if fs = live(); fs[0].CanTake {
		t.Errorf("taken as often as it may be: %+v", fs[0])
	}
}
