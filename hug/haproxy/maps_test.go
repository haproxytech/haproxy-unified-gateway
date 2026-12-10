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
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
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

// One failing map entry must not stop the pass: the entries after it are
// still pushed, and every failure is reported. A return-on-error here is
// what turned a single poisoned entry into collateral 404s for the innocent
// routes sharing its batch.
func TestSyncMapFileAccumulatesErrors(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := newTestManager(t, testManagerConfig{logger: logger})
	one := int32(1)
	entries := map[maps.EntryKey]*maps.EntryValue{}
	for _, hostname := range []string{"l1/a", "l1/b", "l1/c"} {
		entries[maps.EntryKey{Hostname: hostname}] = &maps.EntryValue{
			DesiredValue: map[string]*maps.WeightedValue{
				"be1": {ValueName: "be1", Weight: &one},
			},
		}
	}
	mapFile := maps.NewMapFileState(t.TempDir(), "listener_route_wildcard_match.map", logger)
	mapFile.Entries = entries

	var commands []string
	exec := func(command string) (string, error) {
		commands = append(commands, command)
		// Not "entry not found": the set→add fallback must not fire, so
		// each entry accounts for exactly one command.
		return "[2]: socket is broken", nil
	}

	err := mgr.syncMapFile(exec, "#9", mapFile)

	if err == nil {
		t.Fatal("syncMapFile() = nil, want the accumulated failures")
	}
	for _, hostname := range []string{"l1/a", "l1/b", "l1/c"} {
		if !strings.Contains(err.Error(), hostname) {
			t.Errorf("syncMapFile() error misses the %q entry: %q", hostname, err)
		}
	}
	if len(commands) != len(entries) {
		t.Errorf("executor ran %d commands, want %d: the entries after the first failure were never attempted: %v",
			len(commands), len(entries), commands)
	}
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
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	state := maps.NewMapFileState(t.TempDir(), "path_exact.map", logger)
	one := int32(1)
	state.Entries[maps.EntryKey{Hostname: "a.example", Path: "/"}] = &maps.EntryValue{
		DesiredValue: map[string]*maps.WeightedValue{"be": {ValueName: "be", Weight: &one}},
		DiffValue: map[string]*maps.IntentValue{
			"be": {WeightedValue: maps.WeightedValue{ValueName: "be", Weight: &one}, Operation: maps.Update},
		},
	}
	client := &mapOrderClient{checkedPath: state.Path.FullPath(), commitErr: errors.New("refused")}
	manager := newTestManager(t, testManagerConfig{
		client: client, logger: logger, params: params.Params{StoreMapsOnDisk: true},
	})
	changes := diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
		Maps:    map[string]*maps.MapFileState{state.Path.FullPath(): state},
	}

	require.Error(t, manager.applyCfgUpdates(changes))
	require.True(t, client.existedAtCommit, "the commit ran before the map file was written")
	require.FileExists(t, state.Path.FullPath())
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
// writing files, and vice versa.
func TestApplyMapsOnDiskHonoursTheStoreFlag(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	state := maps.NewMapFileState(t.TempDir(), "path_exact.map", logger)
	one := int32(1)
	state.Entries[maps.EntryKey{Hostname: "a.example"}] = &maps.EntryValue{
		DesiredValue: map[string]*maps.WeightedValue{"be": {ValueName: "be", Weight: &one}},
		DiffValue: map[string]*maps.IntentValue{
			"be": {WeightedValue: maps.WeightedValue{ValueName: "be", Weight: &one}, Operation: maps.Update},
		},
	}
	manager := newTestManager(t, testManagerConfig{logger: logger, params: params.Params{StoreMapsOnDisk: false}})

	require.NoError(t, manager.applyMapsOnDisk(map[string]*maps.MapFileState{state.Path.FullPath(): state}))
	require.NoFileExists(t, state.Path.FullPath())
}

func TestSyncMapsToRuntimeHonoursTheRuntimeFlag(t *testing.T) {
	state := maps.NewMapFileState(t.TempDir(), "path_exact.map", slog.New(slog.DiscardHandler))
	snapshots := map[string]*maps.MapFileState{state.Path.FullPath(): state}

	// A nil client would panic if the flag were ignored.
	manager := newTestManager(t, testManagerConfig{params: params.Params{RuntimeUpdateHaproxy: false}})
	require.NoError(t, manager.syncMapsToRuntime(snapshots))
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
	state := maps.NewMapFileState(t.TempDir(), "path_exact.map", slog.New(slog.DiscardHandler))
	one := int32(1)
	state.Entries[maps.EntryKey{Hostname: "a.example"}] = &maps.EntryValue{
		DesiredValue: map[string]*maps.WeightedValue{"be": {ValueName: "be", Weight: &one}},
	}
	runtime := &showFailingMapRuntime{}
	manager := newTestManager(t, testManagerConfig{
		params: params.Params{RuntimeUpdateHaproxy: true}, mapRuntime: runtime,
	})

	require.Error(t, manager.syncMapsToRuntime(map[string]*maps.MapFileState{state.Path.FullPath(): state}))
	require.Zero(t, runtime.execs, "no entry is pushed without the map IDs")
}

// A failed runtime map push is an optimization failure, not an apply failure:
// the file is committed, so the attempt reloads and reports success.
type failingMapRuntime struct{}

func (*failingMapRuntime) ShowMaps() (models.Maps, error) {
	return models.Maps{{ID: "9", File: "/maps/path_exact.map"}}, nil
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

func mapPushSet() (diffs.HaproxyConfDiffs, *maps.MapFileState) {
	logger := slog.New(slog.DiscardHandler)
	state := maps.NewMapFileState("/maps", "path_exact.map", logger)
	one := int32(1)
	state.Entries[maps.EntryKey{Hostname: "a.example", Path: "/"}] = &maps.EntryValue{
		DesiredValue: map[string]*maps.WeightedValue{"be": {ValueName: "be", Weight: &one}},
	}
	return diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
		Maps:    map[string]*maps.MapFileState{state.Path.FullPath(): state},
	}, state
}

func TestAFailedMapPushFallsBackToAReload(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	recorder := reload.NewRecorder(logger)
	process := &reloadRecordingProcess{}
	manager := newTestManager(t, testManagerConfig{
		client: &mapPushTestClient{}, process: process, logger: logger, reload: recorder,
		params: params.Params{RuntimeUpdateHaproxy: true}, mapRuntime: &failingMapRuntime{},
	})
	changes, _ := mapPushSet()

	require.NoError(t, manager.applyCfgUpdates(changes),
		"a runtime push failure must not fail an otherwise committed configuration")
	require.Equal(t, 1, process.reloads, "the file on disk is applied by one reload")
	require.False(t, recorder.NeedReload(), "the honoured reason is consumed, not left for the next idle wake")
}

func TestAFailedMapPushAndFailedReloadFailsTheAttempt(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	manager := newTestManager(t, testManagerConfig{
		client: &mapPushTestClient{}, process: &failingReloadProcess{}, logger: logger,
		reload: reload.NewRecorder(logger), params: params.Params{RuntimeUpdateHaproxy: true},
		mapRuntime: &failingMapRuntime{},
	})
	changes, _ := mapPushSet()

	require.Error(t, manager.applyCfgUpdates(changes),
		"when the reload fails too, the attempt has nothing left to repair the process")
}
