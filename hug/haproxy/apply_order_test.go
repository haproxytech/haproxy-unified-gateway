// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package haproxy

import (
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/process"
	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/stretchr/testify/require"
)

// orderRecorder records apply operations and the commit marker. The fakes
// around it panic on orderings the architecture forbids, so any test that
// exercises the apply path fails loudly on a reorder.
type orderRecorder struct {
	mu        sync.Mutex
	events    []string
	committed bool
}

func (r *orderRecorder) add(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *orderRecorder) isCommitted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.committed
}

func (r *orderRecorder) markCommitted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.committed = true
}

func (r *orderRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

type orderClient struct {
	api.HAProxyClient
	rec       *orderRecorder
	commitErr error
}

func (c *orderClient) APIStartTransaction() error {
	if c.rec.isCommitted() {
		panic("order: start transaction after commit")
	}
	c.rec.add("start")
	return nil
}

func (*orderClient) APIDisposeTransaction() {}

func (c *orderClient) APIFinalCommitTransaction() error {
	if c.rec.isCommitted() {
		panic("order: double commit")
	}
	c.rec.add("commit")
	c.rec.markCommitted()
	return c.commitErr
}

func (c *orderClient) frontendWrite(op, name string) {
	if c.rec.isCommitted() {
		panic("order: configuration edit after commit: " + op + " " + name)
	}
	c.rec.add(op + ":" + name)
}

func (c *orderClient) FrontendCreate(fe models.Frontend) error {
	c.frontendWrite("cfg:create", fe.Name)
	return nil
}

func (c *orderClient) FrontendEdit(fe models.Frontend) error {
	c.frontendWrite("cfg:edit", fe.Name)
	return nil
}

func (c *orderClient) FrontendDelete(name string) error {
	c.frontendWrite("cfg:delete", name)
	return nil
}

type orderProcess struct {
	process.Process
	rec *orderRecorder
}

func (p *orderProcess) Service(action string) (string, error) {
	if !p.rec.isCommitted() {
		panic("order: process " + action + " before commit")
	}
	p.rec.add("process:" + action)
	return "", nil
}

type orderMapsStorage struct {
	storage.MapsMaintenance
	rec     *orderRecorder
	baseDir string
}

func (m *orderMapsStorage) MapFilePath(frontendName, fileName string) string {
	m.rec.add("maps:write:" + frontendName + "/" + fileName)
	return filepath.Join(m.baseDir, frontendName+"_"+fileName)
}

func (m *orderMapsStorage) DeleteMapsDirectoryForFrontend(frontendName string) error {
	if !m.rec.isCommitted() {
		panic("order: maps directory removal before commit: " + frontendName)
	}
	m.rec.add("maps:delete:" + frontendName)
	return nil
}

func (*orderMapsStorage) RemoveOrphanMapsDirectories([]string) error { return nil }

type orderCertStorage struct {
	rec *orderRecorder
}

func (c *orderCertStorage) WriteOnDisk(cert certificate.CertificateData) error {
	if c.rec.isCommitted() {
		panic("order: certificate write after commit")
	}
	c.rec.add("cert:write:" + cert.Path.FileName)
	return nil
}

func (c *orderCertStorage) DeleteFromDisk(cert certificate.CertificateData) error {
	if !c.rec.isCommitted() {
		panic("order: certificate deletion before commit")
	}
	c.rec.add("cert:delete:" + cert.Path.FileName)
	return nil
}

func (c *orderCertStorage) DeleteEmptyCertsDir() error {
	if !c.rec.isCommitted() {
		panic("order: certificate directory cleanup before commit")
	}
	c.rec.add("cert:cleanup")
	return nil
}

func (c *orderCertStorage) DeleteCrtListFromDisk(data certificate.CrtListData) error {
	if !c.rec.isCommitted() {
		panic("order: crt-list deletion before commit")
	}
	c.rec.add("crtlist:delete:" + data.Path.FileName)
	return nil
}

func (c *orderCertStorage) WriteCrtListOnDisk(data certificate.CrtListData) error {
	if c.rec.isCommitted() {
		panic("order: crt-list write after commit")
	}
	c.rec.add("crtlist:write:" + data.Path.FileName)
	return nil
}

func newOrderManager(t *testing.T, rec *orderRecorder, client *orderClient) *AppManagerImpl {
	t.Helper()
	if client == nil {
		client = &orderClient{rec: rec}
	}
	return newTestManager(t, testManagerConfig{
		client:      client,
		process:     &orderProcess{rec: rec},
		mapsStorage: &orderMapsStorage{rec: rec, baseDir: t.TempDir()},
		certStorage: &orderCertStorage{rec: rec},
		params: params.Params{
			StoreMapsOnDisk:        true,
			StoreCertificateOnDisk: true,
		},
	})
}

func orderTestDiffs(t *testing.T) diffs.HaproxyConfDiffs {
	t.Helper()
	d := diffs.HaproxyConfDiffs{
		Created:    structured.NewStructuredConf(),
		Updated:    structured.NewStructuredConf(),
		Deleted:    structured.NewStructuredConf(),
		ReloadNeed: true,
		Maps: map[diffs.MapKey]diffs.MapFileDiff{
			{Frontend: "hug_http_80", File: "path_exact.map"}: {
				Entries: []diffs.MapEntryDiff{{Key: "/", Op: diffs.MapCreate, Value: "backend"}},
			},
		},
	}
	d.Created.Frontends["fe1"] = &models.Frontend{Name: "fe1"}
	d.Created.Certs["c.pem"] = certificate.NewCertificateData(
		futils.FilePath{Dir: t.TempDir(), FileName: "c.pem"}, []byte("pem"))
	d.Deleted.Frontends["old"] = &models.Frontend{Name: "old"}
	return d
}

// The apply order is the architecture invariant: files before the commit,
// deletions and process actions after it.
func TestApplyOrderInvariants(t *testing.T) {
	rec := &orderRecorder{}
	manager := newOrderManager(t, rec, nil)

	require.NoError(t, manager.applyCfgUpdates(orderTestDiffs(t)))
	require.Equal(t, []string{
		"maps:write:hug_http_80/path_exact.map",
		"cert:write:c.pem",
		"start",
		"cfg:create:fe1",
		"cfg:delete:old",
		"commit",
		"maps:delete:old",
		"cert:cleanup",
		"process:reload",
	}, rec.snapshot())
}

// A failed file write fails the attempt before the transaction starts: the
// configuration never commits over a missing file.
func TestWriteFailurePreventsCommit(t *testing.T) {
	rec := &orderRecorder{}
	client := &orderClient{rec: rec}
	manager := newOrderManager(t, rec, client)
	manager.certStorage = &failingCertWrite{certStorage: &orderCertStorage{rec: rec}}

	err := manager.applyCfgUpdates(orderTestDiffs(t))
	require.Error(t, err)
	require.NotContains(t, rec.snapshot(), "start")
	require.NotContains(t, rec.snapshot(), "commit")
}

type failingCertWrite struct {
	storage.CertificateMaintenance
	certStorage *orderCertStorage
}

func (*failingCertWrite) WriteOnDisk(certificate.CertificateData) error {
	return errors.New("disk full")
}

// A refused commit runs no post-commit work: the panicking fakes would fire
// on a deletion or a process call before the commit marker.
func TestCommitFailureRunsNoPostCommitWork(t *testing.T) {
	rec := &orderRecorder{}
	client := &orderClient{rec: rec, commitErr: errors.New("refused")}
	manager := newOrderManager(t, rec, client)

	err := manager.applyCfgUpdates(orderTestDiffs(t))
	require.Error(t, err)
	events := rec.snapshot()
	require.Contains(t, events, "commit")
	for _, event := range events {
		require.NotContains(t, event, "maps:delete")
		require.NotContains(t, event, "process:")
	}
}
