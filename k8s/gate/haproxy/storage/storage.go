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
package storage

import (
	"fmt"
	"log/slog"
	"os"

	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type StructureType string

// Environment variables selecting the storage layouts for tests and CI runs.
const (
	MapStorageTypeEnv  = "HUG_MAP_STORAGE_TYPE"
	CertStorageTypeEnv = "HUG_CERT_STORAGE_TYPE"
)

// StorageTypes holds the resolved map and certificate storage layouts.
type StorageTypes struct {
	Maps  StructureType
	Certs StructureType
}

// StorageTypesFromEnv resolves the storage layouts from the test-only
// environment variables, defaulting to the nested layout when unset.
func StorageTypesFromEnv() (StorageTypes, error) {
	return StorageTypesFromEnvOrDefaults(StorageTypes{
		Maps:  StructureTypeMapsDefault,
		Certs: StructureTypeCertDefault,
	})
}

// StorageTypesFromEnvOrDefaults resolves the storage layouts like
// StorageTypesFromEnv, using defaults when the corresponding env var is unset.
func StorageTypesFromEnvOrDefaults(defaults StorageTypes) (StorageTypes, error) {
	mapType, err := structureTypeFromEnv(MapStorageTypeEnv, defaults.Maps, StructureTypeMapsDefault, StructureTypeMapsFlat)
	if err != nil {
		return StorageTypes{}, err
	}
	certType, err := structureTypeFromEnv(CertStorageTypeEnv, defaults.Certs, StructureTypeCertDefault, StructureTypeCertFlat)
	if err != nil {
		return StorageTypes{}, err
	}
	return StorageTypes{Maps: mapType, Certs: certType}, nil
}

func structureTypeFromEnv(envName string, fallback, defaultValue, flatValue StructureType) (StructureType, error) {
	value := os.Getenv(envName)
	switch value {
	case "":
		return fallback, nil
	case string(defaultValue):
		return defaultValue, nil
	case string(flatValue):
		return flatValue, nil
	default:
		return "", fmt.Errorf("invalid %s %q: expected %q or %q", envName, value, defaultValue, flatValue)
	}
}

// MapPathForLayout resolves a logical nested map file path
// (<frontend>/<file>) to the physical path of the selected layout.
func MapPathForLayout(mapsBaseDir string, structureType StructureType, frontendName, fileName string) string {
	var layout mapFileLayout
	switch structureType {
	case StructureTypeMapsDefault:
		layout = &nestedLayout{baseDir: mapsBaseDir}
	case StructureTypeMapsFlat:
		layout = &flatLayout{baseDir: mapsBaseDir}
	default:
		panic("invalid structure type")
	}
	return layout.logicalPath(frontendName, fileName)
}

const (
	// StructureTypeCertDefault handles a default storage algorithm
	// Default algorithm for Certificate Storage
	// namespace/take two first characters of a secret name as folder
	// For example for secrets: namespace/secret-name-1 , namespace/secret-name-2, namespace/my-secret-name-1
	// - /etc/unified.../certs/<namespace>/se/
	// - /etc/unified.../certs/<namespace>/se/
	// - /etc/unified.../certs/<namespace>/my/
	StructureTypeCertDefault = "default"

	// StructureTypeMapsDefault handles a default storage algorithm
	// Default algorithm for Maps Storage
	// TODO
	StructureTypeMapsDefault = "default"

	// StructureTypeMapsFlat handles a flat layout algorithm to stores the map files.
	// see flatLayout for more information.
	StructureTypeMapsFlat = "map-flat"

	// StructureTypeCertFlat handles a flat layout algorithm to stores the cert list and cert files.
	// see FlatCertificateStorage for more information.
	StructureTypeCertFlat = "cert-flat"
)

//revive:disable:var-naming
const (
	PATH_EXACT_MAP                    = "path_exact"
	PATH_PREFIX_MAP                   = "path_prefix"
	PATH_REGEX_MAP                    = "path_regex"
	SNI_MAP                           = "sni"
	MAP_LISTENER_EXACT_MATCH          = "listener_exact_match"
	MAP_LISTENER_WILDCARD_MATCH       = "listener_wildcard_match"
	MAP_LISTENER_ROUTE_EXACT_MATCH    = "listener_route_exact_match"
	MAP_LISTENER_ROUTE_WILDCARD_MATCH = "listener_route_wildcard_match"
	TCP_ROUTE_MAP                     = "tcp_route"
)

var MapFilesTypes = []string{
	PATH_EXACT_MAP,
	PATH_PREFIX_MAP,
	PATH_REGEX_MAP,
	SNI_MAP,
	MAP_LISTENER_EXACT_MATCH,
	MAP_LISTENER_WILDCARD_MATCH,
	MAP_LISTENER_ROUTE_EXACT_MATCH,
	MAP_LISTENER_ROUTE_WILDCARD_MATCH,
	TCP_ROUTE_MAP,
}

// CertStorage is the certificate model Gate needs: where a certificate lives
// and its content. The Gate library never touches the files.
type CertStorage interface {
	// CertPath returns the canonical PEM path for a Secret.
	CertPath(secretKey client.ObjectKey) futils.FilePath
	// NewCertificateData returns one CertificateData per certificate pair the
	// Secret carries: the canonical tls file first, then one per HAProxy
	// certificate bundle member. An error means nothing must be
	// written for this Secret.
	NewCertificateData(secret *v1.Secret) ([]certificate.CertificateData, error)
}

// CrtListStorage is the crt-list model Gate needs: its path and its content.
type CrtListStorage interface {
	// CertListPath returns the FilePath for the crt-file file.
	CertListPath(virtualListenerName string) futils.FilePath
	// NewCrtListData lists the same accepted members as NewCertificateData.
	// A Secret key alone does not say which extra pairs are present.
	NewCrtListData(virtualListenerName string, secrets map[client.ObjectKey]*v1.Secret) certificate.CrtListData
}

// CertificateStorage is what the Gate library consumes. An embedder that keeps
// certificates off the local filesystem implements only these four methods.
type CertificateStorage interface {
	CertStorage
	CrtListStorage
}

// CertMaintenance is the certificate disk side, used only by the applier.
type CertMaintenance interface {
	WriteOnDisk(certData certificate.CertificateData) error
	DeleteFromDisk(certData certificate.CertificateData) error
	// DeleteEmptyCertsDir checks and deletes subdirectories directly
	// under the certs Base Dir (namespace level)
	DeleteEmptyCertsDir() error
}

// CrtListMaintenance is the crt-list disk side, used only by the applier.
type CrtListMaintenance interface {
	// DeleteCrtListFromDisk deletes a crt-list from disk
	DeleteCrtListFromDisk(crtListData certificate.CrtListData) error
	// WriteCrtListOnDisk writes a new crt-list on disk
	WriteCrtListOnDisk(crtList certificate.CrtListData) error
}

// CertificateMaintenance is what the HUG applier writes and removes.
type CertificateMaintenance interface {
	CertMaintenance
	CrtListMaintenance
}

// CertificateStorageAll is what the HUG constructors return: Gate reads the
// model, the applier maintains the files.
type CertificateStorageAll interface {
	CertificateStorage
	CertificateMaintenance
}

// MapsStorage is the map state Gate reads and updates. The Gate library never
// writes, stats or removes a map file.
type MapsStorage interface {
	GetPathExactMapFile(frontendName string) *maps.MapFileState
	GetPathPrefixMapFile(frontendName string) *maps.MapFileState
	GetPathRegexMapFile(frontendName string) *maps.MapFileState
	GetSniMapFile(frontendName string) *maps.MapFileState
	GetTCPRouteMapFile(frontendName string) *maps.MapFileState
	GetListenerExactMatchMapFile(frontendName string) *maps.MapFileState
	GetListenerWildcardMatchMapFile(frontendName string) *maps.MapFileState
	GetListenerRouteExactMatchMapFile(frontendName string) *maps.MapFileState
	GetListenerRouteWildcardMatchMapFile(frontendName string) *maps.MapFileState
	GetMaps() map[string]map[string]*maps.MapFileState
	ProcessMapFiles()
	// MapPathPrefix returns the map path prefix passed to the Lua routing
	// actions for a frontend in this storage's layout.
	MapPathPrefix(frontendName string) string
}

// MapsMaintenance is the map disk side, used only by the applier.
type MapsMaintenance interface {
	// MapFilePath resolves a logical map file to its on-disk path in this
	// storage's layout.
	MapFilePath(frontendName, fileName string) string
	DeleteMapsDirectoryForFrontend(frontendName string) error
	RemoveOrphanMapsDirectories(referencedFrontends []string) error
}

// MapsStorageAll is what the HUG constructors return: Gate reads the state,
// the applier maintains the files.
type MapsStorageAll interface {
	MapsStorage
	MapsMaintenance
}

// NewMapsStorage creates a new instance of MapsStorage with the given logger and maps base directory.
// It returns a pointer to the new instance.
// The logger is used to log messages related to the MapsStorage instance.
// The maps base directory is the directory where the maps storage will store the maps files.
func NewMapsStorage(logger *slog.Logger, mapsBaseDir string, structureType StructureType) MapsStorageAll {
	var layout mapFileLayout
	switch structureType {
	case StructureTypeMapsDefault:
		layout = &nestedLayout{baseDir: mapsBaseDir, logger: logger}
	case StructureTypeMapsFlat:
		layout = &flatLayout{baseDir: mapsBaseDir, logger: logger}
	default:
		panic("invalid structure type")
	}
	return newMapsStorageWithLayout(logger, mapsBaseDir, layout)
}

// create a new instance of CertificateStorage according to structureType.
// it returns an error if the creation of the storage failed or if the structureType is not supported (ie unknown).
func NewCertificateStorage(baseLogger *slog.Logger, structureType StructureType, linkID, certsBaseDir, certFileBaseDir string) (CertificateStorageAll, error) {
	logger := baseLogger.With(logging.LogAttrCategory(logging.LogCategoryCertsStorage))

	switch structureType {
	case StructureTypeCertDefault:
		return NewDefaultCertificateStorage(certsBaseDir, certFileBaseDir, logger, linkID)
	case StructureTypeCertFlat:
		return NewFlatCertificateStorage(certsBaseDir, certFileBaseDir, logger, linkID)
	default:
		return nil, fmt.Errorf("unknown structure type: %s", structureType)
	}
}
