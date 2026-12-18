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
	"maps"
	"strconv"
	"strings"

	cp_params "github.com/haproxytech/client-native/v6/config-parser/params"
	"github.com/haproxytech/client-native/v6/configuration"
	cn_options "github.com/haproxytech/client-native/v6/configuration/options"
	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/internal/ownercheck"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"

	"github.com/imdario/mergo"
)

// BufferSize is the default value of HAProxy tune.bufsize.
const BufferSize = 16000

// serverRuntimeOps is the slice of the runtime client the server reconciler
// needs. The real client satisfies it; a test provides a small state machine.
type serverRuntimeOps interface {
	ExecuteRaw(command string) (string, error)
	AddServer(backend, server, command string) error
	EnableServerHealth(backend, server string) error
	EnableAgentCheck(backend, server string) error
	EnableServer(backend, server string) error
}

// pendingServerRemoval is a server the running process still holds although the
// committed configuration no longer declares it: its deletion was refused while
// connections drain. It is retried without replaying the configuration.
type pendingServerRemoval struct {
	Backend string
	Server  string
}

// applyServers reconciles the desired server sets of the backends this set
// creates or updates against the running process. A transport failure only
// forces a reload: the committed configuration already carries the right set.
func (h *AppManagerImpl) applyServers(_ context.Context, d diffs.HaproxyConfDiffs, haproxyTechDefaults *models.Defaults) error {
	if !h.params.RuntimeUpdateHaproxy {
		return nil
	}

	backends := make(map[string]*models.Backend, len(d.Created.Backends)+len(d.Updated.Backends))
	maps.Copy(backends, d.Created.Backends)
	maps.Copy(backends, d.Updated.Backends)

	var errs utils.Errors
	for _, backend := range backends {
		if err := h.applyBackendServers(backend, haproxyTechDefaults); err != nil {
			var commandError *runtimeCommandError
			var stateError *serverStateError
			if errors.As(err, &commandError) || errors.As(err, &stateError) {
				h.reload.SetDynamicServerStateUpdateFailure("backend %s", backend.Name)
				h.reload.SetReload("runtime server state update failed")
				errs.Add(err)
				continue
			}
			// The socket is unreachable or the reply is unusable: the file is
			// committed, so a reload converges the process.
			h.reload.SetReload("runtime server state update failed")
			h.logger.LogAttrs(context.Background(), slog.LevelWarn,
				"runtime server update failed, reloading",
				logging.LogAttrBackendName(backend.Name), logging.LogAttrError(err))
		}
	}
	return errs.Result()
}

// applyBackendServers brings one backend's running servers in line with the
// desired set: new servers are added, changed ones get their address and state,
// absent ones are drained and removed.
func (h *AppManagerImpl) applyBackendServers(backend *models.Backend, haproxyTechDefaults *models.Defaults) error {
	if backend == nil {
		return nil
	}
	states, err := h.runtimeServerStates(backend.Name)
	if err != nil {
		return err
	}

	// Activate returning endpoints before retiring the last working server.
	for name, server := range backend.Servers {
		state, present := states[name]
		if !present {
			if err := h.runtimeCreateServer(backend.Name, server, backend.DefaultServer, haproxyTechDefaults); err != nil {
				return err
			}
			continue
		}
		port := 0
		if server.Port != nil {
			port = int(*server.Port)
		}
		if state.Address == server.Address && state.Port == port && state.AdminState == "ready" {
			continue
		}
		if err := h.setServerReady(backend.Name, name, server.Address, port); err != nil {
			return err
		}
	}

	for name, state := range states {
		if _, desired := backend.Servers[name]; desired {
			continue
		}
		if _, deferred := h.pendingServerRemoval(backend.Name, name); deferred {
			continue
		}
		if err := h.retireServer(backend.Name, name, state); err != nil {
			return err
		}
	}
	return nil
}

