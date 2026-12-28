//go:build conformance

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

package conformance_test

import (
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/stretchr/testify/require"
)

func clearProfileEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		modeEnv,
		"HUG_TEST_NO_DEPLOYER",
		"HUG_TEST_PARALLEL",
		"HUG_TEST_HTTP_ONLY",
		"HUG_TEST_LISTENERSET",
		storage.MapStorageTypeEnv,
		storage.CertStorageTypeEnv,
	} {
		t.Setenv(name, "")
	}
}

func TestDefaultModeIsSequential(t *testing.T) {
	clearProfileEnv(t)

	mode, err := resolveTestMode()
	require.NoError(t, err)
	require.Equal(t, defaultTestMode, mode.Name)
	require.False(t, mode.NoDeployer)
	require.False(t, mode.Parallel)
	require.False(t, mode.HTTPOnly)
	require.True(t, mode.ListenerSet)
	require.Equal(t, defaultStorageTypes(), mode.Storage)
	require.Empty(t, mode.SkipTests)
}

func TestSharedFlatStorageMode(t *testing.T) {
	clearProfileEnv(t)
	t.Setenv(modeEnv, sharedFlatName)

	mode, err := resolveTestMode()
	require.NoError(t, err)
	require.Equal(t, sharedFlatName, mode.Name)
	require.True(t, mode.NoDeployer)
	require.True(t, mode.Parallel)
	require.True(t, mode.HTTPOnly)
	require.True(t, mode.ListenerSet)
	require.Equal(t, flatStorageTypes(), mode.Storage)
	require.Equal(t, []string{skipMultipleGateway}, mode.SkipTests)
}

func TestModeEnvOverrides(t *testing.T) {
	clearProfileEnv(t)
	t.Setenv(modeEnv, defaultTestMode)
	t.Setenv("HUG_TEST_HTTP_ONLY", "1")
	t.Setenv("HUG_TEST_LISTENERSET", "0")
	t.Setenv(storage.MapStorageTypeEnv, "map-flat")

	mode, err := resolveTestMode()
	require.NoError(t, err)
	require.True(t, mode.HTTPOnly)
	require.False(t, mode.ListenerSet)
	require.Equal(t, storage.StorageTypes{
		Maps:  storage.StructureTypeMapsFlat,
		Certs: storage.StructureTypeCertDefault,
	}, mode.Storage)
}

func TestUnknownModeFails(t *testing.T) {
	clearProfileEnv(t)
	t.Setenv(modeEnv, "does-not-exist")

	_, err := resolveTestMode()
	require.Error(t, err)
}

func TestMergeSkipTestsAddsForcedOnce(t *testing.T) {
	require.Equal(t,
		[]string{"A", "HTTPRouteMultipleGateways"},
		mergeSkipTests([]string{"A"}, []string{"HTTPRouteMultipleGateways", "A"}))
}
