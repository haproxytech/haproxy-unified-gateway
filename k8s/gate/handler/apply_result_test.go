// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package handler

import (
	"context"
	"log/slog"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/status"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
)

// recordingConfMgr is the minimum the handler needs from the configuration
// manager: the apply result path must not compute or replay diffs.
type recordingConfMgr struct{}

func (*recordingConfMgr) ComputeDiffs(context.Context) error { return nil }

func (*recordingConfMgr) GetDiffs() diffs.HaproxyConfDiffs {
	return diffs.HaproxyConfDiffs{}
}

type countingStatusUpdater struct {
	published int
	feedback  diffs.HaproxyConfResult
}

func (*countingStatusUpdater) Start(context.Context) {}

func (*countingStatusUpdater) PrepareStatusUpdate(context.Context,
	map[types.NamespacedName]*tree.GatewayClass,
	map[types.NamespacedName]*tree.Gateway,
	map[types.NamespacedName]*tree.HTTPRoute,
	map[types.NamespacedName]*tree.TLSRoute,
) status.PreparedStatusUpdates {
	return nil
}

func (s *countingStatusUpdater) UpdateStatus(context.Context, status.PreparedStatusUpdates) {
	s.published++
}

func (s *countingStatusUpdater) PrepareFeedbackStatusUpdate(result diffs.HaproxyConfResult,
	_ map[types.NamespacedName]*tree.Gateway,
) status.PreparedStatusUpdates {
	s.feedback = result
	s.feedback = result
	return nil
}

func newApplyResultTestHandler(updater status.StatusUpdater, results chan diffs.HaproxyConfResult) *eventHandlerImpl {
	return &eventHandlerImpl{
		haproxyConfBuilder: &recordingConfMgr{},
		statusUpdater:      updater,
		logger:             slog.New(slog.DiscardHandler),
		treeBuilder: GateTreeBuilder{
			ControllerStore: &tree.ControllerStore{GateTree: tree.NewGateTree()},
		},
		config:       GateTreeConfig{ApplyResultChannel: results},
		resultsReady: make(chan struct{}, 1),
	}
}

// A result that arrived is drained and published: listeners get their Programmed
// feedback and the policy status is prepared. Nothing in the path computes diffs.
func TestApplyResultIsDrainedAndPublished(t *testing.T) {
	updater := &countingStatusUpdater{}
	handler := newApplyResultTestHandler(updater, make(chan diffs.HaproxyConfResult))
	handler.pendingResults = []diffs.HaproxyConfResult{{}}

	handler.drainApplyResults(t.Context())

	require.Equal(t, 1, updater.published, "the feedback status is dispatched once per result")
}

// Draining is non-blocking: a batch with no result keeps running the event loop.
func TestDrainApplyResultsReturnsWhenNoResultArrived(t *testing.T) {
	handler := newApplyResultTestHandler(&countingStatusUpdater{}, make(chan diffs.HaproxyConfResult))

	handler.drainApplyResults(t.Context())

	require.Empty(t, handler.pendingResults)
}

// The collector queues what the applier sends and pings the event loop, so the
// result is picked up by the next batch rather than by a waiter.
func TestCollectorQueuesResultsAndSignalsTheLoop(t *testing.T) {
	results := make(chan diffs.HaproxyConfResult)
	handler := newApplyResultTestHandler(&countingStatusUpdater{}, results)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go handler.collectApplyResults(ctx)

	results <- diffs.HaproxyConfResult{AttemptID: 7}

	select {
	case <-handler.ResultsReady():
	case <-ctx.Done():
		t.Fatal("the collector never signalled the event loop")
	}
	require.Len(t, handler.pendingResults, 1)
	require.Equal(t, uint64(7), handler.pendingResults[0].AttemptID)
}

// Several results drained together must produce one status dispatch, not one per
// result: each dispatch makes the status worker read every target before it can
// decide nothing changed.
func TestApplyResultsAreMergedIntoOneStatusDispatch(t *testing.T) {
	updater := &countingStatusUpdater{}
	handler := newApplyResultTestHandler(updater, make(chan diffs.HaproxyConfResult))
	handler.pendingResults = []diffs.HaproxyConfResult{
		{
			GatewayObservedGenerations: diffs.GatewayObservedGenerations{
				{Namespace: "a", Name: "g1"}: 1,
			},
		},
		{
			GatewayObservedGenerations: diffs.GatewayObservedGenerations{
				{Namespace: "a", Name: "g2"}: 1,
			},
		},
	}

	handler.drainApplyResults(t.Context())

	require.Equal(t, 1, updater.published, "the whole drain dispatches one feedback status batch")
	require.Len(t, updater.feedback.GatewayObservedGenerations, 2,
		"the feedback dispatch carries the union of the drained Gateways")
	require.Contains(t, updater.feedback.GatewayObservedGenerations, types.NamespacedName{Namespace: "a", Name: "g1"})
	require.Contains(t, updater.feedback.GatewayObservedGenerations, types.NamespacedName{Namespace: "a", Name: "g2"})
}
