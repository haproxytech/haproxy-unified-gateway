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

package haproxy

import (
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/stretchr/testify/require"
)

type certOrderStorage struct {
	storage.CertificateStorage
	wrote      bool
	writeErr   error
	deleted    int
	crtListOps int
}

func (s *certOrderStorage) WriteOnDisk(certificate.CertificateData) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.wrote = true
	return nil
}

func (*certOrderStorage) DeleteFromDisk(certificate.CertificateData) error {
	return nil
}

func (s *certOrderStorage) WriteCrtListOnDisk(certificate.CrtListData) error {
	s.crtListOps++
	return nil
}

func (s *certOrderStorage) DeleteCrtListFromDisk(certificate.CrtListData) error {
	s.deleted++
	return nil
}

func (*certOrderStorage) DeleteEmptyCertsDir() error { return nil }

type certOrderClient struct {
	api.HAProxyClient
	storage       *certOrderStorage
	commitErr     error
	wroteAtCommit bool
}

func (*certOrderClient) APIStartTransaction() error { return nil }
func (*certOrderClient) APIDisposeTransaction()     {}

func (c *certOrderClient) APIFinalCommitTransaction() error {
	c.wroteAtCommit = c.storage.wrote
	return c.commitErr
}

func newCertTestManager(t *testing.T, certStorage *certOrderStorage) (*AppManagerImpl, *certOrderClient) {
	t.Helper()
	client := &certOrderClient{storage: certStorage}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &AppManagerImpl{
		client: client, process: &noReloadProcess{}, logger: logger,
		certStorage: certStorage, reload: reload.NewRecorder(logger),
		params:                      params.Params{StoreCertificateOnDisk: true},
		frontendsPendingMapsRemoval: map[string]struct{}{},
	}, client
}

func certOnlyDiffs() diffs.HaproxyConfDiffs {
	return diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}
}

// A committed configuration must never reference a certificate that is absent:
// the file is written before the commit.
func TestApplierWritesCertificatesBeforeCommit(t *testing.T) {
	certStorage := &certOrderStorage{}
	manager, client := newCertTestManager(t, certStorage)

	changes := certOnlyDiffs()
	changes.Created.Certs["cert.pem"] = certificate.NewCertificateData(
		fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, []byte("pem"))

	require.NoError(t, manager.applyCfgUpdates(changes))
	require.True(t, client.wroteAtCommit, "the commit ran before the certificate was written")
}

// A write failure reaches the queue as a failed attempt, so it is retried.
func TestCertificateWriteFailureKeepsTheSetPending(t *testing.T) {
	certStorage := &certOrderStorage{writeErr: errors.New("disk full")}
	manager, client := newCertTestManager(t, certStorage)

	changes := certOnlyDiffs()
	changes.Created.Certs["cert.pem"] = certificate.NewCertificateData(
		fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, []byte("pem"))

	require.Error(t, manager.applyCfgUpdates(changes))
	require.False(t, client.wroteAtCommit, "the commit must not run without the file")
}

// A crt-list cannot be created or deleted through the runtime socket: the
// attempt asks for a reload instead of pushing anything.
func TestCrtListCreationForcesAReload(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	recorder := reload.NewRecorder(logger)
	manager := &AppManagerImpl{
		logger: logger, reload: recorder, params: params.Params{RuntimeUpdateHaproxy: true},
	}

	changes := certOnlyDiffs()
	changes.Created.CrtLists["list"] = certificate.NewCrtListData(
		fileutils.FilePath{Dir: "/certs", FileName: "list"}, []string{"/certs/cert.pem"})

	require.NoError(t, manager.applyCertificatesToRuntime(changes))
	require.True(t, recorder.NeedReload())
}

// The disk and runtime paths stay behind their flags.
func TestCertificateDeliveryHonoursTheFlags(t *testing.T) {
	certStorage := &certOrderStorage{}
	manager, _ := newCertTestManager(t, certStorage)
	manager.params.StoreCertificateOnDisk = false
	changes := certOnlyDiffs()
	changes.Created.Certs["cert.pem"] = certificate.NewCertificateData(
		fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, []byte("pem"))

	require.NoError(t, manager.applyCertificatesOnDisk(changes))
	require.False(t, certStorage.wrote)

	manager = &AppManagerImpl{params: params.Params{RuntimeUpdateHaproxy: false}}
	require.NoError(t, manager.applyCertificatesToRuntime(changes))
}
