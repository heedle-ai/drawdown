package drawdown

// Take the wheel (roadmap 9.10): a person drives an act step's browser
// while the step waits for them. Their clicks and keys come here and go
// straight to the step's browser in this process (pirn's Wheels): never
// through Temporal, a record or a log. Only a request from this machine
// may drive it, and only while the step waits. A person may also ask for
// the wheel of a running step themselves (roadmap 12.3): that request goes
// the same way, and the step pauses for them before its next action.

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/reed"
)

// Wheel is an act step's browser while a person may drive it (pirn.Wheel).
type Wheel interface {
	Click(x, y int) error
	Key(key string) error
	// Scroll is a turn of the mouse wheel, and Paste text pasted into the
	// focused field, as typed by the person (roadmap 12.3).
	Scroll(x, y, dx, dy int) error
	Paste(text string) error
	Frame() reed.Frame
	HandBack()
	// HandBackWith hands back with a word for Claude, if it may go: it
	// is sent to Claude and kept in the record (roadmap 12.3).
	HandBackWith(note string) error
	// Finish ends the step as finished by the person, without asking
	// Claude again (roadmap 12.3).
	Finish() error
}

// Wheels finds the steps of this process waiting for a person (Wheel),
// and those running, whose wheel a person may ask for themselves (roadmap
// 12.3): Take asks, by the ID the step's heartbeat carries, and Taking
// says how the step stands. pirn.Wheels is one.
type Wheels interface {
	Wheel(id string) (Wheel, bool)
	Take(id string) error
	Taking(id string) (pirn.Taking, bool)
}

// PirnWheels is pirn's registry as Wheels: give the same one to the
// worker's act steps.
type PirnWheels struct{ *pirn.Wheels }

// Wheel is the step waiting with that ID, if one is.
func (p PirnWheels) Wheel(id string) (Wheel, bool) {
	w, ok := p.Wheels.Wheel(id)
	if !ok {
		return nil, false
	}
	return w, true
}

var wheelID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// mayDrive checks a request may drive a step's browser, or ask for its
// wheel: from this machine, not from another site. It has answered when
// it is false.
func (s *Server) mayDrive(w http.ResponseWriter, r *http.Request) bool {
	if !fromThisMachine(r, s.Hosts) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		writeJSON(w, http.StatusForbidden, apiError{Error: "Only a request from this machine can drive a step's browser."})
		return false
	}
	return true
}

