// Package health tracks whether the service's dependencies are reachable, by probing them in
// the background and caching the result.
//
// Probing in the background, rather than on each /health request, keeps the endpoint instant
// and stops frequent health checks from turning into load on the dependency.
package health

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Status is the state of one dependency or of the service as a whole.
type Status string

// Statuses. Unknown means no probe has finished yet.
const (
	StatusUnknown Status = "unknown"
	StatusUp      Status = "up"
	StatusDown    Status = "down"
)

// Probe checks one dependency and returns nil when it is usable.
type Probe func(ctx context.Context) error

// Check is a named dependency probe.
type Check struct {
	Name  string
	Probe Probe
}

// Options configures a Checker.
type Options struct {
	// Interval is the time between probe rounds.
	Interval time.Duration
	// Timeout bounds each probe.
	Timeout time.Duration
	// FailureThreshold is how many consecutive failures mark a dependency down. A value above
	// one stops a single blip from taking every replica out of rotation.
	FailureThreshold int
	// OnTransition is called when a dependency changes status. It may be nil.
	OnTransition func(ctx context.Context, name string, from, to Status, err error)
}

// DependencyResult is the latest known state of one dependency.
type DependencyResult struct {
	Status Status
	// Error is the latest probe failure, empty after a success.
	Error string
	// CheckedAt is when the latest probe finished; zero before the first.
	CheckedAt time.Time
}

// Report is a snapshot of every dependency.
type Report struct {
	Status       Status
	Dependencies map[string]DependencyResult
}

// Checker probes its checks on an interval and serves the latest results.
type Checker struct {
	checks  []Check
	options Options
	now     func() time.Time

	mutex               sync.Mutex
	results             map[string]DependencyResult
	consecutiveFailures map[string]int
}

// NewChecker returns a Checker for checks. Every dependency starts as StatusUnknown.
func NewChecker(checks []Check, options Options) *Checker {
	results := make(map[string]DependencyResult, len(checks))
	for _, check := range checks {
		results[check.Name] = DependencyResult{Status: StatusUnknown}
	}
	return &Checker{
		checks:              slices.Clone(checks),
		options:             options,
		now:                 time.Now,
		results:             results,
		consecutiveFailures: make(map[string]int, len(checks)),
	}
}

// Run probes every check at once and then on each interval, until ctx is cancelled.
func (checker *Checker) Run(ctx context.Context) {
	ticker := time.NewTicker(checker.options.Interval)
	defer ticker.Stop()
	for {
		checker.CheckNow(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// CheckNow runs every probe once, concurrently, and records the results.
func (checker *Checker) CheckNow(ctx context.Context) {
	var waitGroup sync.WaitGroup
	for _, check := range checker.checks {
		waitGroup.Go(func() {
			probeContext, cancel := context.WithTimeout(ctx, checker.options.Timeout)
			defer cancel()
			checker.record(ctx, check.Name, check.Probe(probeContext))
		})
	}
	waitGroup.Wait()
}

// record stores one probe result and reports a status change.
func (checker *Checker) record(ctx context.Context, name string, probeErr error) {
	checker.mutex.Lock()
	previous := checker.results[name]
	current := DependencyResult{Status: StatusUp, CheckedAt: checker.now()}
	if probeErr == nil {
		checker.consecutiveFailures[name] = 0
	} else {
		checker.consecutiveFailures[name]++
		current.Error = probeErr.Error()
		current.Status = previous.Status
		if checker.consecutiveFailures[name] >= checker.options.FailureThreshold {
			current.Status = StatusDown
		}
	}
	checker.results[name] = current
	checker.mutex.Unlock()

	if current.Status != previous.Status && checker.options.OnTransition != nil {
		checker.options.OnTransition(ctx, name, previous.Status, current.Status, probeErr)
	}
}

// Report returns a copy of the latest results. The overall status is up only when every
// dependency is up, down when any is down, and unknown otherwise.
func (checker *Checker) Report() Report {
	checker.mutex.Lock()
	defer checker.mutex.Unlock()

	report := Report{
		Status:       StatusUp,
		Dependencies: make(map[string]DependencyResult, len(checker.results)),
	}
	for name, result := range checker.results {
		report.Dependencies[name] = result
		switch {
		case result.Status == StatusDown:
			report.Status = StatusDown
		case result.Status == StatusUnknown && report.Status != StatusDown:
			report.Status = StatusUnknown
		}
	}
	return report
}
