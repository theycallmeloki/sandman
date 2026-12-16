package watch

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// RunnerOptions configures the event loop around an Engine.
type RunnerOptions struct {
	// Debounce is the quiet period after the last event before a batch is
	// published. Required (positive).
	Debounce time.Duration
	// Reconcile is the periodic full reconciliation interval; zero
	// disables the ticker. Reconciliation catches missed events and
	// content changes that metadata polling cannot see.
	Reconcile time.Duration
	// Poll is the metadata polling interval used to synthesize change
	// events portably without assuming inotify; zero disables polling.
	Poll time.Duration
	// Events is an optional external event source (for tests or native
	// notification integrations). Each receive arms/resets the debounce
	// timer.
	Events <-chan struct{}
	// OnResult is called for every published batch.
	OnResult func(Result)
	// OnError is called for non-fatal reconciliation/publication errors.
	// The runner keeps running and retries on the next event/reconcile.
	OnError func(error)

	// Test seams (unexported): injected clock and arm acknowledgement.
	clock    runnerClock
	afterArm func(time.Duration)
}

type runnerTimer interface {
	C() <-chan time.Time
	Reset(time.Duration) bool
	Stop() bool
}

type runnerTicker interface {
	C() <-chan time.Time
	Stop()
}

type runnerClock interface {
	NewTimer(time.Duration) runnerTimer
	NewTicker(time.Duration) runnerTicker
}

type stdTimer struct{ *time.Timer }

func (t stdTimer) C() <-chan time.Time { return t.Timer.C }

type stdTicker struct{ *time.Ticker }

func (t stdTicker) C() <-chan time.Time { return t.Ticker.C }

type stdClock struct{}

func (stdClock) NewTimer(d time.Duration) runnerTimer   { return stdTimer{time.NewTimer(d)} }
func (stdClock) NewTicker(d time.Duration) runnerTicker { return stdTicker{time.NewTicker(d)} }

// Runner drives debounced batches and periodic reconciliation for an
// Engine.
type Runner struct {
	engine *Engine
	opts   RunnerOptions
}

// NewRunner returns a Runner over engine.
func NewRunner(engine *Engine, opts RunnerOptions) *Runner {
	return &Runner{engine: engine, opts: opts}
}

// Run performs an initial reconciliation, then loops until ctx is
// cancelled. It returns nil on context cancellation and an error only for
// invalid runner configuration.
func (r *Runner) Run(ctx context.Context) error {
	if r.engine == nil {
		return fmt.Errorf("watch: engine is required")
	}
	if r.opts.Debounce <= 0 {
		return fmt.Errorf("watch: debounce interval must be positive")
	}

	clk := r.opts.clock
	if clk == nil {
		clk = stdClock{}
	}
	var debounceTimer runnerTimer
	var debounceC <-chan time.Time
	arm := func() {
		if debounceTimer == nil {
			debounceTimer = clk.NewTimer(r.opts.Debounce)
			debounceC = debounceTimer.C()
		} else {
			if !debounceTimer.Stop() {
				select {
				case <-debounceC:
				default:
				}
			}
			debounceTimer.Reset(r.opts.Debounce)
			debounceC = debounceTimer.C()
		}
		if r.opts.afterArm != nil {
			r.opts.afterArm(r.opts.Debounce)
		}
	}
	stopDebounce := func() {
		if debounceTimer != nil {
			if !debounceTimer.Stop() {
				select {
				case <-debounceC:
				default:
				}
			}
			debounceTimer = nil
			debounceC = nil
		}
	}
	defer stopDebounce()

	reportErr := func(err error) {
		if err != nil && r.opts.OnError != nil {
			r.opts.OnError(err)
		}
	}
	syncNow := func() {
		res, err := r.engine.Sync()
		if err != nil {
			reportErr(err)
			if errors.Is(err, ErrRescan) || errors.Is(err, ErrConflict) {
				arm()
			}
			return
		}
		if res.Published && r.opts.OnResult != nil {
			r.opts.OnResult(res)
		}
		if res.Retry {
			arm()
		}
	}

	var reconcileC <-chan time.Time
	if r.opts.Reconcile > 0 {
		ticker := clk.NewTicker(r.opts.Reconcile)
		defer ticker.Stop()
		reconcileC = ticker.C()
	}
	var pollC <-chan time.Time
	var pollSig, lastPollErr string
	if r.opts.Poll > 0 {
		ticker := clk.NewTicker(r.opts.Poll)
		defer ticker.Stop()
		pollC = ticker.C()
		sig, err := r.engine.PollSignature()
		if err != nil {
			lastPollErr = err.Error()
			reportErr(fmt.Errorf("watch: poll source: %w (the next reconciliation still runs)", err))
		} else {
			pollSig = sig
		}
	}

	events := r.opts.Events
	syncNow()

	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			arm()
		case <-pollC:
			sig, err := r.engine.PollSignature()
			if err != nil {
				msg := err.Error()
				if msg != lastPollErr {
					lastPollErr = msg
					reportErr(fmt.Errorf("watch: poll source: %w (the next reconciliation still runs)", err))
				}
				continue
			}
			lastPollErr = ""
			if sig != pollSig {
				pollSig = sig
				arm()
			}
		case <-debounceC:
			debounceC = nil
			syncNow()
		case <-reconcileC:
			stopDebounce()
			syncNow()
		}
	}
}
