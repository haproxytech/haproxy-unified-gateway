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
package reload

import (
	"context"
	"log/slog"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
)

type dynamicUpdateServerState struct {
	attempted bool
	failed    bool
}

// Recorder is the reload state one consumer owns. The applier holds its own; a
// reason set by one consumer must never be read or reset by another, so there is
// deliberately no shared instance.
type Recorder interface {
	SetReload(reason string, args ...any)
	NeedReload() bool
	Reset()
	SetReloadFailure()
	ReloadFailed() bool
	AttemptDynamicServerStateUpdate(reason string, args ...any)
	SetDynamicServerStateUpdateFailure(reason string, args ...any)
	DynamicUpdateServerStateAttempted() bool
	DynamicUpdateServerStateFailed() bool
}

var _ Recorder = (*recorder)(nil)

type recorder struct {
	logger *slog.Logger
	reload bool
	// reloadFailed records the outcome of the last reload attempt: a configuration
	// that was committed but not applied has its diffs in the file and must not be
	// replayed, only its reload retried. Reset clears the record with the rest of
	// the cycle's state.
	reloadFailed             bool
	dynamicUpdateServerState dynamicUpdateServerState
}

// NewRecorder returns an independent recorder. It shares no state with any other
// caller, so a concurrent consumer cannot reset or consume the reasons another
// one recorded.
func NewRecorder(logger *slog.Logger) Recorder {
	return &recorder{
		logger: logger.With(logging.LogAttrCategory(logging.LogCategoryReloadMgr)),
	}
}

func (r *recorder) SetReload(reason string, args ...any) {
	r.reload = true
	if !r.validReason(reason) {
		return
	}
	if r.logger != nil {
		r.logger.LogAttrs(context.WithValue(context.Background(), logging.CallerAdditionalSkipKey, 1), slog.LevelInfo,
			"reload required",
			logging.LogAttrReloadMgrAction(r.reload, reason, args...))
	}
}

func (r *recorder) AttemptDynamicServerStateUpdate(reason string, args ...any) {
	r.dynamicUpdateServerState.attempted = true
	if !r.validReason(reason) {
		return
	}
	if r.logger != nil {
		r.logger.LogAttrs(context.WithValue(context.Background(), logging.CallerAdditionalSkipKey, 1), slog.LevelInfo,
			"attempt dynamic update server state",
			logging.LogAttrReloadMgrAction(r.reload, reason, args...))
	}
}

func (r *recorder) SetDynamicServerStateUpdateFailure(reason string, args ...any) {
	r.dynamicUpdateServerState.failed = true
	if !r.validReason(reason) {
		return
	}
	if r.logger != nil {
		r.logger.LogAttrs(context.WithValue(context.Background(), logging.CallerAdditionalSkipKey, 1), slog.LevelInfo,
			"dynamic update server state failed",
			logging.LogAttrReloadMgrAction(r.reload, reason, args...))
	}
}

func (r *recorder) Reset() {
	if (r.reload || r.reloadFailed) && r.logger != nil {
		r.logger.LogAttrs(
			context.WithValue(context.Background(), logging.CallerAdditionalSkipKey, 1), slog.LevelInfo,
			"reload reset",
		)
	}
	r.reload = false
	r.reloadFailed = false
	r.dynamicUpdateServerState = dynamicUpdateServerState{}
}

func (r *recorder) NeedReload() bool {
	return r.reload
}

// SetReloadFailure records that HAProxy refused the configuration that was just
// committed.
func (r *recorder) SetReloadFailure() {
	r.reloadFailed = true
}

// ReloadFailed reports whether the last reload attempt was refused for a
// configuration that was committed. It answers for the cycle that just ran: Reset
// clears it before the next one.
func (r *recorder) ReloadFailed() bool {
	return r.reloadFailed
}

func (r *recorder) DynamicUpdateServerStateFailed() bool {
	return r.dynamicUpdateServerState.failed
}

func (r *recorder) DynamicUpdateServerStateAttempted() bool {
	return r.dynamicUpdateServerState.attempted
}

func (*recorder) validReason(reason string) bool {
	return reason != ""
}
