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
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- protocol parsing (moved with the code from k8s/gate) ---

func TestRawRuntimeErrorFindsAnyLine(t *testing.T) {
	t.Run("an error after a silent successful command", func(t *testing.T) {
		err := rawRuntimeError("\n[3]: Server 'be/SRV_1' not found.\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})
	t.Run("no error in a silent reply", func(t *testing.T) {
		assert.NoError(t, rawRuntimeError("\n\n"))
	})
	t.Run("every severity prefix is an error", func(t *testing.T) {
		for _, prefix := range []string{"[0]:", "[1]:", "[2]:", "[3]:"} {
			assert.Error(t, rawRuntimeError(prefix+" something went wrong"), prefix)
		}
	})
}

func TestSplitRuntimeInfo(t *testing.T) {
	const info = "Name: HAProxy\nVersion: 3.0.0\nRelease_date: 2024/05/01\n"

	t.Run("a command body followed by the completion trailer", func(t *testing.T) {
		body, gotInfo, err := splitRuntimeInfo("1\n# be_id be_name\nrow\n\n" + info)
		require.NoError(t, err)
		assert.Equal(t, "1\n# be_id be_name\nrow", body)
		assert.Equal(t, info, gotInfo)
	})
	t.Run("a silent command starts with the trailer", func(t *testing.T) {
		body, _, err := splitRuntimeInfo(info)
		require.NoError(t, err)
		assert.Empty(t, body)
	})
	t.Run("a missing trailer cannot be read as success", func(t *testing.T) {
		_, _, err := splitRuntimeInfo("[3]: partial reply")
		assert.Error(t, err)
	})
	t.Run("a truncated trailer cannot be read as success", func(t *testing.T) {
		_, _, err := splitRuntimeInfo("body\n\nName: HAProxy\nVersion: ")
		assert.Error(t, err)
	})
}

func TestRuntimeTarget(t *testing.T) {
	_, err := runtimeServerTarget("be", "SRV_1")
	require.NoError(t, err)
	for _, name := range []string{"", "be srv", "be;srv", "be/srv"} {
		_, err := runtimeServerTarget(name, "SRV_1")
		assert.Error(t, err, name)
	}
}

func TestRuntimeTargetAbsent(t *testing.T) {
	for _, message := range []string{"Can't find backend.", "No such backend.", "No such server."} {
		assert.True(t, runtimeTargetAbsent(&runtimeCommandError{message: message}), message)
	}
	assert.False(t, runtimeTargetAbsent(&runtimeCommandError{message: "Only servers in maintenance mode can be removed."}))
	assert.False(t, runtimeTargetAbsent(assert.AnError))
}

const stateHeader = "# be_id be_name srv_id srv_name srv_addr srv_op_state srv_admin_state " +
	"srv_uweight srv_iweight srv_time_since_last_change srv_check_status srv_check_result " +
	"srv_check_health srv_check_state srv_agent_state bk_f_forced_id srv_f_forced_id srv_fqdn " +
	"srv_port srvrecord srv_use_ssl srv_check_port srv_check_addr srv_agent_addr srv_agent_port"

func stateRow(name, admin string) string {
	return "1 be 2 " + name + " 10.0.0.1 2 " + admin + " 1 1 0 0 0 0 0 0 0 0 - 8080 - 0 0 - - -"
}

func TestParseRuntimeServerState(t *testing.T) {
	table := "1\n" + stateHeader + "\n" + stateRow("SRV_1", "0") + "\n" + stateRow("SRV_2", "2") + "\n"

	t.Run("reports every server of the backend", func(t *testing.T) {
		states, err := parseRuntimeServerState(table, "be")
		require.NoError(t, err)
		assert.Equal(t, runtimeServerState{AdminState: "ready", Address: "10.0.0.1", Port: 8080}, states["SRV_1"])
		assert.Equal(t, runtimeServerState{AdminState: "maint", Address: "10.0.0.1", Port: 8080}, states["SRV_2"])
	})

	t.Run("CMAINT alone is not maintenance", func(t *testing.T) {
		states, err := parseRuntimeServerState("1\n"+stateHeader+"\n"+stateRow("SRV_1", "4")+"\n", "be")
		require.NoError(t, err)
		assert.Equal(t, "ready", states["SRV_1"].AdminState)
	})

	t.Run("drain is reported as such", func(t *testing.T) {
		states, err := parseRuntimeServerState("1\n"+stateHeader+"\n"+stateRow("SRV_1", "8")+"\n", "be")
		require.NoError(t, err)
		assert.Equal(t, "drain", states["SRV_1"].AdminState)
	})

	t.Run("a malformed table proves nothing", func(t *testing.T) {
		for name, table := range map[string]string{
			"missing version": "be_id be_name\n",
			"short header":    "1\n# be_id be_name\n",
			"short row":       "1\n" + stateHeader + "\n1 be 2 SRV_1\n",
			"wrong backend":   "1\n" + stateHeader + "\n1 other 2 SRV_1 10.0.0.1 2 0 1 1 0 0 0 0 0 0 0 0 - 8080 - 0 0 - - -\n",
			"bad admin":       "1\n" + stateHeader + "\n1 be 2 SRV_1 10.0.0.1 2 x 1 1 0 0 0 0 0 0 0 0 - 8080 - 0 0 - - -\n",
			"duplicate":       "1\n" + stateHeader + "\n" + stateRow("SRV_1", "0") + "\n" + stateRow("SRV_1", "0") + "\n",
		} {
			t.Run(name, func(t *testing.T) {
				_, err := parseRuntimeServerState(table, "be")
				assert.Error(t, err)
			})
		}
	})
}

// --- the reconciler ---

type fakeServer struct {
	address string
	port    int
	admin   string
}

type fakeServerRuntime struct {
	mu           sync.Mutex
	servers      map[string]map[string]*fakeServer
	refuseDelete map[string]struct{}
	transportErr error
	ignoreMaint  bool
	adds         []string
	commands     []string
	healthOn     []string
	agentOn      []string
	enabled      []string
}

func newFakeServerRuntime() *fakeServerRuntime {
	return &fakeServerRuntime{servers: map[string]map[string]*fakeServer{}, refuseDelete: map[string]struct{}{}}
}

func (f *fakeServerRuntime) put(backend, server, address string, port int, admin string) {
	if f.servers[backend] == nil {
		f.servers[backend] = map[string]*fakeServer{}
	}
	f.servers[backend][server] = &fakeServer{address: address, port: port, admin: admin}
}

func (f *fakeServerRuntime) ExecuteRaw(command string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, command)
	if f.transportErr != nil {
		return "", f.transportErr
	}
	command = strings.TrimSuffix(command, runtimeCompletionCommand)
	var body strings.Builder
	for part := range strings.SplitSeq(command, ";") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "show servers state "):
			backend := strings.TrimPrefix(part, "show servers state ")
			body.WriteString("1\n" + stateHeader + "\n")
			for name, srv := range f.servers[backend] {
				admin := "0"
				if srv.admin == "maint" {
					admin = "2"
				}
				body.WriteString(fmt.Sprintf("1 %s 2 %s %s 2 %s 1 1 0 0 0 0 0 0 0 0 - %d - 0 0 - - -\n",
					backend, name, srv.address, admin, srv.port))
			}
		case strings.HasPrefix(part, "set server "):
			fields := strings.Fields(part)
			backend, server := splitRuntimeTarget(fields[2])
			if f.servers[backend] == nil {
				f.servers[backend] = map[string]*fakeServer{}
			}
			srv := f.servers[backend][server]
			if srv == nil {
				srv = &fakeServer{admin: "ready"}
				f.servers[backend][server] = srv
			}
			switch fields[3] {
			case "addr":
				srv.address = fields[4]
				for i := 5; i+1 < len(fields); i++ {
					if fields[i] == "port" {
						srv.port, _ = strconv.Atoi(fields[i+1])
					}
				}
			case "state":
				if !(f.ignoreMaint && fields[4] == "maint") {
					srv.admin = fields[4]
				}
			}
		case strings.HasPrefix(part, "del server "):
			target := strings.TrimPrefix(part, "del server ")
			if _, refuse := f.refuseDelete[target]; refuse {
				body.WriteString("[1]: Server is draining connections.\n")
				continue
			}
			backend, server := splitRuntimeTarget(target)
			delete(f.servers[backend], server)
		}
	}
	if body.Len() == 0 {
		return "Name: HAProxy\nVersion: 3.0.0\n", nil
	}
	return body.String() + "\nName: HAProxy\nVersion: 3.0.0\n", nil
}

