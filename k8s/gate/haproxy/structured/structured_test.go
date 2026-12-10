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

package structured

import (
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/stretchr/testify/require"
)

// A set that changes only a certificate or a crt-list must still be sent: they
// are applied by the applier now, not as a hidden side effect of the cycle.
func TestStructuredWithOnlyACertificateIsNotEmpty(t *testing.T) {
	s := NewStructuredConf()
	s.Certs["cert.pem"] = certificate.NewCertificateData(fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, []byte("pem"))
	require.False(t, s.IsConfigEmpty())

	s = NewStructuredConf()
	s.CrtLists["list"] = certificate.NewCrtListData(fileutils.FilePath{Dir: "/certs", FileName: "list"}, []string{"/certs/cert.pem"})
	require.False(t, s.IsConfigEmpty())
}
