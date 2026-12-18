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
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blockingPasses records passes; each blocks until release is closed.
type blockingPasses struct {
	mu      sync.Mutex
	runs    []Options
	release chan struct{}
	err     error
}

func (b *blockingPasses) Run(_ context.Context, opts Options) (*Summary, error) {
	b.mu.Lock()
	b.runs = append(b.runs, opts)
	b.mu.Unlock()
	<-b.release
	return &Summary{}, b.err
}

func (b *blockingPasses) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.runs)
}

// goSubmit runs jobs on goroutines and lets the test wait for them.
type goSubmit struct {
	wg  sync.WaitGroup
	err error
}

func (g *goSubmit) submit(job func(context.Context)) error {
	if g.err != nil {
		return g.err
	}
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		job(context.Background())
	}()
	return nil
}

// triggerStep is a command at start+at; release first lets the first pass
// finish.
type triggerStep struct {
	at      time.Duration
	report  bool
	release bool
}

func TestRunner_OnePassAtATimeAndCoalesced(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 19, 10, 23, 0, 0, time.UTC)
	clock := start

	cases := []struct {
		name     string
		steps    []triggerStep
		wantRuns int
	}{
		{"a command while a pass runs starts none", []triggerStep{{0, false, false}, {time.Minute, false, false}, {time.Minute, true, false}}, 1},
		{"an hourly command within 30 minutes of the last start is coalesced", []triggerStep{{0, false, true}, {20 * time.Minute, false, false}}, 1},
		{"the daily report is never coalesced", []triggerStep{{0, false, true}, {20 * time.Minute, true, false}}, 2},
		{"the next hour runs", []triggerStep{{0, false, true}, {time.Hour, false, false}}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			passes := &blockingPasses{release: make(chan struct{})}
			sub := &goSubmit{}
			r := NewRunner(passes, sub.submit)
			r.now = func() time.Time { return clock }
			released := false
			for i, step := range tc.steps {
				if step.release && !released {
					close(passes.release)
					released = true
					sub.wg.Wait()
				}
				clock = start.Add(step.at)
				require.NoError(t, r.Trigger(ctx, time.Hour, step.report), "step %d", i)
				if i == 0 {
					require.Eventually(t, func() bool { return passes.count() == 1 }, time.Second, time.Millisecond)
				}
				if released {
					sub.wg.Wait() // the released pass has finished before the next step
				}
			}
			if !released {
				close(passes.release)
			}
			sub.wg.Wait()
			assert.Equal(t, tc.wantRuns, passes.count())
		})
	}
}

// A pass that cannot be handed to the pool is redelivered and frees the
// runner; a failed pass is not redelivered (the next schedule retries).
func TestRunner_SubmitFailureRedeliversFailedPassDoesNot(t *testing.T) {
	ctx := context.Background()
	passes := &blockingPasses{release: make(chan struct{}), err: errors.New("dodo down")}
	close(passes.release)
	sub := &goSubmit{err: errors.New("pool stopped")}
	r := NewRunner(passes, sub.submit)

	require.Error(t, r.Trigger(ctx, time.Hour, false), "not handed over: redelivered")
	sub.err = nil
	require.NoError(t, r.Trigger(ctx, time.Hour, false), "the failed hand-over neither blocks nor coalesces")
	sub.wg.Wait()
	assert.Equal(t, 1, passes.count())
}
