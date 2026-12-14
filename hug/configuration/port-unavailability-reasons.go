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
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/mgmtports"
)

// Each reserved port carries, as its value, the reason no listener can use it.
// The reason is phrased to read inside the sentence the listener's status
// publishes: "cannot bind to port N: <reason>. Choose another port."
const (
	// One endpoint holds the socket: the controller's own metrics server, or the
	// HAProxy stats frontend this controller drives.
	heldByControllerMetrics = "this instance's controller metrics endpoint (--controller-port) holds it"
	heldByStatsFrontend     = "this instance's HAProxy stats frontend (--stats-port) holds it"
	// A bind the configuration file declares itself: --add-stats-port only adds or
	// re-points the v4 and v6 binds it knows about, so the frontend can hold ports
	// no flag names, and the lever for those is the file, not a flag.
	heldByStatsFrontendFileBind = "this instance's HAProxy stats frontend holds it, as the configuration file binds it"
	// The two flags name one port. Naming a winner would be a lie about the
	// instance: HAProxy is started by gopherd before the controller and, once the
	// stats bind is written to the configuration file, it takes the port first and
	// keeps it. On a fresh install the order is reversed and the metrics server
	// takes it instead, until HAProxy restarts and the controller can no longer
	// bind. Either way the deployment is broken, and that is what the operator
	// has to be told.
	claimedByBothEndpoints = "both the controller metrics endpoint (--controller-port) " +
		"and the HAProxy stats frontend (--stats-port) claim it"
)

// PortUnavailabilityReasons returns, per port, the reason no listener can be
// served on it because this instance uses that port for one of its own management
// endpoints. The ports of the HAProxy stats frontend are passed in: they are the
// ones that frontend is really bound to, which is not the same set as the flags
// name, since --add-stats-port only adds or re-points the binds it knows about.
//
// A listener on one of them can never be served, yet passes every other check:
// the port is unprivileged, the Gateway API admits it, and `haproxy -c` binds
// nothing, so it reports no conflict. The metrics server holds its socket in
// this very process, which makes every reload carrying that bind fail; the stats
// frontend is bound by the HAProxy this controller drives, in the same network
// namespace, where the two binds collide without an error at all.
//
// The Ingress frontend ports are not part of the result. A Gateway listener of the
// same protocol on one of them shares that frontend, which the Ingress frontends
// are built to allow, so refusing it would take away an arrangement that works; an
// Ingress flag naming a management port instead is reported by PortConfigWarnings,
// and the Ingress listener itself is refused like any other listener on such a
// port.
//
// The stats port is reserved on --add-stats-port, which is exactly HUG's own
// instruction to bind it: without the flag HUG adds no bind and the number stays
// available to a listener. Nothing here can tell whether the stats frontend
// itself is present in the configuration -- HUG only adds the bind when it is --
// so an operator who deleted that frontend while leaving the flag on gets a
// reserved port nothing serves. The refusal message names the flag, which is the
// lever to give the number back.
func (c HUGConfig) PortUnavailabilityReasons(statsFrontendPorts []uint16) mgmtports.UnavailabilityReasons {
	unavailabilityReasons := make(mgmtports.UnavailabilityReasons, 1+len(statsFrontendPorts))

	if controllerPort, ok := asTCPPort(int64(c.ControllerPort)); ok {
		unavailabilityReasons[controllerPort] = heldByControllerMetrics
	}
	for _, statsPort := range statsFrontendPorts {
		if _, taken := unavailabilityReasons[statsPort]; taken {
			unavailabilityReasons[statsPort] = claimedByBothEndpoints
			continue
		}
		unavailabilityReasons[statsPort] = c.statsFrontendHoldsReason(statsPort)
	}
	return unavailabilityReasons
}

// statsFrontendHoldsReason tells the port --add-stats-port put on the frontend from
// one the configuration file declares itself: only the first can be given back from
// the flags.
func (c HUGConfig) statsFrontendHoldsReason(port uint16) string {
	if c.statsFrontendBoundByFlag(int64(port)) {
		return heldByStatsFrontend
	}
	return heldByStatsFrontendFileBind
}

// statsFrontendBoundByFlag reports whether HUG bound this port on the stats
// frontend because --stats-port asked for it.
func (c HUGConfig) statsFrontendBoundByFlag(port int64) bool {
	return c.AddStatsPortToFrontend && port == c.StatsPort
}

// The range a TCP port can take. asTCPPort enforces it, and the flags warnings
// spell it out from here, so the two cannot tell different stories.
const (
	minTCPPort int64 = 1
	maxTCPPort int64 = 65535
)

// asTCPPort converts a configured port number, reporting false when the value
// falls outside the range a TCP port can take: such a value is rejected
// elsewhere, and carrying it further would only add a meaningless entry.
func asTCPPort(port int64) (uint16, bool) {
	if port < minTCPPort || port > maxTCPPort {
		return 0, false
	}
	return uint16(port), true
}
