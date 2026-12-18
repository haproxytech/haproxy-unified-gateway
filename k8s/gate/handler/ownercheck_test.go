// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

//go:build ownercheck

package handler

import (
	"context"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/internal/ownercheck"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/stretchr/testify/require"
)

// The collector runs on its own goroutine and only queues results: it touches
// no tree state. The batch goroutine is the only one recorded on the domain.
func TestCollectorDoesNotMutateTree(t *testing.T) {
	ownercheck.Reset()
	results := make(chan diffs.HaproxyConfResult)
	updater := &countingStatusUpdater{}
	handler := newApplyResultTestHandler(updater, results)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go handler.collectApplyResults(ctx)

	results <- diffs.HaproxyConfResult{AttemptID: 7}
	select {
	case <-handler.ResultsReady():
	case <-ctx.Done():
		t.Fatal("the collector never signalled the event loop")
	}
	require.Empty(t, ownercheck.Touches(ownercheck.GateTree),
		"the collector must not touch the GateTree")

	ownercheck.Claim(ownercheck.GateTree)
	defer ownercheck.Release(ownercheck.GateTree)
	batchID := ownercheck.ID()
	handler.drainApplyResults(ctx)

	touches := ownercheck.Touches(ownercheck.GateTree)
	require.NotZero(t, touches[batchID], "the batch goroutine's drain touches are recorded")
	require.Len(t, touches, 1, "no other goroutine touched the tree")
}

// A tree check from a goroutine that does not own the domain fails loudly.
func TestOffOwnerTreeCheckPanics(t *testing.T) {
	ownercheck.Claim(ownercheck.GateTree)
	defer ownercheck.Release(ownercheck.GateTree)

	panicked := make(chan bool, 1)
	go func() {
		defer func() {
			panicked <- recover() != nil
		}()
		ownercheck.Check(ownercheck.GateTree)
	}()
	require.True(t, <-panicked)
}
