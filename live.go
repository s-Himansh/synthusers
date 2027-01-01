package synthusers

import (
	"fmt"
	"sync"
	"time"
)

// Live event kinds, in the order a run emits them.
const (
	LiveRunStart = "run_start"
	LivePage     = "page"     // an HTML page the user navigated to
	LiveProbe    = "probe"    // an asset or link checked from a page
	LiveForm     = "form"     // a form submission
	LiveIssue    = "issue"    // a newly opened issue
	LiveJourney  = "journey"  // a scripted journey's verdict (Browser: ran in a real browser)
	LiveJSCheck  = "js_check" // a page loaded in a real browser for JS errors
	LiveRunEnd   = "run_end"
)

// LiveEvent is one thing a synthetic user just did. Subscribers (the
// dashboard) get them as they happen; nothing here is persisted.
type LiveEvent struct {
	Seq      int64     `json:"seq"`
	Kind     string    `json:"kind"`
	RunID    string    `json:"run_id"`
	TargetID string    `json:"target_id"`
	Persona  string    `json:"persona,omitempty"`
	Time     time.Time `json:"time"`

	Mode      string  `json:"mode,omitempty"`   // run_start
	Method    string  `json:"method,omitempty"` // page / probe / form
	URL       string  `json:"url,omitempty"`
	Status    int     `json:"status,omitempty"`
	LatencyMs float64 `json:"latency_ms,omitempty"`
	Err       string  `json:"error,omitempty"`

	Severity  Severity `json:"severity,omitempty"` // issue
	IssueType string   `json:"issue_type,omitempty"`
	Summary   string   `json:"summary,omitempty"`

	Name    string `json:"name,omitempty"`    // journey
	Failed  bool   `json:"failed,omitempty"`  // journey / js_check
	Browser bool   `json:"browser,omitempty"` // journey / js_check: ran in a real browser
	Count   int    `json:"count,omitempty"`   // js_check: JS errors found

	Run *Run `json:"run,omitempty"` // run_end
}

const (
	liveBacklog = 1000 // recent events replayed to a new subscriber
	liveBuffer  = 256  // per-subscriber channel depth
)

// LiveBus fans live events out to other instances (e.g. the Postgres
// NOTIFY bridge in the store/postgres package), so a dashboard attached to any
// shard of a sharded fleet sees the whole fleet's live runs. Publish is
// called after the local hub has fanned the event out; implementations
// must not block the run path.
type LiveBus interface {
	Publish(ev LiveEvent)
}

// liveHub fans events out to subscribers. A slow subscriber drops events
// instead of slowing the synthetic users down.
// Live events stay per-instance unless a LiveBus is wired (Engine.UseLiveBus):
// with sharding and no bus, a dashboard sees only its own instance's runs.
type liveHub struct {
	mu     sync.Mutex
	seq    int64
	runSeq int64
	recent []LiveEvent
	subs   map[chan LiveEvent]struct{}
	bus    LiveBus // nil = local-only
}

func (h *liveHub) newRunID(targetID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runSeq++
	return fmt.Sprintf("%s-%d", targetID, h.runSeq)
}

func (h *liveHub) emit(ev LiveEvent) {
	h.deliver(ev, true)
}

// ingest fans a REMOTE event (arrived via a LiveBus) out to local
// subscribers without publishing it again — otherwise instances would
// bounce every event back and forth forever.
func (h *liveHub) ingest(ev LiveEvent) {
	h.deliver(ev, false)
}

func (h *liveHub) deliver(ev LiveEvent, publish bool) {
	h.mu.Lock()
	h.seq++
	ev.Seq = h.seq
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	if len(h.recent) == liveBacklog {
		copy(h.recent, h.recent[1:])
		h.recent = h.recent[:liveBacklog-1]
	}
	h.recent = append(h.recent, ev)
	bus := h.bus
	for ch := range h.subs {
		select {
		case ch <- ev:
		default: // subscriber is behind; it catches up via the next refresh
		}
	}
	h.mu.Unlock()
	if publish && bus != nil {
		bus.Publish(ev) // outside the lock: publishing may block or log
	}
}

// UseLiveBus wires a cross-instance fan-out for live events (Postgres
// NOTIFY bridge; see postgres.Store.StartLiveBridge). Call before Start.
func (e *Engine) UseLiveBus(bus LiveBus) *Engine {
	e.live.mu.Lock()
	e.live.bus = bus
	e.live.mu.Unlock()
	return e
}

// EmitLiveEvent publishes an event to local subscribers and, when a
// LiveBus is wired, to the other instances. Use it from custom runners to
// stream progress to the dashboard the way the built-in ones do.
func (e *Engine) EmitLiveEvent(ev LiveEvent) { e.live.emit(ev) }

// IngestLiveEvent fans an event that arrived from another instance out to
// local subscribers only (no re-publish). LiveBus implementations call it
// for events that are not their own.
func (e *Engine) IngestLiveEvent(ev LiveEvent) { e.live.ingest(ev) }

// SubscribeLive streams live events. It returns the recent backlog (oldest
// first), a channel of new events, and a cancel func that must be called.
func (e *Engine) SubscribeLive() (backlog []LiveEvent, events <-chan LiveEvent, cancel func()) {
	h := &e.live
	ch := make(chan LiveEvent, liveBuffer)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[chan LiveEvent]struct{}{}
	}
	h.subs[ch] = struct{}{}
	backlog = append([]LiveEvent(nil), h.recent...)
	h.mu.Unlock()
	return backlog, ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

// emitFetch reports one completed request of a run.
func (rf *runFetcher) emitFetch(kind, method, rawURL string, page *FetchedPage) {
	if rf.runID == "" {
		return // fetcher built via NewFetcher outside a run
	}
	ev := LiveEvent{Kind: kind, RunID: rf.runID, TargetID: rf.target.ID, Persona: rf.persona.Name,
		Method: method, URL: rawURL}
	if page != nil {
		ev.Status = page.Status
		ev.LatencyMs = float64(page.Latency.Microseconds()) / 1000
		if page.Err != nil {
			ev.Err = page.Err.Error()
		}
	}
	rf.engine.live.emit(ev)
}
