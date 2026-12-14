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
package configuration

import (
	"strings"
	"testing"
)

func TestPortUnavailabilityReasons(t *testing.T) {
	tests := []struct {
		name         string
		controller   int
		statsPort    int64
		addStatsPort bool
		// statsBounds are the ports the HAProxy stats frontend is really bound to,
		// which is what the reasons are built from.
		statsBounds []uint16
		want        map[uint16]string
	}{
		{
			// The shipped defaults: metrics always served, and --add-stats-port asks
			// for the stats bind, so startup put it on the frontend.
			name:         "shipped defaults",
			controller:   31060,
			statsPort:    1024,
			addStatsPort: true,
			statsBounds:  []uint16{1024},
			want:         map[uint16]string{31060: heldByControllerMetrics, 1024: heldByStatsFrontend},
		},
		{
			// No stats bind added and the file declares none: nothing of the frontend
			// is bound, so the number stays available to a listener.
			name:         "stats bind disabled",
			controller:   31060,
			statsPort:    1024,
			addStatsPort: false,
			want:         map[uint16]string{31060: heldByControllerMetrics},
		},
		{
			// A custom stats port is the one HUG binds.
			name:         "custom stats port",
			controller:   31060,
			statsPort:    31024,
			addStatsPort: true,
			statsBounds:  []uint16{31024},
			want:         map[uint16]string{31060: heldByControllerMetrics, 31024: heldByStatsFrontend},
		},
		{
			// A bind the configuration file declares is a socket of the same frontend,
			// even with --add-stats-port off: it is reserved, and the reason says the
			// file is the lever rather than a flag.
			name:         "stats bind declared by the configuration file",
			controller:   31060,
			statsPort:    1024,
			addStatsPort: false,
			statsBounds:  []uint16{8404},
			want:         map[uint16]string{31060: heldByControllerMetrics, 8404: heldByStatsFrontendFileBind},
		},
		{
			// The flag only adds or re-points the v4 and v6 binds it knows about: a
			// file bind next to the flag-driven one keeps serving.
			name:         "flag bind and file bind together",
			controller:   31060,
			statsPort:    1024,
			addStatsPort: true,
			statsBounds:  []uint16{1024, 8404},
			want: map[uint16]string{
				31060: heldByControllerMetrics,
				1024:  heldByStatsFrontend,
				8404:  heldByStatsFrontendFileBind,
			},
		},
		{
			// Both flags on one number: no endpoint can be named as the owner. On a
			// fresh install the metrics server binds first, after a restart HAProxy
			// does, and neither state is worth publishing as "the" owner.
			name:         "same number for both",
			controller:   31060,
			statsPort:    31060,
			addStatsPort: true,
			statsBounds:  []uint16{31060},
			want:         map[uint16]string{31060: claimedByBothEndpoints},
		},
		{
			// Values that cannot name a TCP port are ignored, not reserved.
			name:         "out-of-range values ignored",
			controller:   0,
			statsPort:    70000,
			addStatsPort: true,
			want:         map[uint16]string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := HUGConfig{
				ControllerPort:         tc.controller,
				StatsPort:              tc.statsPort,
				AddStatsPortToFrontend: tc.addStatsPort,
			}
			got := cfg.PortUnavailabilityReasons(tc.statsBounds)
			if len(got) != len(tc.want) {
				t.Fatalf("PortUnavailabilityReasons() = %v, want %v", got, tc.want)
			}
			for port, want := range tc.want {
				if got[port] != want {
					t.Errorf("port %d owned by %q, want %q", port, got[port], want)
				}
			}
		})
	}
}

// The message an operator reads must name the flag that gives the port back.
func TestPortUnavailabilityReasonsNameTheFlags(t *testing.T) {
	got := HUGConfig{ControllerPort: 31060, StatsPort: 1024, AddStatsPortToFrontend: true}.
		PortUnavailabilityReasons([]uint16{1024})
	for _, port := range []uint16{31060, 1024} {
		if !strings.Contains(got[port], "--") {
			t.Errorf("owner of port %d is %q, want it to name the flag", port, got[port])
		}
	}
}
