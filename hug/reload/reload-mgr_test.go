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

package reload

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecordersAreIndependent(t *testing.T) {
	first := NewRecorder(slog.New(slog.DiscardHandler))
	second := NewRecorder(slog.New(slog.DiscardHandler))
	first.SetReload("first")
	require.True(t, first.NeedReload())
	require.False(t, second.NeedReload(), "one consumer's reload must not leak into another's")
	first.Reset()
	require.False(t, first.NeedReload())
}
