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
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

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
	starts        int
	wroteAtCommit bool
}

func (c *certOrderClient) APIStartTransaction() error {
	c.starts++
	return nil
}

func (*certOrderClient) DefaultsSectionGet(string) (*models.Defaults, error) {
	return &models.Defaults{}, nil
}

func (*certOrderClient) APIDisposeTransaction() {}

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

	changes.Created.CrtLists["list"] = certificate.NewCrtListData(
		fileutils.FilePath{Dir: "/certs", FileName: "list"}, []string{"/certs/cert.pem"})
	require.ErrorContains(t, manager.applyCfgUpdates(changes), "disk full")
	require.Zero(t, certStorage.crtListOps)
	require.Zero(t, client.starts)
	require.False(t, client.wroteAtCommit, "the commit must not run without the file")
}

// A correction can cancel a failed creation before its first commit. No
// separate idle retry should recreate the files once the diff is empty.
func TestFailedCertificateCreationCancelledBeforeRetry(t *testing.T) {
	files := &certOrderStorage{writeErr: errors.New("write failed")}
	manager, client := newCertTestManager(t, files)
	create := certOnlyDiffs()
	cert := certificate.NewCertificateData(fileutils.FilePath{Dir: t.TempDir(), FileName: "site.pem"}, []byte("pem"))
	list := certificate.NewCrtListData(fileutils.FilePath{Dir: cert.Path.Dir, FileName: "site.list"}, []string{cert.Path.FullPath()})
	create.Created.Certs[cert.MapKey()] = cert
	create.Created.CrtLists[list.MapKey()] = list
	require.Error(t, manager.applyCfgUpdates(create))

	remove := certOnlyDiffs()
	remove.Deleted.Certs[cert.MapKey()] = certificate.NewCertificateData(cert.Path, nil)
	remove.Deleted.CrtLists[list.MapKey()] = certificate.NewCrtListData(list.Path, nil)
	retry := merge(create, remove, newAppliedSections(structured.NewStructuredConf()))
	require.True(t, retry.IsConfigEmpty())
	files.writeErr = nil
	require.NoError(t, manager.applyCfgUpdates(retry))
	require.False(t, files.wrote)
	require.Zero(t, files.crtListOps)
	require.Zero(t, client.starts)
}

// Use the real file storage for both publication and post-commit cleanup.
type failingCertStorage struct {
	storage.CertificateMaintenance
	failOnce string
}

func (s *failingCertStorage) WriteOnDisk(cert certificate.CertificateData) error {
	if cert.MapKey() == s.failOnce {
		s.failOnce = ""
		return errors.New("simulated write error")
	}
	return s.CertificateMaintenance.WriteOnDisk(cert)
}

func TestFailedCertificateReplacementKeepsLastListAndFiles(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "no replacement available", true: "partial replacement"}[partial], func(t *testing.T) {
			checkFailedReplacement(t, partial)
		})
	}
}

