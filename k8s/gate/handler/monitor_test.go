// Copyright 2025 HAProxy Technologies LLC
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

package handler

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/events"
)

// resultsSignalingHandler counts the batches it receives and exposes a channel
// the test pings to stand in for the applier's result notification.
type resultsSignalingHandler struct {
	mu         sync.Mutex
	batches    int
	batchSize  []int
	results    chan struct{}
	started    chan struct{}
	release    chan struct{}
	blockFirst bool
}

func newResultsSignalingHandler() *resultsSignalingHandler {
	return &resultsSignalingHandler{
		results: make(chan struct{}, 1),
		started: make(chan struct{}, 1),
		release: make(chan struct{}, 1),
	}
}

func (h *resultsSignalingHandler) HandleEventBatch(_ context.Context, batch events.EventBatch) {
	first := false
	h.mu.Lock()
	h.batches++
	first = h.batches == 1
	h.batchSize = append(h.batchSize, len(batch.Events))
	block := h.blockFirst && first
	h.mu.Unlock()

	if block {
		h.started <- struct{}{}
		<-h.release
	}
}

func (h *resultsSignalingHandler) ResultsReady() <-chan struct{} {
	return h.results
}

func (h *resultsSignalingHandler) batchCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.batches
}

func (h *resultsSignalingHandler) sizes() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int(nil), h.batchSize...)
}

func newTestEventLoop(handler *resultsSignalingHandler) *EventLoop {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eventCh := make(chan any, 1)
	eventCh <- &events.UpsertEvent{Resource: &corev1.ConfigMap{}}
	period := 5 * time.Millisecond

	return NewEventLoop(
		EventLoopConfig{SyncPeriod: period, StartupSyncPeriod: period},
		eventCh,
		logger,
		handler,
		func(client.Object) schema.GroupVersionKind {
			return schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"}
		},
	)
}

// A result is status feedback with no event of its own: the loop must run a
// batch so the batch goroutine can drain it.
func TestResultsReadyRunsABatchWhenIdle(t *testing.T) {
	handler := newResultsSignalingHandler()
	loop := newTestEventLoop(handler)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		require.NoError(t, loop.Start(ctx))
	}()
	defer func() {
		cancel()
		<-done
	}()

	require.Eventually(t, func() bool { return handler.batchCount() >= 1 }, 2*time.Second, time.Millisecond)
	handler.results <- struct{}{}

	require.Eventually(t, func() bool { return handler.batchCount() >= 2 }, 2*time.Second, time.Millisecond)
	require.Equal(t, []int{1, 0}, handler.sizes()[:2], "the result-triggered batch carries no event")
}

// While a batch is running, a result ping is carried to the end of that batch
// rather than starting a concurrent one.
func TestResultsReadyWaitsForTheRunningBatch(t *testing.T) {
	handler := newResultsSignalingHandler()
	handler.blockFirst = true
	loop := newTestEventLoop(handler)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		require.NoError(t, loop.Start(ctx))
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-handler.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the first batch never started")
	}

	handler.results <- struct{}{}
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, 1, handler.batchCount(), "a result started a batch while one was running")

	handler.release <- struct{}{}
	require.Eventually(t, func() bool { return handler.batchCount() >= 2 }, 2*time.Second, time.Millisecond)
	require.Equal(t, []int{1, 0}, handler.sizes()[:2], "the carried result batch carries no event")
}
