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

// The flags that cannot serve what they ask for are reported at startup, and
// reported rather than refused: an existing deployment must keep starting.
func TestPortConfigWarnings(t *testing.T) {
	tests := []struct {
		name   string
		config HUGConfig
		// statsBounds are the ports the HAProxy stats frontend is really bound to.
		statsBounds []uint16
		wantContain []string
		wantEmpty   bool
		// wantCount is checked when set: it pins how many warnings one
		// misconfiguration produces.
		wantCount int
	}{
		{
			name:        "shipped defaults say nothing",
			config:      HUGConfig{ControllerPort: 31060, StatsPort: 1024, AddStatsPortToFrontend: true},
			statsBounds: []uint16{1024},
			wantEmpty:   true,
		},
		{
			name:        "controller port and stats port collide",
			config:      HUGConfig{ControllerPort: 31060, StatsPort: 31060, AddStatsPortToFrontend: true},
			statsBounds: []uint16{31060},
			wantContain: []string{"--controller-port and --stats-port name port 31060"},
		},
		{
			// Without the stats bind the number is never taken, so the collision is
			// not one.
			name:      "collision ignored when the stats bind is off",
			config:    HUGConfig{ControllerPort: 31060, StatsPort: 31060, AddStatsPortToFrontend: false},
			wantEmpty: true,
		},
		{
			name:        "stats port out of range",
			config:      HUGConfig{ControllerPort: 31060, StatsPort: 70000, AddStatsPortToFrontend: true},
			wantContain: []string{"--stats-port", "outside the accepted range 1..65535"},
		},
		{
			// Unused when no stats bind is added, so nothing to warn about.
			name:      "out-of-range stats port ignored when the stats bind is off",
			config:    HUGConfig{ControllerPort: 31060, StatsPort: 70000, AddStatsPortToFrontend: false},
			wantEmpty: true,
		},
		{
			name:        "controller port out of range",
			config:      HUGConfig{ControllerPort: 70000, StatsPort: 1024, AddStatsPortToFrontend: true},
			wantContain: []string{"--controller-port", "outside the accepted range 1..65535"},
		},
		{
			// A bind the configuration file declares is a claimant of its own, and a
			// port claimed twice is one conflict: it is named once.
			name:        "controller port on a bind of the configuration file",
			config:      HUGConfig{ControllerPort: 8404, StatsPort: 1024, AddStatsPortToFrontend: true},
			statsBounds: []uint16{1024, 8404},
			wantContain: []string{"--controller-port and " + statsFrontendFileBind + " name port 8404"},
			wantCount:   1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.config.PortConfigWarnings(tc.statsBounds)
			if tc.wantEmpty {
				if len(got) != 0 {
					t.Fatalf("PortConfigWarnings() = %v, want none", got)
				}
				return
			}
			if tc.wantCount != 0 {
				if len(got) != tc.wantCount {
					t.Fatalf("PortConfigWarnings() = %d warnings %v, want %d", len(got), got, tc.wantCount)
				}
			}
			joined := strings.Join(got, " | ")
			for _, want := range tc.wantContain {
				if !strings.Contains(joined, want) {
					t.Errorf("warnings %q do not mention %q", joined, want)
				}
			}
		})
	}
}
