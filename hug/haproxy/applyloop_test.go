// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package haproxy

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/stretchr/testify/require"
)

func TestWaitForApplyIdleReturnsWhenTheQueueDrains(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	started := make(chan struct{})
	release := make(chan struct{})
	loop := newApplyLoop(appliedSections{}, func(context.Context, diffs.HaproxyConfDiffs) error {
		close(started)
		<-release
		return nil
	}, func(diffs.HaproxyConfDiffs, error) {}, time.Now)

	go loop.run(ctx)
	loop.enqueue(frontendDiff("created", "a", "1"))
	<-started

	idle := make(chan error, 1)
	go func() { idle <- loop.waitForIdle(ctx) }()
	select {
	case <-idle:
		t.Fatal("the loop reported idle while an apply was running")
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-idle:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("the loop never reported idle after the apply completed")
	}
}

func TestApplyLoopSuspendsAndResumesOnNewInput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	attempts := make(chan struct{}, 32)
	results := make(chan error, 32)
	appliedCount := 0
	loop := newApplyLoop(appliedSections{}, func(_ context.Context, _ diffs.HaproxyConfDiffs) error {
		appliedCount++
		attempts <- struct{}{}
		if appliedCount <= 3 {
			return errors.New("refused")
		}
		return nil
	}, func(_ diffs.HaproxyConfDiffs, err error) { results <- err }, time.Now)
	loop.retryDelay = func(int) time.Duration { return time.Millisecond }
	loop.suspendAfter = 3
	loop.retryInterval = time.Hour

	go loop.run(ctx)
	loop.enqueue(frontendDiff("created", "a", "1"))

	for range 3 {
		select {
		case <-attempts:
		case <-time.After(time.Second):
			t.Fatal("the loop did not attempt the set three times")
		}
	}
	select {
	case <-attempts:
		t.Fatal("an unchanged input was retried after the budget was spent")
	case <-time.After(20 * time.Millisecond):
	}

	loop.enqueue(frontendDiff("created", "a", "2"))
	deadline := time.After(time.Second)
	for {
		select {
		case err := <-results:
			if err == nil {
				require.Eventually(t, func() bool { return loop.idle() }, time.Second, time.Millisecond)
				return
			}
		case <-deadline:
			t.Fatal("the changed input never resumed the replay")
		}
	}
}

func TestApplyLoopPromotesPendingInOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	started := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var applied []string
	loop := newApplyLoop(appliedSections{}, func(_ context.Context, d diffs.HaproxyConfDiffs) error {
		mu.Lock()
		for name := range d.Created.Frontends {
			applied = append(applied, name)
		}
		first := len(applied) == 1
		mu.Unlock()
		if first {
			close(started)
			<-release
		}
		return nil
	}, func(diffs.HaproxyConfDiffs, error) {}, time.Now)

	go loop.run(ctx)
	loop.enqueue(frontendDiff("created", "first", "1"))
	<-started
	loop.enqueue(frontendDiff("created", "second", "1"))
	close(release)

	require.Eventually(t, func() bool { return loop.idle() }, time.Second, time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"first", "second"}, applied, "pending sets apply after the in-flight one")
}

func TestApplyLoopAppliesAReloadOnlySet(t *testing.T) {
	applied := make(chan diffs.HaproxyConfDiffs, 1)
	loop := newApplyLoop(appliedSections{}, func(_ context.Context, d diffs.HaproxyConfDiffs) error {
		applied <- d
		return nil
	}, func(diffs.HaproxyConfDiffs, error) {}, time.Now)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go loop.run(ctx)
	loop.enqueue(diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(), ReloadNeed: true,
	})

	select {
	case got := <-applied:
		require.True(t, got.ReloadNeed, "an empty set whose only intent is a reload must still be applied")
	case <-time.After(time.Second):
		t.Fatal("the reload-only set was dropped")
	}
}

