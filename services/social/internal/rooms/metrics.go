package rooms

import (
	"math"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics is what a room service exports.
//
// Three of these are reported by the *clients*, not measured here: drift,
// round trip and what the corrector did about it. That is unavoidable and it
// is also the point — the server cannot know whether two people hear the
// same second, because the thing being measured happens in two browsers. So
// the client folds its numbers into the heartbeat it already sends, and this
// is where they land. Treat them as what they are: self-reported, clamped,
// and the only honest answer to "does the feature work in production".
type Metrics struct {
	Connections prometheus.Gauge
	Rooms       prometheus.Gauge
	Commands    *prometheus.CounterVec
	Joins       *prometheus.CounterVec
	SlowClients prometheus.Counter
	Drift       prometheus.Histogram
	RTT         prometheus.Histogram
	Corrections *prometheus.CounterVec
	Ready       prometheus.Histogram
	Chat        *prometheus.CounterVec
	// What went wrong talking to the shared state, by what was being done.
	// Nothing here is fatal -- the room degrades to this pod -- which is
	// exactly why it needs counting: a quiet failure is one nobody fixes.
	BackplaneErrors *prometheus.CounterVec
}

// NewMetrics registers the room collectors. reg may be nil, which returns a
// Metrics that still works and records into a registry nobody reads — so
// tests and callers that do not care about metrics need no special case.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	if reg == nil {
		reg = prometheus.NewRegistry()
	}
	f := promauto(reg)
	return &Metrics{
		Connections: f.gauge("earshot_room_connections_active",
			"Open sync sockets right now."),
		Rooms: f.gauge("earshot_rooms_live",
			"Rooms held in memory, including ones empty but inside their grace period."),
		Commands: f.counterVec("earshot_room_commands_total",
			"Playback commands, by what was asked and whether it was allowed.",
			"command", "outcome"),
		Joins: f.counterVec("earshot_room_joins_total",
			"Socket connections, by what the client knew when it arrived.",
			"kind"),
		SlowClients: f.counter("earshot_room_slow_clients_total",
			"Connections dropped for not draining their buffer."),
		// Buckets in seconds, around the thresholds the client actually acts
		// on: 50 ms is the dead zone, 250 ms is the product's promise, 5 s is
		// where it gives up and seeks. A histogram whose buckets ignore the
		// decision points cannot answer whether the promise is kept.
		Drift: f.histogram("earshot_room_sync_drift_seconds",
			"Client-reported |drift| from the room's position.",
			[]float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}),
		// Not the live round trip: the client reports the round trip of the
		// sample its clock estimate is actually using, which is the best in
		// its window. That is the number that bounds its offset error, so it
		// is the useful one -- but it reads low next to a ping, and a help
		// string that let somebody mistake it for live latency would be a
		// graph that lies politely.
		RTT: f.histogram("earshot_room_clock_rtt_seconds",
			"Round trip of the clock sample each client is using (the best in its window).",
			[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}),
		Corrections: f.counterVec("earshot_room_corrections_total",
			"What clients did about their drift.", "action"),
		Chat: f.counterVec("earshot_room_chat_messages_total",
			"Chat messages received, by what became of them.", "outcome"),
		BackplaneErrors: f.counterVec("earshot_room_backplane_errors_total",
			"Failed calls to the shared room state, by operation.", "op"),
		// The number LeadMs is supposed to be set from. Buckets are dense
		// around the 1.5 s guess it replaces, because the question this
		// answers is "is p95 above or below that line", and a bucket edge
		// at the line is what makes the answer readable off a graph.
		Ready: f.histogram("earshot_room_ready_seconds",
			"Client-reported time from receiving a new track to being able to play it.",
			[]float64{0.1, 0.25, 0.5, 0.75, 1, 1.25, 1.5, 2, 3, 5, 10}),
	}
}

// ObserveReady records how long one client took to get a freshly loaded track
// to the point of playing. Same distrust as ObserveReport: a missing value is
// not a report of zero, and a hostile one must not be able to move the sum.
func (m *Metrics) ObserveReady(readyMs float64) {
	if readyMs <= 0 || math.IsNaN(readyMs) || math.IsInf(readyMs, 0) {
		return
	}
	m.Ready.Observe(math.Min(readyMs, 60_000) / 1000)
}

// ObserveReport folds one client's self-report into the histograms.
//
// Clamped, and deliberately: these numbers arrive from a browser, which
// means they arrive from whoever is sitting at it. An unclamped value
// becomes a +Inf bucket and a sum that makes every average meaningless, and
// nothing stops someone sending 1e308. The action label is matched against a
// fixed set for the same reason — a label fed straight from a message is how
// a metrics endpoint grows a million time series.
func (m *Metrics) ObserveReport(driftMs, rttMs float64, action string) {
	if !math.IsNaN(driftMs) && !math.IsInf(driftMs, 0) {
		m.Drift.Observe(math.Min(math.Abs(driftMs), 60_000) / 1000)
	}
	if rttMs > 0 && !math.IsNaN(rttMs) && !math.IsInf(rttMs, 0) {
		m.RTT.Observe(math.Min(rttMs, 60_000) / 1000)
	}
	switch action {
	case "none", "nudge", "seek", "reload":
		m.Corrections.WithLabelValues(action).Inc()
	case "":
		// No correction reported. Not an error: a paused room reports none.
	default:
		m.Corrections.WithLabelValues("other").Inc()
	}
}

// A small factory so the constructor above reads as a list of metrics rather
// than a wall of prometheus.NewGaugeVec boilerplate.
type factory struct{ reg prometheus.Registerer }

func promauto(reg prometheus.Registerer) factory { return factory{reg: reg} }

func (f factory) gauge(name, help string) prometheus.Gauge {
	g := prometheus.NewGauge(prometheus.GaugeOpts{Name: name, Help: help})
	f.reg.MustRegister(g)
	return g
}

func (f factory) counter(name, help string) prometheus.Counter {
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: name, Help: help})
	f.reg.MustRegister(c)
	return c
}

func (f factory) counterVec(name, help string, labels ...string) *prometheus.CounterVec {
	c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	f.reg.MustRegister(c)
	return c
}

func (f factory) histogram(name, help string, buckets []float64) prometheus.Histogram {
	h := prometheus.NewHistogram(prometheus.HistogramOpts{Name: name, Help: help, Buckets: buckets})
	f.reg.MustRegister(h)
	return h
}
