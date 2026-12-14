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

package main

import (
	"context"
	"time"

	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/statement"
)

// runStatementPull ticks every interval and submits a wallet statement pull
// to the frame worker pool, as other integration workers do; it exits when
// ctx is cancelled. Every pod pulls: reports are idempotent.
func runStatementPull(
	ctx context.Context, interval time.Duration, reporter *statement.Reporter, workMan workerpool.Manager,
) {
	if enabled, why := reporter.Enabled(); !enabled {
		util.Log(ctx).WithField("reason", why).Info("pawaPay wallet statement pull is turned off")
		return
	}
	submit := func() {
		job := workerpool.NewJob(func(jobCtx context.Context, _ workerpool.JobResultPipe[any]) error {
			if _, err := reporter.Run(jobCtx); err != nil {
				util.Log(jobCtx).WithError(err).Warn("pawaPay wallet statement pull failed")
			}
			return nil
		})
		if err := workerpool.SubmitJob(ctx, workMan, job); err != nil {
			util.Log(ctx).WithError(err).Warn("could not submit pawaPay wallet statement pull")
		}
	}
	// Once at start, so a deploy does not delay reports by an interval;
	// Run skips itself while a previous pull is still going.
	submit()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			submit()
		}
	}
}
