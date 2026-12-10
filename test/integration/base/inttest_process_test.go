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
	"testing"

	"github.com/stretchr/testify/require"
)

// A stale HAProxy left by an earlier run keeps the suite's ports bound, so the
// kernel splits traffic between it and the current worker and the test sees the
// stale process's configuration. The pre-start sweep must recognise exactly the
// processes of this suite: the master passes its socket as one argument with a
// suffix (-S <socket>,level,admin), and a sibling suite's socket shares a name
// prefix.
func TestProcessUsesMasterSocket(t *testing.T) {
	masterSocket := "/tmp/hug/e2e-tests-httproute/haproxy-master.sock"
	for _, tc := range []struct {
		name    string
		cmdline []string
		want    bool
	}{
		{
			name:    "this suite's master",
			cmdline: []string{"/usr/local/sbin/haproxy", "-W", "-S", masterSocket + ",level,admin", "-f", "/tmp/hug/e2e-tests-httproute/haproxy.cfg"},
			want:    true,
		},
		{
			name:    "this suite's worker inherits the master's command line",
			cmdline: []string{"/usr/local/sbin/haproxy", "-sf", "312674", "-x", "sockpair@5", "-W", "-S", masterSocket + ",level,admin"},
			want:    true,
		},
		{
			name:    "another suite whose name extends this one",
			cmdline: []string{"/usr/local/sbin/haproxy", "-S", "/tmp/hug/e2e-tests-httproute-match-conditions/haproxy-master.sock,level,admin"},
			want:    false,
		},
		{
			name:    "another binary that mentions the socket",
			cmdline: []string{"/usr/bin/sleep", masterSocket},
			want:    false,
		},
		{
			name:    "no command line",
			cmdline: nil,
			want:    false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, processUsesMasterSocket(tc.cmdline, masterSocket))
		})
	}
}
