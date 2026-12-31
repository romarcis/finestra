package main

import (
	"encoding/json"
	"regexp"
	"sync"
)

// The viewer page (web/view.html) shows the clients full screen. It is told
// what to do with server-sent events; its WebRTC answers come back over the
// window's API (ui.go).

type viewEvent struct {
	Type  string          `json:"type"` // offer, show, hide, cursor, blocked, stats, gone, options
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Gen   uint32          `json:"gen,omitempty"`
	SDP   string          `json:"sdp,omitempty"`
	Stats json.RawMessage `json:"stats,omitempty"`
	On    bool            `json:"on,omitempty"`
}

type viewHub struct {
	mu   sync.Mutex
	subs map[chan viewEvent]bool
}

func newViewHub() *viewHub { return &viewHub{subs: map[chan viewEvent]bool{}} }

// subscribe replaces the page listening before, if any: there is one viewer.
func (h *viewHub) subscribe() chan viewEvent {
	ch := make(chan viewEvent, 256)
	h.mu.Lock()
	defer h.mu.Unlock()
	for old := range h.subs {
		delete(h.subs, old)
		close(old)
	}
	h.subs[ch] = true
	return ch
}

func (h *viewHub) unsubscribe(ch chan viewEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs, ch)
}

func (h *viewHub) ready() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs) > 0
}

func (h *viewHub) send(e viewEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default: // a page this far behind is stuck
		}
	}
}

var mdnsHost = regexp.MustCompile(`(?m)^(a=candidate:\S+ \d+ \S+ \d+ )\S+\.local( )`)

// unhideCandidates puts this computer's address back into an answer: browsers
// replace it with a random name that not every network can resolve. The two
// computers know each other's address already.
func unhideCandidates(sdp, host string) string {
	return mdnsHost.ReplaceAllString(sdp, "${1}"+host+"${2}")
}
