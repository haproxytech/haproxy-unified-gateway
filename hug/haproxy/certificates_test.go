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

	"github.com/haproxytech/client-native/v6/models"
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
	wrote       bool
	writeErr    error
	deleted     int
	crtListOps  int
	certDeletes int
}

func (s *certOrderStorage) WriteOnDisk(certificate.CertificateData) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.wrote = true
	return nil
}

func (s *certOrderStorage) DeleteFromDisk(certificate.CertificateData) error {
	s.certDeletes++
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
	manager := newTestManager(t, testManagerConfig{
		client: client, logger: logger, certStorage: certStorage,
		params: params.Params{StoreCertificateOnDisk: true},
	})
	return manager, client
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
	manager := newTestManager(t, testManagerConfig{
		logger: logger, reload: recorder, params: params.Params{RuntimeUpdateHaproxy: true},
	})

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

	manager = newTestManager(t, testManagerConfig{params: params.Params{RuntimeUpdateHaproxy: false}})
	require.NoError(t, manager.applyCertificatesToRuntime(changes))
}

// `TestDeletedCertificateFilesRemovedOnlyAfterCommit` is the cert counterpart of
// the maps ordering test: a refused commit must not remove files the committed
// configuration still references.
func TestDeletedCertificateFilesRemovedOnlyAfterCommit(t *testing.T) {
	certStorage := &certOrderStorage{}
	manager, client := newCertTestManager(t, certStorage)
	changes := certOnlyDiffs()
	changes.Deleted.Certs["cert.pem"] = certificate.NewCertificateData(
		fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, nil)

	client.commitErr = errors.New("refused")
	require.Error(t, manager.applyCfgUpdates(changes))
	require.Zero(t, certStorage.certDeletes, "a refused commit must keep the certificate file")

	client.commitErr = nil
	require.NoError(t, manager.applyCfgUpdates(changes))
	require.Equal(t, 1, certStorage.certDeletes)
}

type fakeCertRuntime struct {
	certs    map[string]string
	crtLists map[string][]string
	failSet  bool
}

func newFakeCertRuntime() *fakeCertRuntime {
	return &fakeCertRuntime{certs: map[string]string{}, crtLists: map[string][]string{}}
}

func (*fakeCertRuntime) NewCertEntry(string) error { return nil }

func (f *fakeCertRuntime) SetCertEntry(name, content string) error {
	if f.failSet {
		return errors.New("set refused")
	}
	f.certs[name] = content
	return nil
}

func (*fakeCertRuntime) CommitCertEntry(string) error { return nil }
func (*fakeCertRuntime) AbortCertEntry(string) error  { return nil }
func (f *fakeCertRuntime) DeleteCertEntry(name string) error {
	delete(f.certs, name)
	return nil
}

func (f *fakeCertRuntime) ShowCrtListEntries(name string) (models.SslCrtListEntries, error) {
	entries := make(models.SslCrtListEntries, 0, len(f.crtLists[name]))
	for _, file := range f.crtLists[name] {
		entries = append(entries, &models.SslCrtListEntry{File: file})
	}
	return entries, nil
}

func (f *fakeCertRuntime) AddCrtListEntry(name string, entry models.SslCrtListEntry) error {
	f.crtLists[name] = append(f.crtLists[name], entry.File)
	return nil
}

func (f *fakeCertRuntime) DeleteCrtListEntry(name, certFile string, _ *int64) error {
	kept := f.crtLists[name][:0]
	for _, file := range f.crtLists[name] {
		if file != certFile {
			kept = append(kept, file)
		}
	}
	f.crtLists[name] = kept
	return nil
}

// A renewed certificate must reach the running process without waiting for an
// unrelated reload: set, commit, no reload reason.
func TestCertificateRenewalUpdatesTheRunningProcess(t *testing.T) {
	manager, _ := newCertTestManager(t, &certOrderStorage{})
	manager.params.RuntimeUpdateHaproxy = true
	runtime := newFakeCertRuntime()
	manager.certRuntime = runtime
	changes := certOnlyDiffs()
	changes.Updated.Certs["cert.pem"] = certificate.NewCertificateData(
		fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, []byte("new-pem"))

	require.NoError(t, manager.applyCertificatesToRuntime(changes))
	require.Equal(t, "new-pem", runtime.certs["/certs/cert.pem"])
	require.False(t, manager.reload.NeedReload())
}

// A crt-list update is a diff against the running list: the entries already
// present are kept, the added ones are added, the dropped ones are deleted.
func TestCrtListUpdateDiffsAgainstTheRunningProcess(t *testing.T) {
	manager, _ := newCertTestManager(t, &certOrderStorage{})
	manager.params.RuntimeUpdateHaproxy = true
	runtime := newFakeCertRuntime()
	runtime.crtLists["/certs/list"] = []string{"/certs/a", "/certs/b"}
	manager.certRuntime = runtime
	changes := certOnlyDiffs()
	changes.Updated.CrtLists["list"] = certificate.NewCrtListData(
		fileutils.FilePath{Dir: "/certs", FileName: "list"}, []string{"/certs/b", "/certs/c"})

	require.NoError(t, manager.applyCertificatesToRuntime(changes))
	require.ElementsMatch(t, []string{"/certs/b", "/certs/c"}, runtime.crtLists["/certs/list"])
}

// A runtime certificate failure is recovered by the reload, and the error is
// reported so the caller can log it.
func TestCertificateRuntimeFailureForcesAReload(t *testing.T) {
	manager, _ := newCertTestManager(t, &certOrderStorage{})
	manager.params.RuntimeUpdateHaproxy = true
	runtime := newFakeCertRuntime()
	runtime.failSet = true
	manager.certRuntime = runtime
	changes := certOnlyDiffs()
	changes.Updated.Certs["cert.pem"] = certificate.NewCertificateData(
		fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, []byte("new-pem"))

	require.Error(t, manager.applyCertificatesToRuntime(changes))
	require.True(t, manager.reload.NeedReload())
}
