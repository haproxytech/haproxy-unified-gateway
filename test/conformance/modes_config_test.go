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
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
)

const (
	modeEnv            = "HUG_TEST_MODE"
	defaultTestMode    = "sequential"
	sequentialFlatName = "sequential-flat-storage"
)

// testMode is one named conformance harness configuration. All the test
// mode switches live here so local runs and CI jobs select a mode by name
// instead of repeating a combination of environment variables.
type testMode struct {
	Storage storage.StorageTypes
	Name    string
}

func defaultStorageTypes() storage.StorageTypes {
	return storage.StorageTypes{
		Maps:  storage.StructureTypeMapsDefault,
		Certs: storage.StructureTypeCertDefault,
	}
}

func flatStorageTypes() storage.StorageTypes {
	return storage.StorageTypes{
		Maps:  storage.StructureTypeMapsFlat,
		Certs: storage.StructureTypeCertFlat,
	}
}

var testModes = map[string]testMode{
	defaultTestMode: {
		Storage: defaultStorageTypes(),
	},
	sequentialFlatName: {
		Storage: flatStorageTypes(),
	},
}

// resolveTestMode selects the named mode and applies explicit environment
// overrides on top of it: HUG_MAP_STORAGE_TYPE and HUG_CERT_STORAGE_TYPE.
func resolveTestMode() (testMode, error) {
	name := os.Getenv(modeEnv)
	if name == "" {
		name = defaultTestMode
	}
	mode, ok := testModes[name]
	if !ok {
		return testMode{}, fmt.Errorf("unknown %s %q: known modes: %v", modeEnv, name, slices.Sorted(maps.Keys(testModes)))
	}

	mode.Name = name
	storageTypes, err := storage.StorageTypesFromEnvOrDefaults(mode.Storage)
	if err != nil {
		return testMode{}, err
	}
	mode.Storage = storageTypes
	return mode, nil
}
