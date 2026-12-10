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

	"github.com/haproxytech/client-native/v6/models"
	"github.com/stretchr/testify/require"

	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
)

// newTestHaproxyConfMgr builds a manager over an empty tree, so the cycles run by
// these tests reach the replay state machine without producing diffs of their own.
func newTestHaproxyConfMgr(t *testing.T) *HaproxyConfMgrImpl {
	t.Helper()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	controllerStore := &tree.ControllerStore{
		ClusterStore:      store.NewClusterStore(),
		GateTree:          tree.NewGateTree(),
		UnmanagedGateTree: tree.NewGateTree(),
		Logger:            logger,
		CertUpdates: &tree.CertUpdates{
			Created: map[string]certificate.CertificateData{},
			Updated: map[string]certificate.CertificateData{},
			Deleted: map[string]certificate.CertificateData{},
		},
		CrtListUpdates: &tree.CrtListUpdates{
			Created: map[string]certificate.CrtListData{},
			Updated: map[string]certificate.CrtListData{},
			Deleted: map[string]certificate.CrtListData{},
		},
	}

	built := NewHaproxyConfMgr(logger, controllerStore, structured.NewStructuredConf(), HaproxyConfMgrParams{
		mapsStorage: storage.NewMapsStorage(logger, t.TempDir(), storage.StructureTypeMapsDefault),
	}, nil, nil)
	mgr, builtType := built.(*HaproxyConfMgrImpl)
	require.True(t, builtType, "NewHaproxyConfMgr returns the implementation these tests drive")

	// The startup cleanup and the first sync are out of scope here.
	mgr.firstSync.flag = false
	// The diff set is allocated by the first cycle in production; these tests write
	// to it before running one.
	mgr.configuration.resetDiffs()

	reload.Instance().SetLogger(logger)
	reload.Instance().Reset()
	t.Cleanup(reload.Instance().Reset)

	return mgr
}

func testFrontend(name string) *models.Frontend {
	return &models.Frontend{Name: name, Mode: "http"}
}

// TestFrontendPolicyListenerNamesAreDerivedPerCall pins what a reader has to be able to
// assume from GetDiffs: the names are derived from the tree and the diff set of the
// call, not accumulated, so a listener is named once -- including on a second call.
func TestFrontendPolicyListenerNamesAreDerivedPerCall(t *testing.T) {
	mgr := newTestHaproxyConfMgr(t)
	mgr.controllerStore.GateTree.VirtualListeners = map[string]*tree.VirtualListener{
		"http_8080": {FrontendPolicyAttachment: &tree.FrontendPolicyAttachment{}},
	}
	frontendName := mgr.getFrontendName("http_8080")
	mgr.configuration.diffs.Updated.Frontends[frontendName] = testFrontend(frontendName)

	first := mgr.GetDiffs()
	second := mgr.GetDiffs()

	require.Equal(t, []string{"http_8080"}, first.VirtualListenerNamesWithFrontendPolicy)
	require.Equal(t, []string{"http_8080"}, second.VirtualListenerNamesWithFrontendPolicy,
		"a second call recomputes the names instead of extending the previous result")

	// A listener without a policy is not named, and neither is one whose frontend this
	// attempt does not carry.
	mgr.controllerStore.GateTree.VirtualListeners["tcp_9000"] = &tree.VirtualListener{}
	withoutNewcomers := mgr.GetDiffs()
	require.Equal(t, []string{"http_8080"}, withoutNewcomers.VirtualListenerNamesWithFrontendPolicy)
}