func (f *fakeServerRuntime) AddServer(backend, server, command string) error {
	f.recordAddedServer(backend, server, command)
	return nil
}

func (f *fakeServerRuntime) EnableServerHealth(backend, server string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.healthOn = append(f.healthOn, backend+"/"+server)
	return nil
}

func (f *fakeServerRuntime) EnableAgentCheck(backend, server string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentOn = append(f.agentOn, backend+"/"+server)
	return nil
}

func (f *fakeServerRuntime) EnableServer(backend, server string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enabled = append(f.enabled, backend+"/"+server)
	return nil
}

func splitRuntimeTarget(target string) (backend, server string) {
	parts := strings.SplitN(target, "/", 2)
	if len(parts) != 2 {
		return target, ""
	}
	return parts[0], parts[1]
}

func (f *fakeServerRuntime) recordAddedServer(backend, server, command string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adds = append(f.adds, server)
	if f.servers[backend] == nil {
		f.servers[backend] = map[string]*fakeServer{}
	}
	hostPort := strings.Fields(command)[0]
	if i := strings.LastIndex(hostPort, ":"); i > 0 {
		f.servers[backend][server] = &fakeServer{
			address: hostPort[:i], port: atoi(hostPort[i+1:]), admin: "ready",
		}
	}
}

func atoi(s string) int {
	v, _ := strconv.Atoi(s)
	return v
}

