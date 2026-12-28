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
package base

import (
	"path/filepath"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/stretchr/testify/require"
)

func TestRewriteFlatMapPaths(t *testing.T) {
	in := []byte("lua_params: /tmp/hug/suite/maps/hug_http_8080/\n" +
		"criterion: str(_),map(/tmp/hug/suite/maps/hug_http_8080/path_exact.map)\n")
	got := string(rewriteFlatMapPaths(in))
	require.Contains(t, got, "lua_params: /tmp/hug/suite/maps/hug_http_8080_\n")
	require.Contains(t, got, "map(/tmp/hug/suite/maps/hug_http_8080_path_exact.map)")
}

func TestMapPathResolutionUsesSelectedLayout(t *testing.T) {
	base := &BaseSuite{test: IntTest{
		HaproxyCfgDir:   "/tmp/hug/suite",
		PortMap:         map[int]int{8080: 18080},
		MapStorageType:  storage.StructureTypeMapsDefault,
		CertStorageType: storage.StructureTypeCertDefault,
	}}
	require.Equal(t, filepath.Join("/tmp/hug/suite/maps", "hug_http_18080", "path_exact.map"),
		base.resolveMapFileRelativePath("hug_http_8080/path_exact.map"))

	base.test.MapStorageType = storage.StructureTypeMapsFlat
	require.Equal(t, filepath.Join("/tmp/hug/suite/maps", "hug_http_18080_path_exact.map"),
		base.resolveMapFileRelativePath("hug_http_8080/path_exact.map"))
}

func TestCertExpectationPathsUseSelectedLayout(t *testing.T) {
	base := &BaseSuite{test: IntTest{
		HaproxyCfgDir:   "/tmp/hug/suite",
		MapStorageType:  storage.StructureTypeMapsDefault,
		CertStorageType: storage.StructureTypeCertDefault,
	}}
	const logical = "certs/ns/ab/hug_ns_secret.pem"
	require.Equal(t, filepath.Join("/tmp/hug/suite", "certs/ns/ab/hug_ns_secret.pem"), base.cfgPath(logical))

	base.test.CertStorageType = storage.StructureTypeCertFlat
	require.Equal(t, filepath.Join("/tmp/hug/suite", "certs/hug_ns_secret.pem"), base.cfgPath(logical))
	require.Equal(t, filepath.Join("/tmp/hug/suite", "certlists/hug_http_8080.list"),
		base.cfgPath("certlists/hug_http_8080.list"))
}
