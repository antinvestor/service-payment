// Copyright 2023-2026 Ant Investor Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package reconcile

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/obs"
	"github.com/pitabwire/util"
)

// CoalesceWindow is the shortest gap between two hourly passes: a command
// arriving sooner after the last pass started (a redelivery, a manual
// trigger) is acknowledged without a pass. The daily report always runs
// unless a pass is still going.
const CoalesceWindow = 30 * time.Minute

// Submitter runs job on the service's managed worker pool, under a context
// that outlives the queue message.
type Submitter func(job func(ctx context.Context)) error

// passRunner is what Runner drives (the Reconciler).
type passRunner interface {
	Run(ctx context.Context, opts Options) (*Summary, error)
}

// Runner turns reconcile commands into passes. The command is acknowledged
// as soon as the pass is handed to the worker pool, so a pass longer than the
// consumer's ack wait is never redelivered into a second, overlapping one. A
// pod runs one pass at a time, and hourly passes closer than CoalesceWindow
// are coalesced. A failed pass is logged and counted; the next scheduled one
// tries again.
type Runner struct {
	passes   passRunner
	submit   Submitter
	counters *obs.Counters
	now      func() time.Time

	running atomic.Bool
	// lastStart is read and written only by the caller holding running.
	lastStart time.Time
}

// NewRunner builds a Runner for passes, submitting them through submit.
func NewRunner(passes passRunner, submit Submitter) *Runner {
	return &Runner{passes: passes, submit: submit, counters: obs.New(), now: time.Now}
}

// Trigger starts a pass unless one is running or (for an hourly pass) one
// started within CoalesceWindow. It returns an error only when the pass could
// not be handed to the worker pool, so the command is redelivered.
func (x *Runner) Trigger(ctx context.Context, window time.Duration, report bool) error {
	logger := util.Log(ctx).WithField("window", window.String()).WithField("report", report)
	if !x.running.CompareAndSwap(false, true) {
		logger.Info("reconciliation pass still running; command acknowledged without a new pass")
		x.counters.ReconcilePass(ctx, obs.PassSkippedRunning)
		return nil
	}
	now := x.now()
	if !report && !x.lastStart.IsZero() && now.Sub(x.lastStart) < CoalesceWindow {
		x.running.Store(false)
		logger.WithField("last_start", x.lastStart.UTC().Format(time.RFC3339)).
			Info("reconciliation pass ran recently; command coalesced")
		x.counters.ReconcilePass(ctx, obs.PassCoalesced)
		return nil
	}
	previous := x.lastStart
	x.lastStart = now
	err := x.submit(func(jobCtx context.Context) {
		defer x.running.Store(false)
		if _, runErr := x.passes.Run(jobCtx, Options{Window: window, Report: report}); runErr != nil {
			util.Log(jobCtx).WithError(client.Redact(runErr)).WithField("report", report).
				Error("reconciliation pass failed; the next scheduled pass tries again")
			x.counters.ReconcilePass(jobCtx, obs.PassError)
			return
		}
		x.counters.ReconcilePass(jobCtx, obs.PassOK)
	})
	if err != nil {
		x.lastStart = previous
		x.running.Store(false)
		return err
	}
	return nil
}
