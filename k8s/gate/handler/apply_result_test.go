// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package handler

import (
	"context"
	"log/slog"
	"testing"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/status"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// recordingConfMgr is the minimum the handler needs from the configuration
// manager: the apply result path must not compute or replay diffs.
type recordingConfMgr struct{}

func (*recordingConfMgr) ComputeDiffs(context.Context) error { return nil }

func (*recordingConfMgr) GetDiffs() diffs.HaproxyConfDiffs {
	return diffs.HaproxyConfDiffs{}
}

type countingStatusUpdater struct {
	feedback           diffs.HaproxyConfResult
	policyPreparations int
	published          int
	dropUpdates        int
}

func (*countingStatusUpdater) Start(context.Context) {}

func (*countingStatusUpdater) PrepareStatusUpdate(context.Context,
	map[types.NamespacedName]*tree.GatewayClass,
	map[types.NamespacedName]*tree.Gateway,
	map[types.NamespacedName]*tree.HTTPRoute,
	map[types.NamespacedName]*tree.TLSRoute,
	map[types.NamespacedName]*tree.TCPRoute,
	map[types.NamespacedName]*tree.ListenerSet,
	map[types.NamespacedName]*v3.FrontendPolicy,
) status.PreparedStatusUpdates {
	return nil
}

func (s *countingStatusUpdater) UpdateStatus(context.Context, status.PreparedStatusUpdates) error {
	if s.dropUpdates > 0 {
		s.dropUpdates--
		return status.ErrStatusQueueFull
	}
	s.published++
	return nil
}

func (s *countingStatusUpdater) PrepareFeedbackStatusUpdate(_ context.Context, result diffs.HaproxyConfResult,
	_ map[types.NamespacedName]*tree.Gateway, _ map[types.NamespacedName]*tree.ListenerSet,
) status.PreparedStatusUpdates {
	s.feedback = result
	return nil
}

func (*countingStatusUpdater) PrepareIngressStatusUpdate(context.Context, []status.IngressStatus) status.PreparedStatusUpdates {
	return nil
}

func (s *countingStatusUpdater) PrepareFrontendPolicyStatusUpdate(
	map[types.NamespacedName]*v3.FrontendPolicy,
) status.PreparedStatusUpdates {
	s.policyPreparations++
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
	for _, name := range []string{"g1", "g2"} {
		key := types.NamespacedName{Namespace: "a", Name: name}
		handler.treeBuilder.GateTree.Gateways[key] = &tree.Gateway{
			K8sResource: &gatewayv1.Gateway{
				Namespace: "a", Name: name, Generation: 1,
			},
		}
	}
	handler.pendingResults = []diffs.HaproxyConfResult{{
		VirtualListenerNamesWithFrontendPolicy: []string{"http_8080"},
	}}

	handler.drainApplyResults(t.Context())

	require.Equal(t, 1, updater.policyPreparations, "the result's policies are the ones it decided")
	require.Equal(t, 2, updater.published, "the policy status and the feedback status are dispatched")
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
	for _, name := range []string{"g1", "g2"} {
		key := types.NamespacedName{Namespace: "a", Name: name}
		handler.treeBuilder.GateTree.Gateways[key] = &tree.Gateway{
			K8sResource: &gatewayv1.Gateway{
				Namespace: "a", Name: name, Generation: 1,
			},
		}
	}
	handler.pendingResults = []diffs.HaproxyConfResult{
		{
			ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{
				{Kind: tree.OwnerKindGateway, Key: types.NamespacedName{Namespace: "a", Name: "g1"}}: 1,
			},
			VirtualListenerNamesWithFrontendPolicy: []string{"http_8080"},
		},
		{
			ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{
				{Kind: tree.OwnerKindGateway, Key: types.NamespacedName{Namespace: "a", Name: "g2"}}: 1,
			},
			VirtualListenerNamesWithFrontendPolicy: []string{"https_8443"},
		},
	}

	handler.drainApplyResults(t.Context())

	require.Equal(t, 1, updater.policyPreparations, "the whole drain prepares the policy status once")
	require.Equal(t, 2, updater.published, "one policy batch and one feedback batch for the drain")
	require.Len(t, updater.feedback.ObservedGenerationsByOwner, 2,
		"the feedback dispatch carries the union of the drained owners")
	require.Contains(t, updater.feedback.ObservedGenerationsByOwner,
		tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: types.NamespacedName{Namespace: "a", Name: "g1"}})
	require.Contains(t, updater.feedback.ObservedGenerationsByOwner,
		tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: types.NamespacedName{Namespace: "a", Name: "g2"}})
}
