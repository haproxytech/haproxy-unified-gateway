// Copyright 2026 HAProxy Technologies LLC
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

package haproxy

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/stretchr/testify/require"
)

// The runtime CLI splits commands on ';' and consumes a lone '\' before other
// characters. Map keys and values must therefore escape both, or the stored
// entry is truncated at the first ';' — which is how conditional route
// values, being ';'-delimited candidate lists, first broke in conformance.
func TestEscapeForRuntime(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain key", "l1/r1/", "l1/r1/"},
		{"conditional value", "~1;h=version:e:one>be1;>be2", `~1\;h=version:e:one>be1\;>be2`},
		{"semicolon in path", "l1/r1/api;v1/", `l1/r1/api\;v1/`},
		{"json value", `{"a":"wr","l":"be1:1"}`, `{"a":"wr","l":"be1:1"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Values escape backslashes; keys keep the historical
			// backslash handling and only gain ';' escaping.
			if got := escapeValueForRuntime(tt.in); got != tt.want {
				t.Errorf("escapeValueForRuntime(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestEscapeValueForRuntimeBackslash(t *testing.T) {
	// A backslash must survive the CLI's own unescaping.
	if got := escapeValueForRuntime(`a\b;c`); got != `a\\b\;c` {
		t.Errorf("got %q, want %q", got, `a\\b\;c`)
	}
}

func TestEscapeSlashForRuntimeSemicolon(t *testing.T) {
	if got := escapeSlashForRuntime("l1/r1/a;b"); got != `l1/r1/a\;b` {
		t.Errorf("got %q, want %q", got, `l1/r1/a\;b`)
	}
}

// rawMapCommand must accept the empty and plain replies HAProxy sends for
// successful map edits, and turn the "[N]:"-prefixed replies its socket
// framing produces for errors -- 'entry not found.' among them, which the
// set-then-add fallback matches -- into errors carrying that text.
func TestRawMapCommand(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		execErr error
		wantErr string
	}{
		{name: "empty reply is success", out: ""},
		{name: "plain reply is success", out: "some data"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command := "set map #9 key value"
			exec := func(string) (string, error) { return tt.out, tt.execErr }
			if err := rawMapCommand(exec, command); err != nil {
				t.Errorf("rawMapCommand() = %q, want nil", err)
			}
		})
	}

	testsWithError := []struct {
		name    string
		out     string
		execErr error
		wantErr string
	}{
		{
			name:    "entry not found is an error",
			out:     "[1]: entry not found.\n",
			wantErr: "entry not found",
		},
		{
			name:    "any severity code is an error",
			out:     "[3]: No such backend.\n",
			wantErr: "No such backend",
		},
		{
			name:    "transport error is wrapped with the command",
			execErr: errors.New("connection refused"),
			wantErr: "connection refused",
		},
	}
	for _, tt := range testsWithError {
		t.Run(tt.name, func(t *testing.T) {
			command := "set map #9 key value"
			exec := func(string) (string, error) { return tt.out, tt.execErr }
			err := rawMapCommand(exec, command)
			if err == nil {
				t.Fatalf("rawMapCommand() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("rawMapCommand() = %q, want error containing %q", err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), command) {
				t.Errorf("rawMapCommand() = %q, want the command in the error", err)
			}
		})
	}
}

func newMapsTestManager(t *testing.T, baseDir string, cfg testManagerConfig) *AppManagerImpl {
	t.Helper()
	if cfg.logger == nil {
		cfg.logger = slog.New(slog.DiscardHandler)
	}
	if cfg.mapsStorage == nil {
		cfg.mapsStorage = storage.NewMapsStorage(cfg.logger, baseDir, storage.StructureTypeMapsDefault)
	}
	return newTestManager(t, cfg)
}

func testMapKey() diffs.MapKey {
	return diffs.MapKey{Frontend: "fe", File: "path_exact.map"}
}

func testMapPath(baseDir string, key diffs.MapKey) string {
	return filepath.Join(baseDir, key.Frontend, key.File)
}

// Entries are applied to the file's current key set: update in place, create
// adds, delete removes, and the result is rendered canonically.
func TestApplyMapsOnDiskAppliesEntriesToExistingFile(t *testing.T) {
	baseDir := t.TempDir()
	manager := newMapsTestManager(t, baseDir, testManagerConfig{
		params: params.Params{StoreMapsOnDisk: true},
	})
	key := testMapKey()
	path := testMapPath(baseDir, key)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("a.example/ be-old\nc.example/ be\n"), 0o644))

	diff := diffs.MapFileDiff{Entries: []diffs.MapEntryDiff{
		{Key: "a.example/", Op: diffs.MapUpdate, Value: "be-new"},
		{Key: "b.example/", Op: diffs.MapCreate, Value: "be-b"},
		{Key: "c.example/", Op: diffs.MapDelete},
	}}
	require.NoError(t, manager.applyMapsOnDisk(map[diffs.MapKey]diffs.MapFileDiff{key: diff}))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "a.example/ be-new\nb.example/ be-b\n", string(content))
}

// A file the applier has never written starts from an empty base; the entries
// are the whole file.
func TestApplyMapsOnDiskCreatesMissingFileFromEntries(t *testing.T) {
	baseDir := t.TempDir()
	manager := newMapsTestManager(t, baseDir, testManagerConfig{
		params: params.Params{StoreMapsOnDisk: true},
	})
	key := testMapKey()
	diff := diffs.MapFileDiff{Entries: []diffs.MapEntryDiff{
		{Key: "b.example/", Op: diffs.MapCreate, Value: "be-b"},
		{Key: "a.example/", Op: diffs.MapCreate, Value: "be-a"},
	}}
	require.NoError(t, manager.applyMapsOnDisk(map[diffs.MapKey]diffs.MapFileDiff{key: diff}))

	content, err := os.ReadFile(testMapPath(baseDir, key))
	require.NoError(t, err)
	require.Equal(t, "a.example/ be-a\nb.example/ be-b\n", string(content))
}

// A delivery with no entries still creates the empty placeholder the
// configuration references.
func TestApplyMapsOnDiskCreatesEmptyPlaceholder(t *testing.T) {
	baseDir := t.TempDir()
	manager := newMapsTestManager(t, baseDir, testManagerConfig{
		params: params.Params{StoreMapsOnDisk: true},
	})
	key := testMapKey()
	require.NoError(t, manager.applyMapsOnDisk(map[diffs.MapKey]diffs.MapFileDiff{key: {}}))

	content, err := os.ReadFile(testMapPath(baseDir, key))
	require.NoError(t, err)
	require.Empty(t, content)
}

// Applying an entry that renders the same bytes must not write the file. The
// directory is made read-only: a write would fail.
func TestApplyMapsOnDiskDoesNotRewriteUnchangedFile(t *testing.T) {
	baseDir := t.TempDir()
	manager := newMapsTestManager(t, baseDir, testManagerConfig{
		params: params.Params{StoreMapsOnDisk: true},
	})
	key := testMapKey()
	path := testMapPath(baseDir, key)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("a.example/ be\n"), 0o644))
	require.NoError(t, os.Chmod(filepath.Dir(path), 0o555))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o755) })

	diff := diffs.MapFileDiff{Entries: []diffs.MapEntryDiff{
		{Key: "a.example/", Op: diffs.MapUpdate, Value: "be"},
	}}
	require.NoError(t, manager.applyMapsOnDisk(map[diffs.MapKey]diffs.MapFileDiff{key: diff}))
}

// An unsafe key or value would break the "key value\n" framing; it is skipped,
// and the safe entries of the same delivery are still written.
func TestApplyMapsOnDiskSkipsUnsafeEntries(t *testing.T) {
	baseDir := t.TempDir()
	manager := newMapsTestManager(t, baseDir, testManagerConfig{
		params: params.Params{StoreMapsOnDisk: true},
	})
	key := testMapKey()
	diff := diffs.MapFileDiff{Entries: []diffs.MapEntryDiff{
		{Key: "bad key", Op: diffs.MapCreate, Value: "be"},
		{Key: "good.example/", Op: diffs.MapCreate, Value: "line\nbreak"},
		{Key: "ok.example/", Op: diffs.MapCreate, Value: "be"},
	}}
	require.NoError(t, manager.applyMapsOnDisk(map[diffs.MapKey]diffs.MapFileDiff{key: diff}))

	content, err := os.ReadFile(testMapPath(baseDir, key))
	require.NoError(t, err)
	require.Equal(t, "ok.example/ be\n", string(content))
}

// mapOrderClient records whether the map file exists when the commit runs.
type mapOrderClient struct {
	api.HAProxyClient
	commitErr       error
	checkedPath     string
	existedAtCommit bool
}

func (*mapOrderClient) APIStartTransaction() error  { return nil }
func (*mapOrderClient) APIDisposeTransaction()      {}
func (*mapOrderClient) FrontendDelete(string) error { return nil }

func (c *mapOrderClient) APIFinalCommitTransaction() error {
	if c.checkedPath != "" {
		_, err := os.Stat(c.checkedPath)
		c.existedAtCommit = err == nil
	}
	return c.commitErr
}

// A committed configuration must never reference a missing map file: the write
// happens before the commit, even when that commit is then refused.
func TestApplyMapsOnDiskHappensBeforeCommit(t *testing.T) {
	baseDir := t.TempDir()
	key := testMapKey()
	path := testMapPath(baseDir, key)
	client := &mapOrderClient{checkedPath: path, commitErr: errors.New("refused")}
	manager := newMapsTestManager(t, baseDir, testManagerConfig{
		client: client, params: params.Params{StoreMapsOnDisk: true},
	})
	changes := diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
		Maps: map[diffs.MapKey]diffs.MapFileDiff{
			key: {Entries: []diffs.MapEntryDiff{{Key: "a.example/", Op: diffs.MapCreate, Value: "be"}}},
		},
	}

	require.Error(t, manager.applyCfgUpdates(changes))
	require.True(t, client.existedAtCommit, "the commit ran before the map file was written")
	require.FileExists(t, path)
}

// The reverse direction: the maps directory of a deleted frontend is removed only
// after the commit that no longer declares it.
func TestDeletedFrontendMapsRemovedOnlyAfterCommit(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	baseDir := t.TempDir()
	mapsStorage := storage.NewMapsStorage(logger, baseDir, storage.StructureTypeMapsDefault)
	frontendName := "hug_http_31080"
	frontendMapsDir := filepath.Join(baseDir, frontendName)
	require.NoError(t, os.MkdirAll(frontendMapsDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(frontendMapsDir, "path_exact.map"), []byte("/ be\n"), 0o644))

	deletion := diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}
	deletion.Deleted.Frontends[frontendName] = &models.Frontend{Name: frontendName}

	client := &mapOrderClient{commitErr: errors.New("refused")}
	manager := newTestManager(t, testManagerConfig{
		client: client, mapsStorage: mapsStorage, logger: logger,
	})

	require.Error(t, manager.applyCfgUpdates(deletion))
	require.DirExists(t, frontendMapsDir, "a refused commit must keep the maps of the frontend it still declares")

	client.commitErr = nil
	require.NoError(t, manager.applyCfgUpdates(deletion))
	require.NoDirExists(t, frontendMapsDir)
}

// The write and push paths must stay behind the same flags as before the move:
// a deployment that only pushes through the runtime socket must not start
// writing files.
func TestApplyMapsOnDiskHonoursTheStoreFlag(t *testing.T) {
	baseDir := t.TempDir()
	key := testMapKey()
	manager := newMapsTestManager(t, baseDir, testManagerConfig{
		params: params.Params{StoreMapsOnDisk: false},
	})
	diff := diffs.MapFileDiff{Entries: []diffs.MapEntryDiff{
		{Key: "a.example/", Op: diffs.MapCreate, Value: "be"},
	}}
	require.NoError(t, manager.applyMapsOnDisk(map[diffs.MapKey]diffs.MapFileDiff{key: diff}))
	require.NoFileExists(t, testMapPath(baseDir, key))
}

// One failing map entry must not stop the pass: the entries after it are
// still pushed, and every failure is reported.
func TestSyncMapFileAccumulatesErrors(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := newTestManager(t, testManagerConfig{logger: logger})
	diff := diffs.MapFileDiff{Entries: []diffs.MapEntryDiff{
		{Key: "l1/a", Op: diffs.MapUpdate, Value: "be1"},
		{Key: "l1/b", Op: diffs.MapUpdate, Value: "be1"},
		{Key: "l1/c", Op: diffs.MapUpdate, Value: "be1"},
	}}

	var commands []string
	exec := func(command string) (string, error) {
		commands = append(commands, command)
		// Not "entry not found": the set→add fallback must not fire, so
		// each entry accounts for exactly one command.
		return "[2]: socket is broken", nil
	}

	err := mgr.syncMapFile(exec, "#9", "path_exact.map", diff)

	if err == nil {
		t.Fatal("syncMapFile() = nil, want the accumulated failures")
	}
	for _, key := range []string{"l1/a", "l1/b", "l1/c"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("syncMapFile() error misses the %q entry: %q", key, err)
		}
	}
	if len(commands) != len(diff.Entries) {
		t.Errorf("executor ran %d commands, want %d: the entries after the first failure were never attempted: %v",
			len(commands), len(diff.Entries), commands)
	}
}

// Deletes use del map; creates and updates use set map, with the add fallback
// when the entry is not in the runtime map yet.
func TestSyncMapFileSendsOneCommandPerOperation(t *testing.T) {
	mgr := newTestManager(t, testManagerConfig{logger: slog.New(slog.DiscardHandler)})
	diff := diffs.MapFileDiff{Entries: []diffs.MapEntryDiff{
		{Key: "a.example/", Op: diffs.MapCreate, Value: "be-a"},
		{Key: "b.example/", Op: diffs.MapUpdate, Value: "be-b"},
		{Key: "c.example/", Op: diffs.MapDelete},
	}}

	var commands []string
	exec := func(command string) (string, error) {
		commands = append(commands, command)
		return "", nil
	}
	require.NoError(t, mgr.syncMapFile(exec, "#9", "path_exact.map", diff))
	require.Equal(t, []string{
		"set map #9 a.example/ be-a",
		"set map #9 b.example/ be-b",
		"del map #9 c.example/",
	}, commands)
}

// An entry missing from the runtime map is added after set refuses it.
func TestSyncMapFileFallsBackToAdd(t *testing.T) {
	mgr := newTestManager(t, testManagerConfig{logger: slog.New(slog.DiscardHandler)})
	diff := diffs.MapFileDiff{Entries: []diffs.MapEntryDiff{
		{Key: "a.example/", Op: diffs.MapCreate, Value: "be"},
	}}

	var commands []string
	exec := func(command string) (string, error) {
		commands = append(commands, command)
		if strings.HasPrefix(command, "set map") {
			return "[1]: entry not found", nil
		}
		return "", nil
	}
	require.NoError(t, mgr.syncMapFile(exec, "#9", "path_exact.map", diff))
	require.Equal(t, []string{
		"set map #9 a.example/ be",
		"add map #9 a.example/ be",
	}, commands)
}

// mapPushSet builds a set whose one map key resolves to /maps/fe/path_exact.map
// in the test storage and in the runtime fake.
func mapPushSet() (diffs.HaproxyConfDiffs, diffs.MapKey) {
	key := diffs.MapKey{Frontend: "fe", File: "path_exact.map"}
	return diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
		Maps: map[diffs.MapKey]diffs.MapFileDiff{
			key: {Entries: []diffs.MapEntryDiff{{Key: "a.example/", Op: diffs.MapUpdate, Value: "be"}}},
		},
	}, key
}

func newMapPushTestManager(t *testing.T, cfg testManagerConfig) *AppManagerImpl {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	cfg.logger = logger
	cfg.mapsStorage = storage.NewMapsStorage(logger, "/maps", storage.StructureTypeMapsDefault)
	return newTestManager(t, cfg)
}

// The map IDs come from one show maps. A failure there must fail the pass so the
// caller reloads; returning nil would report the payload delivered while no
// entry was pushed.
type showFailingMapRuntime struct{ execs int }

func (*showFailingMapRuntime) ShowMaps() (models.Maps, error) {
	return nil, errors.New("socket unavailable")
}

func (f *showFailingMapRuntime) ExecuteRaw(string) (string, error) {
	f.execs++
	return "", nil
}

func TestSyncMapsToRuntimeFailsWhenShowMapsFails(t *testing.T) {
	changes, _ := mapPushSet()
	runtime := &showFailingMapRuntime{}
	manager := newMapPushTestManager(t, testManagerConfig{
		params: params.Params{RuntimeUpdateHaproxy: true}, mapRuntime: runtime,
	})

	require.Error(t, manager.syncMapsToRuntime(changes.Maps))
	require.Zero(t, runtime.execs, "no entry is pushed without the map IDs")
}

// A map the running process has not loaded yet is left to the reload; an
// unknown map must not fail the pass.
type recordingMapRuntime struct {
	shown models.Maps
	execs []string
}

func (r *recordingMapRuntime) ShowMaps() (models.Maps, error) { return r.shown, nil }

func (r *recordingMapRuntime) ExecuteRaw(command string) (string, error) {
	r.execs = append(r.execs, command)
	return "", nil
}

// A map the running process has not loaded yet cannot receive the entries: the
// file on disk is the source of truth, so the pass must ask for the reload that
// loads it rather than leave the process stale.
func TestSyncMapsToRuntimeReloadsForAMapTheProcessDoesNotLoad(t *testing.T) {
	changes, _ := mapPushSet()
	runtime := &recordingMapRuntime{shown: models.Maps{{ID: "9", File: "/other/map.map"}}}
	manager := newMapPushTestManager(t, testManagerConfig{
		params: params.Params{RuntimeUpdateHaproxy: true}, mapRuntime: runtime,
	})
	require.NoError(t, manager.syncMapsToRuntime(changes.Maps))
	require.Empty(t, runtime.execs)
	require.True(t, manager.reload.NeedReload(),
		"a changed map the process does not load is handed to a reload")
}

func TestSyncMapsToRuntimeHonoursTheRuntimeFlag(t *testing.T) {
	changes, _ := mapPushSet()
	// A nil client would panic if the flag were ignored.
	manager := newTestManager(t, testManagerConfig{params: params.Params{RuntimeUpdateHaproxy: false}})
	require.NoError(t, manager.syncMapsToRuntime(changes.Maps))
}

// A failed runtime map push is an optimization failure, not an apply failure:
// the file is committed, so the attempt reloads and reports success.
type failingMapRuntime struct{}

func (*failingMapRuntime) ShowMaps() (models.Maps, error) {
	return models.Maps{{ID: "9", File: "/maps/fe/path_exact.map"}}, nil
}

func (*failingMapRuntime) ExecuteRaw(string) (string, error) {
	return "[1]: unknown command\n", nil
}

type mapPushTestClient struct{ api.HAProxyClient }

func (*mapPushTestClient) APIStartTransaction() error       { return nil }
func (*mapPushTestClient) APIFinalCommitTransaction() error { return nil }
func (*mapPushTestClient) APIDisposeTransaction()           {}
func (*mapPushTestClient) DefaultsSectionGet(string) (*models.Defaults, error) {
	return &models.Defaults{}, nil
}

type reloadRecordingProcess struct {
	noReloadProcess
	reloads int
}

func (p *reloadRecordingProcess) Service(name string) (string, error) {
	if name == "reload" {
		p.reloads++
	}
	return "", nil
}

type failingReloadProcess struct{ noReloadProcess }

func (*failingReloadProcess) Service(string) (string, error) {
	return "", errors.New("reload refused")
}

func TestAFailedMapPushFallsBackToAReload(t *testing.T) {
	recorder := reload.NewRecorder(slog.New(slog.DiscardHandler))
	process := &reloadRecordingProcess{}
	manager := newMapPushTestManager(t, testManagerConfig{
		client: &mapPushTestClient{}, process: process, reload: recorder,
		params: params.Params{RuntimeUpdateHaproxy: true}, mapRuntime: &failingMapRuntime{},
	})
	changes, _ := mapPushSet()

	require.NoError(t, manager.applyCfgUpdates(changes),
		"a runtime push failure must not fail an otherwise committed configuration")
	require.Equal(t, 1, process.reloads, "the file on disk is applied by one reload")
	require.False(t, recorder.NeedReload(), "the honoured reason is consumed, not left for the next idle wake")
}

func TestAFailedMapPushAndFailedReloadFailsTheAttempt(t *testing.T) {
	manager := newMapPushTestManager(t, testManagerConfig{
		client: &mapPushTestClient{}, process: &failingReloadProcess{},
		reload: reload.NewRecorder(slog.New(slog.DiscardHandler)),
		params: params.Params{RuntimeUpdateHaproxy: true}, mapRuntime: &failingMapRuntime{},
	})
	changes, _ := mapPushSet()

	require.Error(t, manager.applyCfgUpdates(changes),
		"when the reload fails too, the attempt has nothing left to repair the process")
}

// countingMapRuntime records whether the runtime map API was consulted at all.
type countingMapRuntime struct {
	shows int
	execs int
}

func (r *countingMapRuntime) ShowMaps() (models.Maps, error) {
	r.shows++
	return models.Maps{}, nil
}

func (r *countingMapRuntime) ExecuteRaw(string) (string, error) {
	r.execs++
	return "", nil
}

// frontendReloadClient fakes the API client for the create path: committing a
// frontend records the reload reason the real client records.
type frontendReloadClient struct {
	api.HAProxyClient
	rec reload.Recorder
}

func (*frontendReloadClient) APIStartTransaction() error       { return nil }
func (*frontendReloadClient) APIFinalCommitTransaction() error { return nil }
func (*frontendReloadClient) APIDisposeTransaction()           {}

func (c *frontendReloadClient) FrontendCreate(frontend models.Frontend) error {
	c.rec.SetReload("Frontend upserted %s", frontend.Name)
	return nil
}

func (*frontendReloadClient) DefaultsSectionGet(string) (*models.Defaults, error) {
	return &models.Defaults{}, nil
}

// A committed configuration that already needs a reload must not wait on the
// runtime socket first: the reload is what loads the file and the map files
// written before the commit, and a stale socket reply can otherwise delay it
// past the convergence window of the data plane.
func TestAPendingReloadSkipsTheRuntimePushes(t *testing.T) {
	recorder := reload.NewRecorder(slog.New(slog.DiscardHandler))
	process := &reloadRecordingProcess{}
	runtime := &countingMapRuntime{}
	manager := newMapPushTestManager(t, testManagerConfig{
		client: &frontendReloadClient{rec: recorder}, process: process, reload: recorder,
		params: params.Params{RuntimeUpdateHaproxy: true}, mapRuntime: runtime,
	})
	changes, _ := mapPushSet()
	changes.Created.Frontends["fe"] = &models.Frontend{Name: "fe", Mode: "http"}

	require.NoError(t, manager.applyCfgUpdates(changes))
	require.Equal(t, 1, process.reloads,
		"the reload applies the file and the map files it references")
	require.Zero(t, runtime.shows, "a pending reload must not wait on the runtime socket")
}
