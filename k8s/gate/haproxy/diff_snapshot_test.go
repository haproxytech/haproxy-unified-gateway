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

package haproxy

import (
	"io"
	"log/slog"
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/metadata"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func newSnapshotTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// A diff set travels over a channel and may outlive the cycle that built it
// (the applier keeps it across retries), so its sections must not share mutable
// state with the structured store.
func TestBackendDiffSnapshotsDoNotFollowStoreMutations(t *testing.T) {
	configuration := newTestConfiguration()
	logger := newSnapshotTestLogger()
	be := &models.Backend{
		Name: "be",
		Mode: "http",
		Servers: map[string]models.Server{
			"old": {Name: "old", Address: "10.0.0.1"},
		},
	}
	require.NoError(t, configuration.upsertBackend(logger, be))

	created := configuration.diffs.Created.Backends["be"]
	require.NotSame(t, created, configuration.structured.Backends["be"],
		"the created diff and the store must be separate objects")

	_, err := configuration.upsertBackendWithServers(logger, "be", map[string]models.Server{
		"new": {Name: "new", Address: "10.0.0.2"},
	})
	require.NoError(t, err)
	updated := configuration.diffs.Updated.Backends["be"]

	require.NoError(t, configuration.upsertBackendMetadata(logger, "be",
		metadata.MetaData{metadata.UnifiedGatewayMetaDataKey: map[string]any{}}))

	require.Contains(t, created.Servers, "old", "a later cycle must not rewrite the created diff")
	require.NotContains(t, created.Servers, "new")
	require.Nil(t, created.Metadata)
	require.Contains(t, updated.Servers, "new")
	require.Nil(t, updated.Metadata, "the metadata update must not rewrite the earlier servers diff")
}

func TestFrontendDiffSnapshotsDoNotShareTheStoreObject(t *testing.T) {
	configuration := newTestConfiguration()
	logger := newSnapshotTestLogger()
	fe := &models.Frontend{
		Name:     "fe",
		Mode:     "http",
		Metadata: map[string]any{"k": "v"},
	}
	require.NoError(t, configuration.upsertFrontend(logger, fe, false))

	created := configuration.diffs.Created.Frontends["fe"]
	stored := configuration.structured.Frontends["fe"]
	require.NotSame(t, created, stored)
	created.Description = "snapshot"
	require.NotEqual(t, "snapshot", stored.Description)

	require.NoError(t, configuration.deleteFrontend(logger, "fe"))
	deleted := configuration.diffs.Deleted.Frontends["fe"]
	fe.Metadata["k"] = "mutated"
	require.Equal(t, "v", deleted.Metadata["k"],
		"the deleted stub must own its metadata, not share it with the store object")
}

func TestCertificateDiffsOwnTheirSlicesAndMaps(t *testing.T) {
	mgr := newTestHaproxyConfMgr(t)

	certPEM := []byte("pem")
	mgr.controllerStore.CertUpdates.Created["cert.pem"] = certificate.NewCertificateData(
		fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, certPEM)

	content := []string{"/certs/a.pem"}
	crtList := certificate.NewCrtListData(
		fileutils.FilePath{Dir: "/certs", FileName: "list"}, content)
	crtList.ImpactedFrontends = map[string]struct{}{"fe": {}}
	crtList.ImpactedListeners = map[client.ObjectKey]struct{}{{Namespace: "ns", Name: "gw"}: {}}
	mgr.controllerStore.CrtListUpdates.Created["list"] = crtList

	require.NoError(t, mgr.processCertificates())

	certPEM[0] = 'X'
	content[0] = "/certs/mutated"
	crtList.ImpactedFrontends["mutated"] = struct{}{}
	crtList.ImpactedListeners[client.ObjectKey{Namespace: "ns", Name: "other"}] = struct{}{}

	createdCert := mgr.configuration.diffs.Created.Certs["cert.pem"]
	require.Equal(t, "pem", string(createdCert.Data))
	createdList := mgr.configuration.diffs.Created.CrtLists["list"]
	require.Equal(t, []string{"/certs/a.pem"}, createdList.Content)
	require.NotContains(t, createdList.ImpactedFrontends, "mutated")
	require.NotContains(t, createdList.ImpactedListeners, client.ObjectKey{Namespace: "ns", Name: "other"})
}
