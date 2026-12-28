// Copyright 2025 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package base

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/haproxytech/client-native/v6/models"
	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"sigs.k8s.io/yaml"
)

// Expectation files keep the values a case asserts, so that a case states what
// it expects rather than building it in Go. They live next to the fixtures,
// under manifests/**/expectations/, and are shaped as follows:
//
//	# certificates: the PEMs HAProxy loaded, and the subject each carries.
//	certificates:
//	- storageName: certs/<namespace>/<secret prefix>/<link id>_<namespace>_<secret>.pem
//	  subject: /CN=host.example
//
//	# crtlists: the certificates of one or more frontends' crt-lists.
//	crtlists:
//	- file: hug_https_8443.list
//	  certificates:
//	  - certs/<namespace>/<secret prefix>/<link id>_<namespace>_<secret>.pem
//
// Paths are relative to the HAProxy configuration directory, so an expectation
// does not carry the per-run directory. Template ports are substituted as they
// are in every other expectation; namespaces are not (see test/integration/README.md).
//
// A bare list of strings (the servers a backend serves, the entries a
// ListenerSet reports) stays in the test: a YAML file would only restate the
// list, without adding a shape to read it against.
type certificateExpectation struct {
	StorageName string `json:"storageName"`
	Subject     string `json:"subject"`
}

type certificatesExpectation struct {
	Certificates []certificateExpectation `json:"certificates"`
}

type crtListExpectation struct {
	File         string   `json:"file"`
	Certificates []string `json:"certificates"`
}

type crtListsExpectation struct {
	CrtLists []crtListExpectation `json:"crtlists"`
}

func (b *BaseSuite) readExpectationFile(yamlPath string) []byte {
	yamlFile, err := os.ReadFile(yamlPath)
	b.Require().NoError(err)
	return utils.SubstitutePortsInContent(yamlFile, b.test.PortMap)
}

// cfgPath resolves a path recorded in an expectation relative to the HAProxy
// configuration directory of the run.
func (b *BaseSuite) cfgPath(relativePath string) string {
	relativePath = utils.SubstitutePortsInString(relativePath, b.test.PortMap)
	if b.test.CertStorageType == storage.StructureTypeCertFlat {
		if rest, ok := strings.CutPrefix(relativePath, "certs/"); ok {
			// Expectation paths stay logical: certs/<namespace>/<prefix>/<file>.
			// Flat storage drops the directory part and keeps the file name.
			if parts := strings.SplitN(rest, "/", 3); len(parts) == 3 {
				relativePath = path.Join("certs", parts[2])
			}
		}
	}
	return path.Join(b.test.HaproxyCfgDir, relativePath)
}

// YamlToCertificates reads the certificates an expectation lists, with their
// storage names resolved against the run's configuration directory.
func (b *BaseSuite) YamlToCertificates(yamlPath string) []*models.SslCertificate {
	var expected certificatesExpectation
	b.Require().NoError(yaml.Unmarshal(b.readExpectationFile(yamlPath), &expected))

	certs := make([]*models.SslCertificate, 0, len(expected.Certificates))
	for _, cert := range expected.Certificates {
		certs = append(certs, &models.SslCertificate{
			StorageName: b.cfgPath(cert.StorageName),
			Subject:     cert.Subject,
		})
	}
	return certs
}

// YamlToCrtLists reads the crt-lists an expectation declares, keyed the way
// ExpectCrtLists expects them.
func (b *BaseSuite) YamlToCrtLists(yamlPath string) map[futils.FilePath][]string {
	var expected crtListsExpectation
	b.Require().NoError(yaml.Unmarshal(b.readExpectationFile(yamlPath), &expected))

	lists := make(map[futils.FilePath][]string, len(expected.CrtLists))
	for _, crtList := range expected.CrtLists {
		fullPath := b.cfgPath(path.Join("certlists", crtList.File))
		lists[futils.FilePath{
			Dir:      filepath.Dir(fullPath),
			FileName: "/" + filepath.Base(fullPath),
		}] = b.cfgPaths(crtList.Certificates)
	}
	return lists
}

// YamlToCrtList reads the certificates one frontend's crt-list is expected to
// hold. The expectation may declare several frontends; the one named by
// hug_<frontend>.list is selected.
func (b *BaseSuite) YamlToCrtList(frontend, yamlPath string) []string {
	wantFile := utils.SubstitutePortsInString("hug_"+frontend+".list", b.test.PortMap)
	for filePath, certs := range b.YamlToCrtLists(yamlPath) {
		if filePath.FileName == "/"+wantFile {
			return certs
		}
	}
	b.T().Fatalf("expectation %s declares no crt-list for frontend %s", yamlPath, frontend)
	return nil
}

func (b *BaseSuite) cfgPaths(relativePaths []string) []string {
	paths := make([]string, 0, len(relativePaths))
	for _, relativePath := range relativePaths {
		paths = append(paths, b.cfgPath(relativePath))
	}
	return paths
}

// ExpectCrtList waits until the crt-list of one frontend holds exactly the
// listed certificates. It is the scoped counterpart of ExpectCrtLists: suites
// where several cases bring certificates cannot rely on a global count without
// depending on another case's teardown.
func (b *BaseSuite) ExpectCrtList(ctx context.Context, frontend string, expectedCerts []string) {
	want := slices.Clone(expectedCerts)
	slices.Sort(want)

	var got []string
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		crtListPath := futils.FilePath{
			Dir:      path.Join(b.test.HaproxyCfgDir, "certlists"),
			FileName: "/" + utils.SubstitutePortsInString("hug_"+frontend+".list", b.test.PortMap),
		}
		lines, err := crtListPath.ReadLines()
		if err != nil {
			return false
		}
		got = slices.Clone(lines)
		slices.Sort(got)
		return slices.Equal(got, want)
	}) {
		b.T().Fatalf("crt-list of frontend %s: want %v, got %v", frontend, want, got)
	}
}

// ExpectCertificateLoaded waits until HAProxy serves the certificate at
// certPath with the expected subject. Reading it through the runtime is what
// tells a PEM written on disk from one a crt-list actually references.
func (b *BaseSuite) ExpectCertificateLoaded(ctx context.Context, certPath, expectedSubject string) {
	var subject string
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		cert, err := b.IntTest().RuntimeClient.ShowCertificate(certPath)
		if err != nil || cert == nil {
			return false
		}
		subject = cert.Subject
		return subject == expectedSubject
	}) {
		b.T().Fatalf("certificate %s: want subject %q, got %q", certPath, expectedSubject, subject)
	}
}

// ExpectCertificatesLoaded waits until each of the listed certificates is
// served by HAProxy with its subject. Unlike ExpectCertificates it does not
// compare a global count, so it can be used where several cases share the run.
func (b *BaseSuite) ExpectCertificatesLoaded(ctx context.Context, expectedCerts []*models.SslCertificate) {
	for _, cert := range expectedCerts {
		b.ExpectCertificateLoaded(ctx, cert.StorageName, cert.Subject)
	}
}
