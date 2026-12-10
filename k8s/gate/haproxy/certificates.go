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
	"maps"
)

// processCertificates carries the certificate and crt-list changes of the cycle
// into the diff set. Writing the files and pushing them to the runtime belongs
// to the applier: a Gate library embedded elsewhere must not touch either.
func (b *HaproxyConfMgrImpl) processCertificates() error {
	crtListUpdates := b.controllerStore.CrtListUpdates

	b.configuration.diffs.Created.CrtLists = maps.Clone(crtListUpdates.Created)
	b.configuration.diffs.Updated.CrtLists = maps.Clone(crtListUpdates.Updated)
	b.configuration.diffs.Deleted.CrtLists = maps.Clone(crtListUpdates.Deleted)

	crtUpdates := b.controllerStore.CertUpdates
	b.configuration.diffs.Created.Certs = maps.Clone(crtUpdates.Created)
	b.configuration.diffs.Updated.Certs = maps.Clone(crtUpdates.Updated)
	b.configuration.diffs.Deleted.Certs = maps.Clone(crtUpdates.Deleted)

	return nil
}
