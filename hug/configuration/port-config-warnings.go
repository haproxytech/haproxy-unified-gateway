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
	"fmt"
	"maps"
	"slices"
	"strings"
)

// instancePortFlag names something that asks for a port of its own, with what the
// instance loses when that port cannot be bound. The claimant is a flag when a flag
// decides the value, and the frontend bind itself when the configuration file
// declares it.
type instancePortFlag struct {
	claimant    string
	consequence string
	port        int64
}

// statsFrontendFileBind names a port the configuration file binds on the stats
// frontend: no flag can move it, the file has to be edited.
const statsFrontendFileBind = "the HAProxy stats frontend bind in the configuration file"

// PortConfigWarnings lists the port combinations that leave the instance unable to
// serve what its flags ask for. They are warned about rather than refused: an
// existing deployment must keep starting, and each of these costs one of the
// instance's own endpoints, never a tenant's traffic.
//
// The ports of the HAProxy stats frontend are passed in, and count as claimants in
// their own right: --add-stats-port only adds or re-points the binds it knows
// about, so the frontend can hold a port that no flag names.
func (c HUGConfig) PortConfigWarnings(statsFrontendPorts []uint16) []string {
	var warnings []string

	// The flags the operator sets must name a TCP port at all, bound or not: a value
	// outside the range is a mistake whatever ends up using it.
	flagPorts := []instancePortFlag{{
		claimant:    "--controller-port",
		port:        int64(c.ControllerPort),
		consequence: "the metrics endpoint cannot start",
	}}
	if c.AddStatsPortToFrontend {
		flagPorts = append(flagPorts, instancePortFlag{
			claimant:    "--stats-port",
			port:        c.StatsPort,
			consequence: "HAProxy will refuse to load the configuration that binds it",
		})
	}
	if c.EnableIngress {
		flagPorts = append(flagPorts,
			instancePortFlag{
				claimant:    "--http-ingress-frontend-port",
				port:        int64(c.HTTPIngressFrontendPort),
				consequence: "the Ingress frontend cannot start",
			},
			instancePortFlag{
				claimant:    "--https-ingress-frontend-port",
				port:        int64(c.HTTPSIngressFrontendPort),
				consequence: "the Ingress frontend cannot start",
			},
		)
	}

	bindableFlags := make([]instancePortFlag, 0, len(flagPorts))
	for _, flagPort := range flagPorts {
		if _, ok := asTCPPort(flagPort.port); !ok {
			warnings = append(warnings, outsideTCPPortRange(flagPort.claimant, flagPort.port, flagPort.consequence))
			continue
		}
		bindableFlags = append(bindableFlags, flagPort)
	}

	// Index the claimants by the port they ask for: a port claimed more than once is
	// the conflict in full, whatever the number of claimants, so it is collected
	// here rather than rebuilt from pairs.
	claimantsByPort := make(map[uint16][]instancePortFlag, len(bindableFlags)+len(statsFrontendPorts))
	for _, flagPort := range bindableFlags {
		port, _ := asTCPPort(flagPort.port)
		claimantsByPort[port] = append(claimantsByPort[port], flagPort)
	}
	// The stats frontend serves the ports it is bound to, flags or not: a bind the
	// configuration file declares is a socket like any other, and nothing says a
	// Gateway or an Ingress flag cannot name that number.
	for _, port := range statsFrontendPorts {
		if c.statsFrontendBoundByFlag(int64(port)) {
			// --stats-port already stands for this one, and it is the lever the
			// operator has.
			continue
		}
		claimantsByPort[port] = append(claimantsByPort[port], instancePortFlag{
			claimant:    statsFrontendFileBind,
			port:        int64(port),
			consequence: "that bind cannot be served",
		})
	}

	// Each of them is a different socket, so no two may name the same port. One
	// warning per contested port, naming every claimant in it. The ports are walked
	// in ascending order because ranging over the map would hand them out in a
	// different order on every run.
	for _, port := range slices.Sorted(maps.Keys(claimantsByPort)) {
		if claimants := claimantsByPort[port]; len(claimants) > 1 {
			warnings = append(warnings, conflictingPortWarning(port, claimants))
		}
	}

	return warnings
}

// conflictingPortWarning phrases one contested port. The sentence holds whatever
// the claimants are: sockets belonging to different processes cannot both bind the
// port, while frontends of the same HAProxy all bind it and share the connections
// between them instead of failing.
func conflictingPortWarning(port uint16, claimants []instancePortFlag) string {
	return fmt.Sprintf(
		"%s name port %d: this instance cannot serve two endpoints on one port, "+
			"so one of them fails to bind or the frontends share the connections. "+
			"Give each a port of its own",
		claimedFlags(claimants), port)
}

// claimedFlags names the claimants as "a, b and c", so the warning reads as one
// sentence whatever their number.
func claimedFlags(claimants []instancePortFlag) string {
	flags := make([]string, 0, len(claimants))
	for _, claimant := range claimants {
		flags = append(flags, claimant.claimant)
	}
	if len(flags) < 2 {
		return strings.Join(flags, "")
	}
	return strings.Join(flags[:len(flags)-1], ", ") + " and " + flags[len(flags)-1]
}

// outsideTCPPortRange phrases the warning for a flag whose value falls outside the
// range a TCP port can take. The range is read from the bounds asTCPPort enforces,
// so the message cannot promise a different interval than the check applies.
func outsideTCPPortRange(flag string, port int64, consequence string) string {
	return fmt.Sprintf("%s %d is outside the accepted range %d..%d: %s",
		flag, port, minTCPPort, maxTCPPort, consequence)
}
