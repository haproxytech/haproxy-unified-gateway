// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package status

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

// UpdateStatus distinguishes an accepted batch, a full queue and a cancelled
// context; the handler relies on the error to re-arm feedback retries.
func TestUpdateStatusReturnValues(t *testing.T) {
	updater := NewStatusUpdater(StatusUpdaterConf{logger: slog.New(slog.DiscardHandler)})
	u, ok := updater.(*StatusUpdaterImpl)
	require.True(t, ok)
	ctx := context.Background()
	write := PreparedStatusUpdates{func(context.Context) {}}

	require.NoError(t, u.UpdateStatus(ctx, nil), "an empty batch is accepted")
	require.NoError(t, u.UpdateStatus(ctx, write), "an accepted batch returns nil")

	for i := 0; i < cap(u.updates)-1; i++ {
		u.updates <- write
	}
	require.ErrorIs(t, u.UpdateStatus(ctx, write), ErrStatusQueueFull)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, u.UpdateStatus(cancelled, write), context.Canceled)
}
