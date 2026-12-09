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

package base

import (
	"strings"

	truntime "github.com/haproxytech/haproxy-unified-gateway/test/integration/runtime"
)

// BackendNamed resolves the backend whose name starts with prefix. A backend
// merged with a Backend CR carries a content hash in its name, which a fixture
// cannot know; its generated prefix can.
func (b *BaseSuite) BackendNamed(prefix string) string {
	var name string
	ok := b.Eventually(func() bool {
		names, err := truntime.GetBackendNames(b.test.RuntimeSocketPath)
		if err != nil {
			return false
		}
		for _, candidate := range names {
			if strings.HasPrefix(candidate, prefix) {
				name = candidate
				return true
			}
		}
		return false
	}, timeout, interval)
	b.Require().True(ok, "no backend starts with %q", prefix)
	return name
}

// ExpectBackendServerStates waits until the backend has want healthy servers
// in the runtime: UP (never MAINT or DOWN), administratively ready (not
// maint/drain), active, default weight, with a resolved address and a passing
// check. ExpectServers needs the exact server names, which a backend whose
// endpoints are allocated per run cannot know.
func (b *BaseSuite) ExpectBackendServerStates(backend string, want int) {
	b.ExpectBackendServerStatesWithWeight(backend, want, "1")
}

// ExpectBackendServerStatesWithWeight is ExpectBackendServerStates for a
// backend whose servers carry a non-default weight, such as one tuned by a
// Backend CR's default_server.weight.
func (b *BaseSuite) ExpectBackendServerStatesWithWeight(backend string, want int, weight string) {
	var stats []truntime.ServerStat
	var states []truntime.ServerState
	healthy := func() bool {
		if len(stats) != want || len(states) != want {
			return false
		}
		admin := make(map[string]string, len(states))
		for _, state := range states {
			admin[state.Name] = state.AdminState
		}
		for _, server := range stats {
			if server.Status != "UP" || server.Act != "1" || server.Weight != weight {
				return false
			}
			if admin[server.Name] != "ready" {
				return false
			}
			if server.Addr == "" {
				return false
			}
			switch server.CheckStatus {
			case "L4OK", "L7OK", "":
			default:
				return false
			}
		}
		return true
	}
	ok := b.Eventually(func() bool {
		var err error
		stats, err = truntime.GetBackendServerStats(b.test.RuntimeSocketPath, backend)
		if err != nil {
			return false
		}
		states, err = truntime.GetBackendServerStates(b.test.RuntimeSocketPath, backend)
		return err == nil && healthy()
	}, timeout, interval)
	b.Require().True(ok, "backend %s stats: %+v, states: %+v, want %d UP/ready/active/weight-%s checked servers",
		backend, stats, states, want, weight)
}

// ExpectBackendServersNotReady waits until no server of the backend is still
// administratively ready: a server being removed is put in maintenance before
// it is deleted, and a draining one that waits for the next reload stays in
// maintenance. The transient MAINT is not observable from outside; this is the
// contract that must hold after it.
func (b *BaseSuite) ExpectBackendServersNotReady(backend string) {
	var states []truntime.ServerState
	ok := b.Eventually(func() bool {
		var err error
		states, err = truntime.GetBackendServerStates(b.test.RuntimeSocketPath, backend)
		if err != nil {
			// The backend itself is gone, so no server is left ready either.
			return true
		}
		for _, state := range states {
			if state.AdminState == "ready" {
				return false
			}
		}
		return true
	}, timeout, interval)
	b.Require().True(ok, "backend %s still has ready servers: %+v", backend, states)
}
