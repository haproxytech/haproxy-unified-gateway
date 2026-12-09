// Copyright 2025 HAProxy Technologies LLC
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
	"fmt"
	"strconv"
	"strings"
)

// The native transport trims response framing and can lose a read error, so a
// command's own empty reply proves nothing. A trailing show info gives every
// batch a recognizable completion that can be validated, and makes a truncated
// reply visible instead of being read as success.
const runtimeCompletionCommand = ";show info"

// runtimeStateColumns is the version-1 `show servers state` header. Its full
// length is checked: a shorter header means a truncated reply, and a missing
// server row must never be read as proof of absence.
var runtimeStateColumns = strings.Fields("be_id be_name srv_id srv_name srv_addr srv_op_state srv_admin_state " +
	"srv_uweight srv_iweight srv_time_since_last_change srv_check_status srv_check_result " +
	"srv_check_health srv_check_state srv_agent_state bk_f_forced_id srv_f_forced_id srv_fqdn " +
	"srv_port srvrecord srv_use_ssl srv_check_port srv_check_addr srv_agent_addr srv_agent_port")

// runtimeCommandError is a command failed by HAProxy, as opposed to a
// transport failure. The message is HAProxy's own reason.
type runtimeCommandError struct {
	message string
}

func (e *runtimeCommandError) Error() string {
	return "runtime command failed: " + e.message
}

// rawRuntimeError finds an error line anywhere in a reply. Checking only the
// first line missed failures of later commands in a batch, which is how a
// server could stay READY while its removal was reported as done.
func rawRuntimeError(result string) error {
	for rawLine := range strings.SplitSeq(result, "\n") {
		line := strings.TrimSpace(rawLine)
		if len(line) >= 4 {
			switch line[:4] {
			case "[3]:", "[2]:", "[1]:", "[0]:":
				return &runtimeCommandError{message: strings.TrimSpace(line[4:])}
			}
		}
	}
	return nil
}

// runtimeTargetAbsent reports whether the command failed because its target
// does not exist, which is the desired outcome for a deletion.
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

// runtimeServerTarget validates and joins a backend/server pair for a command.
func runtimeServerTarget(backendName, serverName string) (string, error) {
	for _, name := range []string{backendName, serverName} {
		if name == "" || strings.ContainsAny(name, " \t\r\n;/") {
			return "", fmt.Errorf("invalid runtime backend/server name %q", name)
		}
	}
	return backendName + "/" + serverName, nil
}

// splitRuntimeInfo separates the reply body from the show info completion
// trailer. The native transport trims leading empty replies, so a silent
// command's reply starts directly with the trailer.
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

// executeRuntimeCommand runs one command (or a batch) with a completion
// barrier, validating the whole reply before reporting success.
func (b *HaproxyConfMgrImpl) executeRuntimeCommand(command string) (string, error) {
	if strings.ContainsAny(command, "\r\n") {
		return "", errors.New("invalid newline in runtime command")
	}
	runtime := b.haproxyClient.RuntimeClient()
	result, err := runtime.ExecuteRaw(strings.TrimRight(command, ";") + runtimeCompletionCommand)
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

// runtimeServerState is what the state table says about one server. Presence is
// carried by the map the parser returns: a validated table that lacks the row
// proves absence, an invalid one proves nothing.
type runtimeServerState struct {
	AdminState string
}

// parseRuntimeServerState validates the whole version-1 table, then reports the
// requested servers. A malformed or truncated table is an error, never an
// absence.
func parseRuntimeServerState(result, backendName string, serverNames []string) (map[string]runtimeServerState, error) {
	wanted := make(map[string]struct{}, len(serverNames))
	for _, name := range serverNames {
		wanted[name] = struct{}{}
	}
	found := make(map[string]runtimeServerState, len(serverNames))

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
		// FMAINT, IMAINT and RMAINT are effective maintenance. CMAINT only
		// records the startup configuration and remains set after enable;
		// HMAINT records a runtime FQDN change, not traffic eligibility.
		admin := "ready"
		if adminMask&(0x01|0x02|0x20) != 0 {
			admin = "maint"
		} else if adminMask&(0x08|0x10) != 0 {
			admin = "drain"
		}
		if _, ok := wanted[fields[3]]; ok {
			if _, duplicate := found[fields[3]]; duplicate {
				return nil, fmt.Errorf("duplicate runtime server %q", fields[3])
			}
			found[fields[3]] = runtimeServerState{AdminState: admin}
		}
	}
	return found, nil
}