func TestApplyLoopEnqueueNeverWaitsForTheApply(t *testing.T) {
	blocked := make(chan struct{})
	loop := newApplyLoop(appliedSections{}, func(context.Context, diffs.HaproxyConfDiffs) error {
		<-blocked
		return nil
	}, func(diffs.HaproxyConfDiffs, error) {}, time.Now)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go loop.run(ctx)
	loop.enqueue(frontendDiff("created", "a", "1"))

	done := make(chan struct{})
	go func() {
		loop.enqueue(frontendDiff("created", "b", "1"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("enqueue blocked on an in-flight apply")
	}
	close(blocked)
}

func TestApplyLoopResetsTheRecorderForEachAttempt(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	recorder := reload.NewRecorder(slog.New(slog.DiscardHandler))
	leaked := make(chan bool, 4)
	attempts := 0
	loop := newApplyLoop(appliedSections{}, func(_ context.Context, _ diffs.HaproxyConfDiffs) error {
		attempts++
		if attempts == 1 {
			recorder.SetReload("first attempt")
			return errors.New("refused")
		}
		leaked <- recorder.NeedReload()
		return nil
	}, func(diffs.HaproxyConfDiffs, error) {}, time.Now)
	loop.retryDelay = func(int) time.Duration { return time.Millisecond }
	loop.beforeAttempt = recorder.Reset

	go loop.run(ctx)
	loop.enqueue(frontendDiff("created", "a", "1"))

	select {
	case needReload := <-leaked:
		require.False(t, needReload, "a reason set by a failed attempt must not make the next one reload")
	case <-time.After(time.Second):
		t.Fatal("the loop never retried")
	}
}

// A correction that arrives while the failing set is still within its retry
// budget must be tried before the set is suspended: otherwise a quiet cluster
// waits a minute (or forever) for a fix that is already in the queue.
func TestApplyLoopMergesACorrectionThatArrivesBeforeSuspension(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	attempts := make(chan struct{}, 32)
	results := make(chan error, 32)
	loop := newApplyLoop(appliedSections{}, func(_ context.Context, d diffs.HaproxyConfDiffs) error {
		attempts <- struct{}{}
		if fe := d.Created.Frontends["a"]; fe != nil && fe.Mode == "ok" {
			return nil
		}
		return errors.New("refused")
	}, func(_ diffs.HaproxyConfDiffs, err error) { results <- err }, time.Now)
	loop.retryDelay = func(int) time.Duration { return time.Millisecond }
	loop.suspendAfter = 3
	loop.retryInterval = time.Hour

	go loop.run(ctx)
	loop.enqueue(frontendDiff("created", "a", "bad"))

	select {
	case <-attempts:
	case <-time.After(time.Second):
		t.Fatal("the loop never attempted the set")
	}

	// The correction arrives before the third failure.
	loop.enqueue(frontendDiff("created", "a", "ok"))

	deadline := time.After(2 * time.Second)
	for {
		select {
		case err := <-results:
			if err == nil {
				require.Eventually(t, func() bool { return loop.idle() }, time.Second, time.Millisecond)
				return
			}
		case <-deadline:
			t.Fatal("the correction stayed in the pending slot while the broken set was retried")
		}
	}
}

// The pending-removal timer wakes the worker without a set; the hook that runs
// there is where the retry and its forced reload happen, serialized with applies.
func TestApplyLoopRunsAfterIdleOnWake(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	loop := newApplyLoop(appliedSections{}, func(context.Context, diffs.HaproxyConfDiffs) error {
		return nil
	}, func(diffs.HaproxyConfDiffs, error) {}, time.Now)
	ran := make(chan struct{}, 1)
	loop.afterIdle = func() {
		select {
		case ran <- struct{}{}:
		default:
		}
	}

	go loop.run(ctx)
	loop.wakeUp()

	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("the worker did not run the idle hook on a wake without a set")
	}
}

// A suspended set must be retried once the interval elapses, without any new
// input: a transient failure must converge on a quiet cluster.
func TestApplyLoopRetriesAfterTheSuspensionInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	attempts := make(chan struct{}, 8)
	loop := newApplyLoop(appliedSections{}, func(context.Context, diffs.HaproxyConfDiffs) error {
		attempts <- struct{}{}
		return errors.New("still refused")
	}, func(diffs.HaproxyConfDiffs, error) {}, time.Now)
	loop.retryDelay = func(int) time.Duration { return time.Millisecond }
	loop.suspendAfter = 1
	loop.retryInterval = 20 * time.Millisecond

	go loop.run(ctx)
	loop.enqueue(frontendDiff("created", "a", "1"))

	for range 2 {
		select {
		case <-attempts:
		case <-time.After(time.Second):
			t.Fatal("the loop did not retry after the suspension interval elapsed")
		}
	}
}