// retireServer takes one undesired server out of traffic and removes it. A
// deletion refused while draining becomes a pending removal; an unconfirmed
// maintenance is an error, because the server may still serve traffic.
func (h *AppManagerImpl) retireServer(backendName, serverName string, state runtimeServerState) error {
	if state.AdminState != "maint" {
		if err := h.setServerMaint(backendName, serverName); err != nil {
			return err
		}
		states, err := h.runtimeServerStates(backendName)
		if err != nil {
			return err
		}
		if current, present := states[serverName]; present && current.AdminState != "maint" {
			return &serverStateError{fmt.Errorf("server %s/%s is still %s after maintenance", backendName, serverName, current.AdminState)}
		}
	}

	err := h.deleteRuntimeServer(backendName, serverName)
	if err == nil || runtimeTargetAbsent(err) {
		h.clearServerRemoval(pendingServerRemoval{Backend: backendName, Server: serverName})
		return nil
	}
	if commandError, ok := errors.AsType[*runtimeCommandError](err); ok {
		if strings.Contains(commandError.message, "Only servers in maintenance mode") {
			// The reply contradicts the maintenance just confirmed: the server
			// still accepts traffic, so this is not a safe drain.
			return err
		}
		h.deferServerRemoval(backendName, serverName)
		h.logger.LogAttrs(context.Background(), slog.LevelInfo,
			"server removal deferred until connections drain",
			logging.LogAttrBackendName(backendName), logging.LogAttrServerName(serverName))
		return nil
	}
	return err
}

func (h *AppManagerImpl) deferServerRemoval(backend, server string) {
	h.serverMu.Lock()
	defer h.serverMu.Unlock()
	if h.pendingServerRemovals == nil {
		h.pendingServerRemovals = map[string]map[string]struct{}{}
	}
	if h.pendingServerRemovals[backend] == nil {
		h.pendingServerRemovals[backend] = map[string]struct{}{}
	}
	h.pendingServerRemovals[backend][server] = struct{}{}
}

func (h *AppManagerImpl) pendingServerRemoval(backend, server string) (struct{}, bool) {
	h.serverMu.Lock()
	defer h.serverMu.Unlock()
	servers, ok := h.pendingServerRemovals[backend]
	if !ok {
		return struct{}{}, false
	}
	_, ok = servers[server]
	return struct{}{}, ok
}

func (h *AppManagerImpl) hasPendingServerRemovals() bool {
	h.serverMu.Lock()
	defer h.serverMu.Unlock()
	for _, servers := range h.pendingServerRemovals {
		if len(servers) > 0 {
			return true
		}
	}
	return false
}

// retryPendingServerRemovals re-probes the runtime table and retries every
// deferred deletion. It reports whether any removal still remains. An
// unreachable socket forces a reload; the entries stay queued until the table
// confirms absence.
func (h *AppManagerImpl) retryPendingServerRemovals(ctx context.Context) bool {
	ownercheck.Check(ownercheck.Applier)
	h.serverMu.Lock()
	pending := make([]pendingServerRemoval, 0)
	for backend, servers := range h.pendingServerRemovals {
		for server := range servers {
			pending = append(pending, pendingServerRemoval{Backend: backend, Server: server})
		}
	}
	h.serverMu.Unlock()

	for _, removal := range pending {
		select {
		case <-ctx.Done():
			return h.hasPendingServerRemovals()
		default:
		}
		states, err := h.runtimeServerStates(removal.Backend)
		if err != nil {
			h.reload.SetReload("runtime server removal retry failed")
			continue
		}
		if _, present := states[removal.Server]; !present {
			h.clearServerRemoval(removal)
			continue
		}
		if err := h.retireServer(removal.Backend, removal.Server, states[removal.Server]); err != nil {
			// Every failure forces the reload: the pending queue is the only
			// carrier of this deletion, so silence would leave the server serving.
			h.reload.SetReload("runtime server removal retry failed")
			h.logger.LogAttrs(ctx, slog.LevelWarn, "pending server removal retry failed",
				logging.LogAttrBackendName(removal.Backend),
				logging.LogAttrServerName(removal.Server),
				logging.LogAttrError(err))
			continue
		}
	}
	return h.hasPendingServerRemovals()
}

