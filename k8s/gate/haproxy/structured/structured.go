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

package structured

import (
	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
)

// GlobalKey is the fixed map key used for the single Global entry.
const GlobalKey = "global"

// Structured represents a structured HAProxy configuration manged by HUG.
// Structured may be used to describe a diff operation (create, update, delete).
//
// Note that for Deleted Structured:
// *models.Frontend carries only its Name and Metadata
// *models.Backend carries only its Name and Metadata
// the name is what a deletion needs, the metadata is where its owners survive
// certificate.CertificateData.Data will be empty
type Structured struct {
	// Frontends is map[frontendName] => Frontend
	Frontends map[string]*models.Frontend

	// Backends is map[backendName]  => Backend
	Backends map[string]*models.Backend

	// Globals is map[GlobalKey]    => Global (at most one entry)
	Globals map[string]*models.Global

	// Defaults map[DefaultsKey]  => Defaults (at most one entry)
	Defaults map[string]*models.Defaults

	// CrtLists is map[certificate.CrtListData.MapKey()] => certificate.CrtListData
	CrtLists map[string]certificate.CrtListData

	// Certs is map[certificate.CertificateData.MapKey()] => certificate.CertificateData
	Certs map[string]certificate.CertificateData
}

func NewStructuredConf() Structured {
	return Structured{
		Frontends: make(map[string]*models.Frontend),
		Backends:  make(map[string]*models.Backend),
		Globals:   make(map[string]*models.Global),
		Defaults:  make(map[string]*models.Defaults),
		CrtLists:  make(map[string]certificate.CrtListData),
		Certs:     make(map[string]certificate.CertificateData),
	}
}

// IsConfigEmpty returns true if the Structured configuration (excluding the cert and certList) is empty.
func (c Structured) IsConfigEmpty() bool {
	return len(c.Frontends) == 0 && len(c.Backends) == 0 && len(c.Globals) == 0 &&
		len(c.Defaults) == 0 && len(c.Certs) == 0 && len(c.CrtLists) == 0
}