type fakeDefaultsClient struct{ api.HAProxyClient }

func (*fakeDefaultsClient) DefaultsSectionGet(string) (*models.Defaults, error) {
	return &models.Defaults{}, nil
}

func newServerTestManager(t *testing.T, runtime *fakeServerRuntime) (*AppManagerImpl, reload.Recorder) {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	recorder := reload.NewRecorder(logger)
	manager := newTestManager(t, testManagerConfig{
		client: &fakeDefaultsClient{}, logger: logger, reload: recorder,
		params: params.Params{RuntimeUpdateHaproxy: true}, serverRuntime: runtime,
	})
	return manager, recorder
}

func serverSet(backend string, servers map[string]models.Server) diffs.HaproxyConfDiffs {
	d := diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}
	d.Updated.Backends[backend] = &models.Backend{Name: backend, Servers: servers}
	return d
}

func server(name, address string, port int64) models.Server {
	return models.Server{Name: name, Address: address, Port: &port}
}

func TestApplyServersReconcilesAgainstTheRunningProcess(t *testing.T) {
	runtime := newFakeServerRuntime()
	runtime.put("be", "b", "10.0.0.2", 80, "ready")
	runtime.put("be", "c", "10.0.0.3", 80, "ready")
	manager, _ := newServerTestManager(t, runtime)

	err := manager.applyServers(t.Context(), serverSet("be", map[string]models.Server{
		"a": server("a", "10.0.0.1", 80),
		"b": server("b", "10.0.0.2", 80),
	}), &models.Defaults{})

	require.NoError(t, err)
	require.Contains(t, runtime.adds, "a", "a server absent from the process is added")
	require.NotContains(t, runtime.servers["be"], "c", "a server the set dropped is removed")
	require.Contains(t, runtime.servers["be"], "b")
}

// The runtime server push stays behind its flag: a deployment that relies on
// the reload alone must not touch the socket, even when a set changed.
func TestApplyServersHonoursTheRuntimeFlag(t *testing.T) {
	runtime := newFakeServerRuntime()
	runtime.put("be", "a", "10.0.0.1", 80, "ready")
	manager := newTestManager(t, testManagerConfig{
		params: params.Params{RuntimeUpdateHaproxy: false}, serverRuntime: runtime,
	})

	require.NoError(t, manager.applyServers(t.Context(), serverSet("be", map[string]models.Server{
		"b": server("b", "10.0.0.2", 80),
	}), &models.Defaults{}))
	require.Empty(t, runtime.commands, "no runtime command runs when runtime updates are off")
}