func (h *AppManagerImpl) clearServerRemoval(removal pendingServerRemoval) {
	h.serverMu.Lock()
	defer h.serverMu.Unlock()
	delete(h.pendingServerRemovals[removal.Backend], removal.Server)
	if len(h.pendingServerRemovals[removal.Backend]) == 0 {
		delete(h.pendingServerRemovals, removal.Backend)
	}
}

// The native transport trims response framing and can lose a read error, so a
// command's own empty reply proves nothing. A trailing show info gives every
// batch a recognizable completion that can be validated.
const runtimeCompletionCommand = ";show info"

var runtimeStateColumns = strings.Fields("be_id be_name srv_id srv_name srv_addr srv_op_state srv_admin_state " +
	"srv_uweight srv_iweight srv_time_since_last_change srv_check_status srv_check_result " +
	"srv_check_health srv_check_state srv_agent_state bk_f_forced_id srv_f_forced_id srv_fqdn " +
	"srv_port srvrecord srv_use_ssl srv_check_port srv_check_addr srv_agent_addr srv_agent_port")

type runtimeCommandError struct {
	message string
}

// serverStateError is a logical failure: the removed server is still serving,
// or maintenance could not be confirmed. Both this and a transport failure force
// the reload; the state error is additionally reported in the result.
type serverStateError struct{ err error }

func (e *serverStateError) Error() string { return e.err.Error() }
func (e *serverStateError) Unwrap() error { return e.err }

func (e *runtimeCommandError) Error() string {
	return "runtime command failed: " + e.message
}

func rawRuntimeError(result string) error {
	for rawLine := range strings.SplitSeq(result, "\n") {
		line := strings.TrimSpace(rawLine)
		if len(line) > 4 {
			switch line[:4] {
			case "[3]:", "[2]:", "[1]:", "[0]:":
				return &runtimeCommandError{message: strings.TrimSpace(line[4:])}
			}
		}
	}
	return nil
}

func runtimeTargetAbsent(err error) bool {
	var commandError *runtimeCommandError
	if !errors.As(err, &commandError) {
		return false
	}
	switch commandError.message {
	case "Can't find backend.", "No such backend.", "No such server.":
		return true
	}
	return false
}

func runtimeServerTarget(backendName, serverName string) (string, error) {
	for _, name := range []string{backendName, serverName} {
		if name == "" || strings.ContainsAny(name, " \t\r\n;/") {
			return "", fmt.Errorf("invalid runtime backend/server name %q", name)
		}
	}
	return backendName + "/" + serverName, nil
}

func splitRuntimeInfo(result string) (body, info string, err error) {
	body, info = "", result
	if !strings.HasPrefix(info, "Name: ") {
		boundary := strings.LastIndex(result, "\n\nName: ")
		if boundary < 0 {
			return "", "", errors.New("incomplete runtime reply: no completion trailer")
		}
		body, info = result[:boundary], result[boundary+2:]
	}
	name, version, found := strings.Cut(info, "\n")
	if !found || strings.TrimSpace(strings.TrimPrefix(name, "Name: ")) == "" ||
		!strings.HasPrefix(version, "Version: ") ||
		strings.TrimSpace(strings.TrimPrefix(strings.SplitN(version, "\n", 2)[0], "Version: ")) == "" {
		return "", "", errors.New("incomplete runtime completion reply")
	}
	return body, info, nil
}

func (h *AppManagerImpl) executeRuntimeCommand(command string) (string, error) {
	if strings.ContainsAny(command, "\r\n") {
		return "", errors.New("invalid newline in runtime command")
	}
	result, err := h.serverRuntime.ExecuteRaw(strings.TrimRight(command, ";") + runtimeCompletionCommand)
	if err != nil {
		return "", err
	}
	body, _, err := splitRuntimeInfo(result)
	if err != nil {
		return "", fmt.Errorf("%w for %q", err, command)
	}
	if err := rawRuntimeError(body); err != nil {
		return "", err
	}
	return strings.TrimSpace(body), nil
}

