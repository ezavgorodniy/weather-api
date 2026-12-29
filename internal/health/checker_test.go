package health

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// switchableProbe fails while failing is set.
type switchableProbe struct {
	failing atomic.Bool
	calls   atomic.Int64
}

func (probe *switchableProbe) probe(context.Context) error {
	probe.calls.Add(1)
	if probe.failing.Load() {
		return errors.New("connection refused")
	}
	return nil
}

// transitionLog records OnTransition calls.
type transitionLog struct {
	mutex       sync.Mutex
	transitions []string
}

func (log *transitionLog) record(_ context.Context, name string, from, to Status, _ error) {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	log.transitions = append(log.transitions, name+":"+string(from)+"->"+string(to))
}

func (log *transitionLog) all() []string {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	return slices.Clone(log.transitions)
}

func testOptions(transitions *transitionLog) Options {
	return Options{
		Interval:         time.Hour,
		Timeout:          time.Second,
		FailureThreshold: 2,
		OnTransition:     transitions.record,
	}
}

func TestReportIsUnknownBeforeFirstProbe(t *testing.T) {
	checker := NewChecker([]Check{{Name: "upstream", Probe: (&switchableProbe{}).probe}},
		testOptions(&transitionLog{}))

	report := checker.Report()
	if report.Status != StatusUnknown || report.Dependencies["upstream"].Status != StatusUnknown {
		t.Errorf("Report() = %+v, want unknown before any probe", report)
	}
}

func TestDependencyGoesDownOnlyAfterThreshold(t *testing.T) {
	probe := &switchableProbe{}
	transitions := &transitionLog{}
	checker := NewChecker([]Check{{Name: "upstream", Probe: probe.probe}}, testOptions(transitions))
	fixedNow := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	checker.now = func() time.Time { return fixedNow }

	checker.CheckNow(context.Background())
	if status := checker.Report().Status; status != StatusUp {
		t.Fatalf("after a success: status = %s, want up", status)
	}

	probe.failing.Store(true)
	checker.CheckNow(context.Background())
	result := checker.Report().Dependencies["upstream"]
	if result.Status != StatusUp || result.Error != "connection refused" {
		t.Errorf("after one failure: %+v, want still up with the error recorded", result)
	}

	checker.CheckNow(context.Background())
	if report := checker.Report(); report.Status != StatusDown {
		t.Errorf("after two failures: status = %s, want down", report.Status)
	}

	probe.failing.Store(false)
	checker.CheckNow(context.Background())
	result = checker.Report().Dependencies["upstream"]
	if result.Status != StatusUp || result.Error != "" || !result.CheckedAt.Equal(fixedNow) {
		t.Errorf("after recovery: %+v, want up with no error at the probe time", result)
	}

	want := []string{"upstream:unknown->up", "upstream:up->down", "upstream:down->up"}
	if got := transitions.all(); len(got) != len(want) || got[0] != want[0] ||
		got[1] != want[1] || got[2] != want[2] {
		t.Errorf("transitions = %v, want %v", got, want)
	}
}

func TestFirstFailuresBelowThresholdStayUnknown(t *testing.T) {
	probe := &switchableProbe{}
	probe.failing.Store(true)
	checker := NewChecker([]Check{{Name: "upstream", Probe: probe.probe}},
		testOptions(&transitionLog{}))

	checker.CheckNow(context.Background())
	if status := checker.Report().Status; status != StatusUnknown {
		t.Errorf("after one failure at startup: status = %s, want unknown", status)
	}
}

func TestOverallStatusCombinesDependencies(t *testing.T) {
	upProbe := &switchableProbe{}
	downProbe := &switchableProbe{}
	downProbe.failing.Store(true)
	options := testOptions(&transitionLog{})
	options.FailureThreshold = 1
	options.OnTransition = nil

	checker := NewChecker([]Check{
		{Name: "healthy", Probe: upProbe.probe},
		{Name: "broken", Probe: downProbe.probe},
		{Name: "unprobed", Probe: upProbe.probe},
	}, options)
	checker.record(context.Background(), "healthy", nil)
	if status := checker.Report().Status; status != StatusUnknown {
		t.Errorf("with an unknown dependency: status = %s, want unknown", status)
	}

	checker.CheckNow(context.Background())
	report := checker.Report()
	if report.Status != StatusDown || len(report.Dependencies) != 3 {
		t.Errorf("with one down: %+v, want down across 3 dependencies", report)
	}

	report.Dependencies["broken"] = DependencyResult{Status: StatusUp}
	if checker.Report().Dependencies["broken"].Status != StatusDown {
		t.Error("Report() exposed internal state to mutation")
	}
}

func TestProbeTimeoutIsApplied(t *testing.T) {
	options := testOptions(&transitionLog{})
	options.Timeout = 10 * time.Millisecond
	options.FailureThreshold = 1
	waitForDeadline := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	checker := NewChecker([]Check{{Name: "hung", Probe: waitForDeadline}}, options)

	checker.CheckNow(context.Background())
	if status := checker.Report().Status; status != StatusDown {
		t.Errorf("status = %s, want down after the probe timed out", status)
	}
}

func TestRunProbesUntilCancelled(t *testing.T) {
	probe := &switchableProbe{}
	options := testOptions(&transitionLog{})
	options.Interval = 5 * time.Millisecond
	checker := NewChecker([]Check{{Name: "upstream", Probe: probe.probe}}, options)

	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		checker.Run(ctx)
		close(finished)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for probe.calls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if probe.calls.Load() < 3 {
		t.Errorf("probe ran %d times, want repeated probing", probe.calls.Load())
	}
}
