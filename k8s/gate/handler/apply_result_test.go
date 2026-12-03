// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package handler

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/status"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
)

// recordingConfMgr records the apply outcomes the handler hands back, and nothing
// else: the timeout path must not compute diffs.
type recordingConfMgr struct {
	mu      sync.Mutex
	results []diffs.HaproxyConfResult
}

func (*recordingConfMgr) ComputeDiffs(context.Context) error { return nil }

func (*recordingConfMgr) GetDiffs() (diffs.HaproxyConfDiffs, []string) {
	return diffs.HaproxyConfDiffs{}, nil
}

func (m *recordingConfMgr) RecordDiffApplicationOutcome(result diffs.HaproxyConfResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.results = append(m.results, result)
}

func (*recordingConfMgr) HasConfigurationToRetry() bool { return false }

func (m *recordingConfMgr) recorded() []diffs.HaproxyConfResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]diffs.HaproxyConfResult(nil), m.results...)
}

// countingStatusUpdater counts what the handler publishes. Its policy counter is
// the one this test is about: a cycle with no result has no policy outcome.
type countingStatusUpdater struct {
	policyPreparations int
	published          int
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

func (s *countingStatusUpdater) UpdateStatus(context.Context, status.PreparedStatusUpdates) {
	s.published++
}

func (*countingStatusUpdater) PrepareFeedbackStatusUpdate(context.Context, diffs.HaproxyConfResult,
	map[types.NamespacedName]*tree.Gateway, map[types.NamespacedName]*tree.ListenerSet,
) status.PreparedStatusUpdates {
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

// TestTimedOutApplyResultIsReplayedWithoutReportingAFailure pins what a cycle
// whose result never arrived may and may not claim. It is the counterpart of the
// FrontendPolicy status the successful path publishes: there, the result carries
// the observed generations and the outcome. Here there is neither, so the cycle is
// replayed and nothing is published -- in particular no ApplicationFailed on a
// configuration that may well have been applied.
func TestTimedOutApplyResultIsReplayedWithoutReportingAFailure(t *testing.T) {
	shortened := applyResultTimeout
	applyResultTimeout = 10 * time.Millisecond
	t.Cleanup(func() { applyResultTimeout = shortened })

	confMgr := &recordingConfMgr{}
	updater := &countingStatusUpdater{}
	handler := &eventHandlerImpl{
		haproxyConfBuilder: confMgr,
		statusUpdater:      updater,
		logger:             slog.New(slog.DiscardHandler),
	}

	// Nothing will ever arrive on this channel: the call has to give up on its own.
	noResult := make(chan diffs.HaproxyConfResult)
	handler.processResultFromDiffApplication(t.Context(), noResult, []string{"http_8080"})

	outcomes := confMgr.recorded()
	require.Len(t, outcomes, 1, "an unknown outcome is recorded once, so the diffs are replayed")
	require.Error(t, outcomes[0].Err)
	require.False(t, outcomes[0].ReloadFailed, "the configuration was not committed either: this is a full replay")
	require.Zero(t, updater.policyPreparations,
		"no result means no policy outcome: the status must stay Pending rather than claim a failure")
	require.Zero(t, updater.published, "nothing is published for a cycle whose outcome is unknown")
}
