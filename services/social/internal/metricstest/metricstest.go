// Package metricstest reads exported metrics back out, for tests.
//
// A separate package because two test packages need the same four readers,
// and because prometheus/testutil deliberately offers no way to read a
// histogram's sample count -- it compares whole exported texts instead,
// which turns "one drift sample arrived" into a fixture nobody can read.
package metricstest

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func family(t *testing.T, reg *prometheus.Registry, name string) *dto.MetricFamily {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == name {
			return f
		}
	}
	t.Fatalf("%s was never exported", name)
	return nil
}

func Gauge(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	return family(t, reg, name).GetMetric()[0].GetGauge().GetValue()
}

func HistogramCount(t *testing.T, reg *prometheus.Registry, name string) uint64 {
	t.Helper()
	return family(t, reg, name).GetMetric()[0].GetHistogram().GetSampleCount()
}

func HistogramSum(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	return family(t, reg, name).GetMetric()[0].GetHistogram().GetSampleSum()
}

// Counter sums every series of this metric whose labels include the given
// value, whichever label it is on. Enough for a metric with one or two
// labels, and it keeps the assertions in tests short.
func Counter(t *testing.T, reg *prometheus.Registry, name, label string) float64 {
	t.Helper()
	total := 0.0
	for _, m := range family(t, reg, name).GetMetric() {
		for _, l := range m.GetLabel() {
			if l.GetValue() == label {
				total += m.GetCounter().GetValue()
				break
			}
		}
	}
	return total
}
