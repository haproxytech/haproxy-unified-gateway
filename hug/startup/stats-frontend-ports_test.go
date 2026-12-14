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
package startup

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/constants"
	"github.com/stretchr/testify/require"
)

// The stats frontend is the one that serves metrics, and which ports it holds is not
// the same question as which flags name them: startup only adds or re-points the v4
// and v6 binds it knows about, so the frontend can carry ports of its own.
func TestPortsBoundByStatsFrontend(t *testing.T) {
	bind := func(address string, port *int64) models.Bind {
		return models.Bind{Address: address, Port: port}
	}
	port := func(value int64) *int64 { return &value }

	tests := []struct {
		name      string
		frontends models.Frontends
		want      []uint16
	}{
		{
			name:      "no frontend at all",
			frontends: nil,
		},
		{
			name: "a stats frontend bound to nothing",
			frontends: models.Frontends{
				{Name: constants.StatsFrontendName},
			},
		},
		{
			name: "the v4 and v6 binds of one port make one entry",
			frontends: models.Frontends{
				{Name: constants.StatsFrontendName, Binds: map[string]models.Bind{
					"v4": bind("0.0.0.0", port(1024)),
					"v6": bind("::", port(1024)),
				}},
			},
			want: []uint16{1024},
		},
		{
			name: "a bind the configuration declares itself counts",
			frontends: models.Frontends{
				{Name: constants.StatsFrontendName, Binds: map[string]models.Bind{
					"v4":  bind("0.0.0.0", port(1024)),
					"v6":  bind("::", port(1024)),
					"own": bind("127.0.0.1", port(8404)),
				}},
			},
			want: []uint16{1024, 8404},
		},
		{
			name: "a unix socket names no port and is left out",
			frontends: models.Frontends{
				{Name: constants.StatsFrontendName, Binds: map[string]models.Bind{
					"socket": bind("unix@/var/run/haproxy-stats.sock", nil),
					"own":    bind("127.0.0.1", port(8404)),
				}},
			},
			want: []uint16{8404},
		},
		{
			name: "a port outside the range a TCP port can take is left out",
			frontends: models.Frontends{
				{Name: constants.StatsFrontendName, Binds: map[string]models.Bind{
					"bad": bind("0.0.0.0", port(70000)),
					"own": bind("127.0.0.1", port(8404)),
				}},
			},
			want: []uint16{8404},
		},
		{
			name: "only the stats frontend is read",
			frontends: models.Frontends{
				{Name: "healthz", Binds: map[string]models.Bind{
					"socket": bind("unix@/var/run/haproxy/health.sock", nil),
					"own":    bind("0.0.0.0", port(8081)),
				}},
				{Name: constants.StatsFrontendName, Binds: map[string]models.Bind{
					"v4": bind("0.0.0.0", port(1024)),
				}},
			},
			want: []uint16{1024},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, portsBoundByStatsFrontend(tc.frontends))
		})
	}
}
