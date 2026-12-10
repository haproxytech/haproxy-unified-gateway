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

package haproxy

import (
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
)

func newTestConfiguration() Configuration {
	return Configuration{
		structured: structured.NewStructuredConf(),
		diffs: diffs.HaproxyConfDiffs{
			Created: structured.NewStructuredConf(),
			Updated: structured.NewStructuredConf(),
			Deleted: structured.NewStructuredConf(),
		},
	}
}

// TestUpsertingAnUnchangedFrontendRecordsNoDiff pins what makes the "no diff" repair
// path of upsertFrontends reachable: upserting a section says an attempt was made, not
// that anything changed. An identical model with no reprogramming request leaves both
// diff sets empty, which is the ordinary state of a restarted controller whose
// configuration file already carries the model and whose listeners are programmed.
func TestUpsertingAnUnchangedFrontendRecordsNoDiff(t *testing.T) {
	configuration := newTestConfiguration()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	require.NoError(t, configuration.upsertFrontend(logger, testFrontend("hug_http_8080"), false))
	configuration.resetDiffs()

	require.NoError(t, configuration.upsertFrontend(logger, testFrontend("hug_http_8080"), false))
	require.Empty(t, configuration.diffs.Created.Frontends)
	require.Empty(t, configuration.diffs.Updated.Frontends,
		"an unchanged section records no update, so reaching upsertFrontends proves nothing was changed")

	// One listener asking to be reprogrammed is enough to bring the update back, even
	// with an identical model: the frontend has to be written again for it.
	require.NoError(t, configuration.upsertFrontend(logger, testFrontend("hug_http_8080"), true))
	require.Len(t, configuration.diffs.Updated.Frontends, 1)
}