func checkFailedReplacement(t *testing.T, partial bool) {
	t.Helper()
	manager, client := newCertTestManager(t, &certOrderStorage{})
	manager.params.RuntimeUpdateHaproxy = true
	runtime := newFakeCertRuntime()
	manager.certRuntime = runtime
	dir := t.TempDir()
	files, err := storage.NewDefaultCertificateStorage(filepath.Join(dir, "certs"), filepath.Join(dir, "lists"), manager.logger, "test")
	require.NoError(t, err)
	cert := func(name string) certificate.CertificateData {
		return certificate.NewCertificateData(fileutils.FilePath{Dir: filepath.Join(dir, "certs", "ns", "te"), FileName: name}, []byte(name))
	}
	a, b, c := cert("a.pem"), cert("b.pem"), cert("c.pem")
	list := certificate.NewCrtListData(files.CertListPath("shared"), []string{a.Path.FullPath()})
	require.NoError(t, files.WriteOnDisk(a))
	require.NoError(t, files.WriteCrtListOnDisk(list))
	runtime.crtLists[list.Path.FullPath()] = list.Content
	runtime.certs[a.Path.FullPath()] = string(a.Data)
	manager.certStorage = &failingCertStorage{CertificateMaintenance: files, failOnce: b.MapKey()}

	d := certOnlyDiffs()
	d.Created.Certs[b.MapKey()] = b
	want := []string{b.Path.FullPath()}
	if partial {
		d.Created.Certs[c.MapKey()] = c
		want = append(want, c.Path.FullPath())
	}
	d.Deleted.Certs[a.MapKey()] = a
	d.Updated.CrtLists[list.MapKey()] = certificate.NewCrtListData(list.Path, want)
	require.ErrorContains(t, manager.applyCfgUpdates(d), "simulated write error")
	require.Zero(t, client.starts)
	if partial {
		require.FileExists(t, c.Path.FullPath(), "the attempt still tries all PEM writes")
	}
	require.FileExists(t, a.Path.FullPath())
	entries, err := list.Path.ReadLines()
	require.NoError(t, err)
	require.Equal(t, list.Content, entries)
	require.Equal(t, entries, runtime.crtLists[list.Path.FullPath()])
	require.NotContains(t, runtime.certs, b.Path.FullPath())

	require.NoError(t, manager.applyCfgUpdates(d))
	require.Equal(t, 1, client.starts)
	require.NoFileExists(t, a.Path.FullPath())
	require.NotContains(t, runtime.certs, a.Path.FullPath())
	entries, err = list.Path.ReadLines()
	require.NoError(t, err)
	require.Equal(t, want, entries)
	require.ElementsMatch(t, entries, runtime.crtLists[list.Path.FullPath()])
}

// A renewal does not change the list. The queue must retry the PEM itself
// and deliver it to the runtime even without another Kubernetes event.
func TestApplyLoopRetriesCertificateRenewal(t *testing.T) {
	manager, client := newCertTestManager(t, &certOrderStorage{})
	manager.params.RuntimeUpdateHaproxy = true
	runtime := newFakeCertRuntime()
	manager.certRuntime = runtime
	dir := t.TempDir()
	files, err := storage.NewDefaultCertificateStorage(filepath.Join(dir, "certs"), filepath.Join(dir, "lists"), manager.logger, "test")
	require.NoError(t, err)
	path := fileutils.FilePath{Dir: filepath.Join(dir, "certs", "ns", "te"), FileName: "cert.pem"}
	require.NoError(t, files.WriteOnDisk(certificate.NewCertificateData(path, []byte("old"))))
	cert := certificate.NewCertificateData(path, []byte("renewed"))
	runtime.certs[path.FullPath()] = "old"
	manager.certStorage = &failingCertStorage{CertificateMaintenance: files, failOnce: cert.MapKey()}
	d := certOnlyDiffs()
	d.Updated.Certs[cert.MapKey()] = cert
	results := make(chan error, 4)
	loop := newApplyLoop(newAppliedSections(d.Updated), func(_ context.Context, set diffs.HaproxyConfDiffs) error {
		return manager.applyCfgUpdates(set)
	}, func(_ diffs.HaproxyConfDiffs, err error) { results <- err }, time.Now)
	loop.retryDelay = func(int) time.Duration { return time.Millisecond }
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go loop.run(ctx)
	loop.enqueue(d)
	for attempt := range 2 {
		select {
		case err := <-results:
			if attempt == 0 {
				require.ErrorContains(t, err, "simulated write error")
			} else {
				require.NoError(t, err)
			}
		case <-ctx.Done():
			t.Fatal("missing certificate apply result")
		}
	}
	require.NoError(t, loop.waitForIdle(ctx))
	require.Equal(t, 1, client.starts)
	content, err := os.ReadFile(path.FullPath())
	require.NoError(t, err)
	require.Equal(t, "renewed", string(content))
	require.Equal(t, string(content), runtime.certs[path.FullPath()])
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
