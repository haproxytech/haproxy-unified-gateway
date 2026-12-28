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

//go:build !teststorage

package start

import "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"

// storageLayouts returns the production storage layouts. The HUG_*_STORAGE_TYPE
// selectors are only compiled into teststorage builds.
func storageLayouts() storage.StorageTypes {
	return storage.StorageTypes{
		Maps:  storage.StructureTypeMapsDefault,
		Certs: storage.StructureTypeCertDefault,
	}
}