// wheelTake asks for the wheel of an act step running in this process
// (roadmap 12.3): the person's own request. It goes straight to the step
// (pirn's Wheels), never through Temporal, and only ever makes the step
// pause, before its next action; from then on the step waits for them
// like any other (wheelFrame, wheelInput, wheelHandBack).
func (s *Server) wheelTake(w http.ResponseWriter, r *http.Request) {
	if !s.mayDrive(w, r) {
		return
	}
	err := pirn.ErrNotRunning
	if id := r.PathValue("id"); s.Wheels != nil && wheelID.MatchString(id) {
		err = s.Wheels.Take(id)
	}
	switch {
	case errors.Is(err, pirn.ErrTakenTooOften):
		writeJSON(w, http.StatusConflict, apiError{Error: "This step's wheel has been taken as often as it can be. Stop the run if it mustn't go on."})
	case err != nil:
		writeJSON(w, http.StatusConflict, apiError{Error: "That step isn't running here, or not any more."})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// wheel is the step a driving request names, after checking the request
// may drive: from this machine, not from another site, and the step
// waiting for a person here now. It has answered when ok is false.
func (s *Server) wheel(w http.ResponseWriter, r *http.Request) (Wheel, bool) {
	if !s.mayDrive(w, r) {
		return nil, false
	}
	id := r.PathValue("id")
	var wh Wheel
	ok := false
	if s.Wheels != nil && wheelID.MatchString(id) {
		wh, ok = s.Wheels.Wheel(id)
	}
	if !ok {
		writeJSON(w, http.StatusConflict, apiError{Error: "That step isn't waiting for you here, or not any more."})
		return nil, false
	}
	return wh, true
}

// wheelFrame is the latest frame of the browser being driven, as JPEG:
// password fields and what was typed masked; never stored.
func (s *Server) wheelFrame(w http.ResponseWriter, r *http.Request) {
	wh, ok := s.wheel(w, r)
	if !ok {
		return
	}
	f := wh.Frame()
	if len(f.JPEG) == 0 {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Error: "no frame yet"})
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(f.JPEG)
}

// wheelInput is one click, key, turn of the mouse wheel or paste of the
// person's (WheelInput). What was typed or pasted is never logged, echoed
// or kept here.
func (s *Server) wheelInput(w http.ResponseWriter, r *http.Request) {
	wh, ok := s.wheel(w, r)
	if !ok {
		return
	}
	var in WheelInput
	if !readJSONUpTo(w, r, &in, maxWheelInput) {
		return
	}
	var err error
	point, turn := in.X != nil && in.Y != nil, in.DX != nil && in.DY != nil
	switch {
	case in.Key != nil && in.X == nil && in.Y == nil && in.DX == nil && in.DY == nil && in.Paste == nil:
		err = wh.Key(*in.Key)
	case in.Paste != nil && in.Key == nil && in.X == nil && in.Y == nil && in.DX == nil && in.DY == nil:
		err = wh.Paste(*in.Paste)
	case point && turn && in.Key == nil && in.Paste == nil:
		err = wh.Scroll(*in.X, *in.Y, *in.DX, *in.DY)
	case point && in.DX == nil && in.DY == nil && in.Key == nil && in.Paste == nil:
		err = wh.Click(*in.X, *in.Y)
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: "an input is a key, a click's x and y, a scroll's x, y, dx and dy, or a paste"})
		return
	}
	switch {
	case errors.Is(err, pirn.ErrNotWaiting):
		writeJSON(w, http.StatusConflict, apiError{Error: "That step isn't waiting for you any more."})
	case errors.Is(err, reed.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, apiError{Error: "That isn't a key, click, scroll or paste a person can send here."})
	case err != nil:
		writeJSON(w, http.StatusBadGateway, apiError{Error: "The browser didn't take it."})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// WheelInput is a click at (X, Y) in the page's CSS pixels, a Key, a turn
// of the mouse wheel over (X, Y) by (DX, DY), or text to Paste into the
// focused field (roadmap 12.3).
type WheelInput struct {
	X     *int    `json:"x,omitempty"`
	Y     *int    `json:"y,omitempty"`
	Key   *string `json:"key,omitempty"`
	DX    *int    `json:"dx,omitempty"`
	DY    *int    `json:"dy,omitempty"`
	Paste *string `json:"paste,omitempty"`
}

// maxWheelInput bounds an input's body: a paste of reed.MaxPaste bytes,
// each written as JSON may write it (six bytes at most), and the rest.
const maxWheelInput = 6*reed.MaxPaste + 1<<10

// wheelHandBack gives the browser back to Claude, with a word for it if
// the request carries one (HandBack; roadmap 12.3). The word is sent to
// Claude and kept in the run's record, as the page says; one that may not
// go (it looks like a secret, or isn't one bounded line) is refused
// without being repeated or logged, and the browser stays with the person.
func (s *Server) wheelHandBack(w http.ResponseWriter, r *http.Request) {
	wh, ok := s.wheel(w, r)
	if !ok {
		return
	}
	var in HandBack
	if r.ContentLength != 0 && !readJSONUpTo(w, r, &in, 8<<10) {
		return
	}
	err := wh.HandBackWith(in.Note)
	switch {
	case errors.Is(err, pirn.ErrNotWaiting):
		writeJSON(w, http.StatusConflict, apiError{Error: "That step isn't waiting for you any more."})
	case errors.Is(err, pirn.ErrNote):
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: "That word for Claude wasn't sent, and the browser is still yours" + strings.TrimPrefix(err.Error(), pirn.ErrNote.Error()) + "."})
	case err != nil:
		writeJSON(w, http.StatusBadGateway, apiError{Error: "The browser couldn't be handed back."})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// wheelFinish ends the step as finished by the person driving it
// (roadmap 12.3): "I've finished". Like every driving request, only from
// this machine and only while the step waits for them.
func (s *Server) wheelFinish(w http.ResponseWriter, r *http.Request) {
	wh, ok := s.wheel(w, r)
	if !ok {
		return
	}
	if err := wh.Finish(); err != nil {
		writeJSON(w, http.StatusConflict, apiError{Error: "That step isn't waiting for you any more."})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// HandBack is what a hand back may carry: Note, one line for Claude.
type HandBack struct {
	Note string `json:"note,omitempty"`
}

// takingOf is how the act step a live frame shows stands in this process,
// if this process runs it.
func takingOf(ws Wheels, f LiveFrame) (pirn.Taking, bool) {
	if ws == nil || f.Kind != "act" || !wheelID.MatchString(f.Take) {
		return pirn.Taking{}, false
	}
	return ws.Taking(f.Take)
}
