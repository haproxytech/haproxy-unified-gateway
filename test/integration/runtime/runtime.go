// Copyright 2019 HAProxy Technologies LLC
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

package truntime

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

//revive:disable:var-naming
const (
	STATS_PORT = 31024
)

//revive:enable:var-naming

type Runtime struct {
	SocketPath string
}

func NewRuntime(socketPath string) Runtime {
	return Runtime{
		SocketPath: socketPath,
	}
}

type GlobalHAProxyInfo struct {
	Pid     string
	Maxconn string
	Uptime  string
}

func (*Runtime) GetHAProxyMapCount(socketPath string, mapName string) (count int, err error) {
	var result []byte
	result, err = runtimeCommand(socketPath, "show map")
	if err != nil {
		return count, err
	}
	scanner := bufio.NewScanner(bytes.NewReader(result))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, mapName+".map") {
			r := regexp.MustCompile("entry_cnt=[0-9]*")
			match := r.FindString(line)
			nbr := strings.Split(match, "=")[1]
			count, err = strconv.Atoi(nbr)
			break
		}
	}
	return count, err
}

func GetGlobalHAProxyInfo(socketPath string) (info GlobalHAProxyInfo, err error) {
	var result []byte
	result, err = runtimeCommand(socketPath, "show info")
	if err != nil {
		return info, err
	}
	scanner := bufio.NewScanner(bytes.NewReader(result))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "Maxconn:"):
			info.Maxconn = strings.Split(line, ": ")[1]
		case strings.HasPrefix(line, "Uptime:"):
			info.Uptime = strings.Split(line, ": ")[1]
		case strings.HasPrefix(line, "Pid:"):
			info.Pid = strings.Split(line, ": ")[1]
		}
	}
	return info, err
}

func runtimeCommand(socketPath string, command string) (result []byte, err error) {
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_, err = conn.Write([]byte(command + "\n"))
	if err != nil {
		return result, err
	}
	result = make([]byte, 16384)
	_, err = conn.Read(result)
	if err != nil {
		return []byte{}, err
	}
	err = conn.Close()
	return result, err
}

// ServerStat is one server's row of `show stat <backend> 4 -1`, keyed by the
// columns a test reads.
type ServerStat struct {
	Name        string
	Status      string // UP, DOWN, MAINT, ...
	Weight      string
	Act         string
	CheckStatus string // L4OK, L4CON, L7OK, ...
	Addr        string
	Port        string
}

// GetBackendNames returns every backend name the runtime reports.
func GetBackendNames(socketPath string) ([]string, error) {
	result, err := runtimeCommand(socketPath, "show stat")
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(bytes.NewReader(result))
	if !scanner.Scan() {
		return nil, scanner.Err()
	}
	header := strings.TrimPrefix(scanner.Text(), "# ")
	columns := strings.Split(header, ",")
	nameIndex := -1
	for i, column := range columns {
		if column == "pxname" {
			nameIndex = i
			break
		}
	}
	if nameIndex < 0 {
		return nil, fmt.Errorf("unexpected show stat header %q", header)
	}
	seen := map[string]struct{}{}
	var names []string
	for scanner.Scan() {
		parts := strings.Split(scanner.Text(), ",")
		if nameIndex >= len(parts) || parts[nameIndex] == "" {
			continue
		}
		if _, ok := seen[parts[nameIndex]]; ok {
			continue
		}
		seen[parts[nameIndex]] = struct{}{}
		names = append(names, parts[nameIndex])
	}
	return names, scanner.Err()
}

// ServerState is one server's administrative state from `show servers state`.
type ServerState struct {
	Name       string
	AdminState string // ready, maint, drain
	Addr       string
	Port       string
}

// GetBackendServerStates returns the administrative state of one backend's
// servers. It reads the same table the controller verifies removals against,
// so a test can tell a server that is out of traffic (maint/drain) from one
// that is still ready.
func GetBackendServerStates(socketPath, backend string) ([]ServerState, error) {
	result, err := runtimeCommand(socketPath, "show servers state "+backend)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(result)), "\n")
	if len(lines) < 2 || lines[0] != "1" || !strings.HasPrefix(lines[1], "# ") {
		return nil, errors.New("invalid runtime server-state version or header")
	}
	columns := strings.Fields(strings.TrimPrefix(lines[1], "# "))
	index := make(map[string]int, len(columns))
	for i, column := range columns {
		index[column] = i
	}
	field := func(fields []string, name string) string {
		i, ok := index[name]
		if !ok || i >= len(fields) {
			return ""
		}
		return fields[i]
	}

	var states []ServerState
	for _, line := range lines[2:] {
		fields := strings.Fields(line)
		if len(fields) != len(columns) {
			continue
		}
		adminMask, err := strconv.ParseUint(field(fields, "srv_admin_state"), 10, 64)
		if err != nil {
			return nil, err
		}
		// FMAINT, IMAINT and RMAINT are effective maintenance. CMAINT only
		// records the startup configuration; HMAINT a runtime FQDN change.
		admin := "ready"
		switch {
		case adminMask&(0x01|0x02|0x20) != 0:
			admin = "maint"
		case adminMask&(0x08|0x10) != 0:
			admin = "drain"
		}
		states = append(states, ServerState{
			Name:       field(fields, "srv_name"),
			AdminState: admin,
			Addr:       field(fields, "srv_addr"),
			Port:       field(fields, "srv_port"),
		})
	}
	return states, nil
}

// GetBackendServerStats returns the runtime rows of one backend's servers,
// so a test can assert their state and not just their number.
func GetBackendServerStats(socketPath, backend string) ([]ServerStat, error) {
	result, err := runtimeCommand(socketPath, "show stat "+backend+" 4 -1")
	if err != nil {
		return nil, err
	}

	scanner := bufio.NewScanner(bytes.NewReader(result))
	if !scanner.Scan() {
		return nil, scanner.Err()
	}
	header := strings.TrimPrefix(scanner.Text(), "# ")
	columns := strings.Split(header, ",")
	index := make(map[string]int, len(columns))
	for i, column := range columns {
		index[column] = i
	}
	if _, ok := index["svname"]; !ok {
		return nil, fmt.Errorf("unexpected show stat header %q", header)
	}
	field := func(parts []string, name string) string {
		i, ok := index[name]
		if !ok || i >= len(parts) {
			return ""
		}
		return parts[i]
	}

	var stats []ServerStat
	for scanner.Scan() {
		parts := strings.Split(scanner.Text(), ",")
		if len(parts) < len(columns) {
			continue
		}
		stats = append(stats, ServerStat{
			Name:        field(parts, "svname"),
			Status:      field(parts, "status"),
			Weight:      field(parts, "weight"),
			Act:         field(parts, "act"),
			CheckStatus: field(parts, "check_status"),
			Addr:        field(parts, "addr"),
			Port:        field(parts, "port"),
		})
	}
	return stats, scanner.Err()
}

func GetServers(socketPath string, backend string) ([]string, error) {
	var result []byte
	command := "show stat " + backend + " 4 -1"
	result, err := runtimeCommand(socketPath, command)
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(bytes.NewReader(result))
	servers := make([]string, 0)
	i := 0
	for scanner.Scan() {
		line := scanner.Text()
		if i == 0 {
			// Skip the first line which contains column headers
			i++
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) >= 2 {
			servers = append(servers, parts[1])
		}
	}
	return servers, nil
}