type runtimeServerState struct {
	AdminState string
	Address    string
	Port       int
}

// runtimeServerStates validates the whole version-1 table and reports every
// server of the backend. A malformed or truncated table is an error, never an
// absence.
func (h *AppManagerImpl) runtimeServerStates(backendName string) (map[string]runtimeServerState, error) {
	table, err := h.executeRuntimeCommand("show servers state " + backendName)
	if err != nil {
		if runtimeTargetAbsent(err) {
			return map[string]runtimeServerState{}, nil
		}
		return nil, err
	}
	return parseRuntimeServerState(table, backendName)
}

func parseRuntimeServerState(result, backendName string) (map[string]runtimeServerState, error) {
	found := make(map[string]runtimeServerState)

	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) < 2 || lines[0] != "1" || !strings.HasPrefix(lines[1], "# ") {
		return nil, errors.New("invalid runtime server-state version or header")
	}
	columns := strings.Fields(strings.TrimPrefix(lines[1], "# "))
	if len(columns) < len(runtimeStateColumns) {
		return nil, errors.New("incomplete runtime server-state header")
	}
	for i, column := range runtimeStateColumns {
		if columns[i] != column {
			return nil, fmt.Errorf("unexpected runtime server-state column %q", columns[i])
		}
	}

	for _, line := range lines[2:] {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != len(columns) {
			return nil, fmt.Errorf("incomplete runtime server-state row %q", line)
		}
		if _, err := strconv.ParseInt(fields[0], 10, 64); err != nil || (backendName != "" && fields[1] != backendName) {
			return nil, fmt.Errorf("invalid runtime server-state backend %q", line)
		}
		if _, err := strconv.ParseUint(fields[2], 10, 64); err != nil {
			return nil, fmt.Errorf("invalid runtime server id %q", fields[2])
		}
		adminMask, err := strconv.ParseUint(fields[6], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid runtime administrative state %q", fields[6])
		}
		port, err := strconv.ParseInt(fields[18], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid runtime server port %q", fields[18])
		}
		admin := "ready"
		if adminMask&(0x01|0x02|0x20) != 0 {
			admin = "maint"
		} else if adminMask&(0x08|0x10) != 0 {
			admin = "drain"
		}
		if _, duplicate := found[fields[3]]; duplicate {
			return nil, fmt.Errorf("duplicate runtime server %q", fields[3])
		}
		found[fields[3]] = runtimeServerState{AdminState: admin, Address: fields[4], Port: int(port)}
	}
	return found, nil
}

func (h *AppManagerImpl) setServerMaint(backendName, serverName string) error {
	return h.setServers([]RuntimeServerStateData{{
		BackendName: backendName, ServerName: serverName, IP: "127.0.0.1", Port: 1, State: "maint",
	}})
}

func (h *AppManagerImpl) setServerReady(backendName, serverName, address string, port int) error {
	return h.setServers([]RuntimeServerStateData{{
		BackendName: backendName, ServerName: serverName, IP: address, Port: port, State: "ready",
	}})
}

// RuntimeServerStateData is one server's address and administrative state.
type RuntimeServerStateData struct {
	BackendName string
	ServerName  string
	IP          string
	State       string
	Port        int
}

