// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

//go:build ownercheck

package haproxy

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/process"
	"github.com/haproxytech/haproxy-unified-gateway/internal/ownercheck"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/stretchr/testify/require"
)

// runtimeCallRecorder captures which goroutine performs each runtime/config
// call.
type runtimeCallRecorder struct {
	mu  sync.Mutex
	ids []int64
	ops []string
}

func (r *runtimeCallRecorder) record(op string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, ownercheck.ID())
	r.ops = append(r.ops, op)
}

func (r *runtimeCallRecorder) snapshot() ([]int64, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ids), slices.Clone(r.ops)
}

type gidRecordingClient struct {
	api.HAProxyClient
	rec *runtimeCallRecorder
}

func (c *gidRecordingClient) APIStartTransaction() error {
	c.rec.record("start")
	return nil
}

func (c *gidRecordingClient) APIDisposeTransaction() {}

func (c *gidRecordingClient) APIFinalCommitTransaction() error {
	c.rec.record("commit")
	return nil
}

func (c *gidRecordingClient) FrontendCreate(fe models.Frontend) error {
	c.rec.record("create:" + fe.Name)
	return nil
}

type gidRecordingProcess struct {
	process.Process
	rec *runtimeCallRecorder
}

func (p *gidRecordingProcess) Service(action string) (string, error) {
	p.rec.record("process:" + action)
	return "", nil
}

// Every runtime/config operation runs on the applier worker goroutine, and a
// call from another goroutine is rejected by the guard while the worker owns
// the domain.
func TestWorkerOwnsRuntimeCalls(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	rec := &runtimeCallRecorder{}
	manager := newTestManager(t, testManagerConfig{
		client:  &gidRecordingClient{rec: rec},
		process: &gidRecordingProcess{rec: rec},
	})

	workerIDs := make(chan int64, 1)
	loop := newApplyLoop(appliedSections{}, func(_ context.Context, set diffs.HaproxyConfDiffs) error {
		workerIDs <- ownercheck.ID()
		ownercheck.Check(ownercheck.Applier)
		return manager.applyCfgUpdates(set)
	}, func(diffs.HaproxyConfDiffs, error) {}, time.Now)

	go loop.run(ctx)
	loop.enqueue(frontendDiff("created", "a", "1"))

	var workerID int64
	select {
	case workerID = <-workerIDs:
	case <-time.After(time.Second):
		t.Fatal("the worker never ran the apply")
	}
	require.Eventually(t, func() bool { return loop.idle() }, time.Second, time.Millisecond)

	ids, ops := rec.snapshot()
	require.NotEmpty(t, ops)
	require.NotZero(t, workerID)
	for i, id := range ids {
		require.Equal(t, workerID, id, "operation %q ran off the worker goroutine", ops[i])
	}

	// The pending-removal wake runs the idle hook on the same worker.
	hookIDs := make(chan int64, 1)
	loop.afterIdle = func() {
		ownercheck.Check(ownercheck.Applier)
		hookIDs <- ownercheck.ID()
	}
	loop.wakeUp()
	select {
	case id := <-hookIDs:
		require.Equal(t, workerID, id)
	case <-time.After(time.Second):
		t.Fatal("the idle hook never ran on a wake")
	}

	// While the worker owns the domain, another goroutine fails the check.
	panicked := make(chan bool, 1)
	go func() {
		defer func() { panicked <- recover() != nil }()
		ownercheck.Check(ownercheck.Applier)
	}()
	require.True(t, <-panicked, "a non-worker goroutine must not touch the applier domain")

	workerTouches := ownercheck.Touches(ownercheck.Applier)
	require.NotZero(t, workerTouches[workerID])
}
