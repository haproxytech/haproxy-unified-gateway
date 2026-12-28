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

package storage

import (
	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// readOnlyMapsStorage implements only the operations the Gate library needs.
// The compile-time assertion below is the contract: an embedder that stores
// maps remotely must not have to implement any disk method.
type readOnlyMapsStorage struct{}

func (readOnlyMapsStorage) GetPathExactMapFile(string) *maps.MapFileState { return nil }

func (readOnlyMapsStorage) GetPathPrefixMapFile(string) *maps.MapFileState { return nil }

func (readOnlyMapsStorage) GetPathRegexMapFile(string) *maps.MapFileState { return nil }

func (readOnlyMapsStorage) GetSniMapFile(string) *maps.MapFileState { return nil }

func (readOnlyMapsStorage) GetTCPRouteMapFile(string) *maps.MapFileState { return nil }

func (readOnlyMapsStorage) GetListenerExactMatchMapFile(string) *maps.MapFileState { return nil }

func (readOnlyMapsStorage) GetListenerWildcardMatchMapFile(string) *maps.MapFileState {
	return nil
}

func (readOnlyMapsStorage) GetListenerRouteExactMatchMapFile(string) *maps.MapFileState {
	return nil
}

func (readOnlyMapsStorage) GetListenerRouteWildcardMatchMapFile(string) *maps.MapFileState {
	return nil
}

func (readOnlyMapsStorage) GetMaps() map[string]map[string]*maps.MapFileState { return nil }

func (readOnlyMapsStorage) ProcessMapFiles() {}

func (readOnlyMapsStorage) MapPathPrefix(string) string { return "" }

var _ MapsStorage = readOnlyMapsStorage{}

// readOnlyCertificateStorage implements only the certificate model operations
// Gate needs. Disk writes and removals belong to the applier.
type readOnlyCertificateStorage struct{}

func (readOnlyCertificateStorage) CertPath(client.ObjectKey) futils.FilePath {
	return futils.FilePath{}
}

func (readOnlyCertificateStorage) NewCertificateData(*v1.Secret) ([]certificate.CertificateData, error) {
	return nil, nil
}

func (readOnlyCertificateStorage) CertListPath(string) futils.FilePath {
	return futils.FilePath{}
}

func (readOnlyCertificateStorage) NewCrtListData(
	string, map[client.ObjectKey]*v1.Secret,
) certificate.CrtListData {
	return certificate.CrtListData{}
}

var _ CertificateStorage = readOnlyCertificateStorage{}

// The HUG constructors return both halves: Gate reads, the applier maintains.
var (
	_ MapsStorageAll        = (*mapsStorage)(nil)
	_ CertificateStorageAll = (*CertificateStorageDefault)(nil)
	_ CertificateStorageAll = (*FlatCertificateStorage)(nil)
)