func (h *AppManagerImpl) setServers(servers []RuntimeServerStateData) error {
	if len(servers) == 0 {
		return nil
	}
	var sb strings.Builder
	for _, server := range servers {
		if strings.ContainsAny(server.IP, ";\r\n \t") ||
			(server.State != "ready" && server.State != "maint" && server.State != "drain") {
			return errors.New("invalid runtime server address or state")
		}
		if _, err := runtimeServerTarget(server.BackendName, server.ServerName); err != nil {
			return err
		}
		sb.WriteString("set server ")
		sb.WriteString(server.BackendName)
		sb.WriteString("/")
		sb.WriteString(server.ServerName)
		sb.WriteString(" addr ")
		sb.WriteString(server.IP)
		if server.Port > 0 {
			sb.WriteString(" port ")
			sb.WriteString(strconv.Itoa(server.Port))
		}
		sb.WriteString(";set server ")
		sb.WriteString(server.BackendName)
		sb.WriteString("/")
		sb.WriteString(server.ServerName)
		sb.WriteString(" state ")
		sb.WriteString(server.State)
		sb.WriteString(";")
	}
	_, err := h.executeRuntimeCommand(sb.String())
	if err != nil {
		return fmt.Errorf("runtime server state update failed: %w", err)
	}
	return nil
}

func (h *AppManagerImpl) deleteRuntimeServer(backendName, serverName string) error {
	target, err := runtimeServerTarget(backendName, serverName)
	if err != nil {
		return err
	}
	_, err = h.executeRuntimeCommand("del server " + target)
	if err != nil {
		return err
	}
	states, err := h.runtimeServerStates(backendName)
	if err != nil {
		return err
	}
	if state, present := states[serverName]; present && state.AdminState != "maint" {
		return &serverStateError{fmt.Errorf("server %s is still %s after deletion", target, state.AdminState)}
	}
	h.logger.LogAttrs(context.Background(), slog.LevelDebug,
		"Runtime delete of server success",
		logging.LogAttrBackendName(backendName), logging.LogAttrServerName(serverName))
	return nil
}

// runtimeCreateServer adds one desired server and enables it, merging the
// default-server options the running process needs.
func (h *AppManagerImpl) runtimeCreateServer(
	backendName string, server models.Server, defaultServer *models.DefaultServer, haproxyTechDefaults *models.Defaults,
) error {
	var command strings.Builder
	command.WriteString(server.Address)
	if server.Port != nil {
		command.WriteString(":")
		command.WriteString(strconv.FormatInt(*server.Port, 10))
	}
	if server.Maintenance == "enabled" {
		command.WriteString(" disabled")
	}

	mergedDefaultServer := &models.DefaultServer{}
	if haproxyTechDefaults != nil && haproxyTechDefaults.DefaultServer != nil {
		err := mergo.MergeWithOverwrite(mergedDefaultServer, haproxyTechDefaults.DefaultServer)
		if err != nil {
			h.logger.LogAttrs(context.Background(), slog.LevelError,
				"runtime - add server . Failed to merge with haproxytech defaults",
				logging.LogAttrBackendName(backendName), logging.LogAttrServerName(server.Name))
		}
	}
	if defaultServer != nil {
		if err := mergo.MergeWithOverwrite(mergedDefaultServer, defaultServer); err != nil {
			h.logger.LogAttrs(context.Background(), slog.LevelError,
				"runtime - add server . Failed to merge with backend default-server",
				logging.LogAttrBackendName(backendName), logging.LogAttrServerName(server.Name))
		}
		command.WriteString(" ")
		command.WriteString(serializeDefaultServerOptions(mergedDefaultServer))
	}

	runtimeClient := h.serverRuntime
	if err := runtimeClient.AddServer(backendName, server.Name, command.String()); err != nil {
		return err
	}
	if defaultServer != nil && defaultServer.Check == "enabled" {
		if err := runtimeClient.EnableServerHealth(backendName, server.Name); err != nil {
			return err
		}
	}
	if defaultServer != nil && defaultServer.AgentCheck == "enabled" {
		if err := runtimeClient.EnableAgentCheck(backendName, server.Name); err != nil {
			return err
		}
	}
	if server.Maintenance != "enabled" {
		if err := runtimeClient.EnableServer(backendName, server.Name); err != nil {
			return err
		}
	}
	return nil
}

func serializeDefaultServerOptions(s *models.DefaultServer) string {
	serverParams := configuration.SerializeServerParams(s.ServerParams, &cn_options.ConfigurationOptions{
		PreferredTimeSuffix: "d",
	})
	return cp_params.ServerOptionsString(serverParams)
}