// A server added at runtime must get the checks its backend declares: the
// health and agent checks of a default-server are enabled separately from the
// add, and skipping them leaves the server out of rotation.
func TestApplyServersEnablesTheChecksOfACreatedServer(t *testing.T) {
	runtime := newFakeServerRuntime()
	manager, _ := newServerTestManager(t, runtime)
	d := diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}
	d.Updated.Backends["be"] = &models.Backend{
		Name:          "be",
		Servers:       map[string]models.Server{"a": server("a", "10.0.0.1", 80)},
		DefaultServer: &models.DefaultServer{Check: "enabled", AgentCheck: "enabled"},
	}

	require.NoError(t, manager.applyServers(t.Context(), d, &models.Defaults{}))
	require.Equal(t, []string{"be/a"}, runtime.healthOn)
	require.Equal(t, []string{"be/a"}, runtime.agentOn)
	require.Equal(t, []string{"be/a"}, runtime.enabled)
}

// A deletion refused while the server drains is not an apply failure: the
// commit is correct. It is retried without replaying the configuration.
func TestApplyServersDefersADrainingRemoval(t *testing.T) {
	runtime := newFakeServerRuntime()
	runtime.put("be", "c", "10.0.0.3", 80, "ready")
	runtime.refuseDelete["be/c"] = struct{}{}
	manager, _ := newServerTestManager(t, runtime)

	require.NoError(t, manager.applyServers(t.Context(), serverSet("be", nil), &models.Defaults{}))
	require.True(t, manager.hasPendingServerRemovals())
	require.Contains(t, runtime.servers["be"], "c")

	delete(runtime.refuseDelete, "be/c")
	require.False(t, manager.retryPendingServerRemovals(t.Context()))
	require.NotContains(t, runtime.servers["be"], "c")
}

// An unreachable socket is recovered by the reload the committed file makes
// possible, not by replaying the set.
func TestApplyServersForcesAReloadWhenTheSocketIsUnreachable(t *testing.T) {
	runtime := newFakeServerRuntime()
	runtime.transportErr = errors.New("connection refused")
	manager, recorder := newServerTestManager(t, runtime)

	require.NoError(t, manager.applyServers(t.Context(), serverSet("be", map[string]models.Server{
		"a": server("a", "10.0.0.1", 80),
	}), &models.Defaults{}))
	require.True(t, recorder.NeedReload())
}

// A server that stays READY after the maintenance command may still serve
// traffic: this is a real failure, and the attempt reloads.
func TestApplyServersFailsWhenMaintenanceCannotBeConfirmed(t *testing.T) {
	runtime := newFakeServerRuntime()
	runtime.put("be", "c", "10.0.0.3", 80, "ready")
	runtime.ignoreMaint = true
	manager, _ := newServerTestManager(t, runtime)

	require.Error(t, manager.applyServers(t.Context(), serverSet("be", nil), &models.Defaults{}))
}

var _ = context.Background

// A retry of a deferred removal that still cannot progress — maintenance not
// confirmed, or a transport error — must force the reload: the pending queue is
// the only carrier of that deletion, so silence means the server serves forever.
func TestPendingServerRemovalRetryFailureForcesAReload(t *testing.T) {
	runtime := newFakeServerRuntime()
	runtime.put("be", "c", "10.0.0.3", 80, "ready")
	runtime.ignoreMaint = true
	manager, recorder := newServerTestManager(t, runtime)
	manager.pendingServerRemovals = map[string]map[string]struct{}{"be": {"c": {}}}

	require.True(t, manager.retryPendingServerRemovals(t.Context()))
	require.True(t, recorder.NeedReload(),
		"a pending removal that cannot progress must force the reload")
}

// An existing server whose endpoint address changes (pod restart, node drain)
// must be updated in the running process, not left pointing at the old IP.
func TestApplyServersUpdatesAChangedAddress(t *testing.T) {
	runtime := newFakeServerRuntime()
	runtime.put("be", "a", "10.0.0.9", 80, "ready")
	manager, _ := newServerTestManager(t, runtime)

	require.NoError(t, manager.applyServers(t.Context(), serverSet("be", map[string]models.Server{
		"a": server("a", "10.0.0.1", 8080),
	}), &models.Defaults{}))

	require.Equal(t, "10.0.0.1", runtime.servers["be"]["a"].address)
	require.Equal(t, 8080, runtime.servers["be"]["a"].port)
}
