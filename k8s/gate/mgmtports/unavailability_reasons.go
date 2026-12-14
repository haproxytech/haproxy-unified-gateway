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

// Package mgmtports names the ports this instance serves for its own management
// endpoints -- the controller metrics port, the HAProxy stats port.
//
// This is not a capability. No securityContext permission is involved, and the
// yaml of a Gateway has nothing to say about it: it is ownership. The socket is
// held by the controller process itself (metrics) or by the HAProxy this
// controller drives, in the same network namespace (stats), so the number is
// unavailable to a listener whatever that listener says and whatever the process
// is allowed to bind.
package mgmtports

// UnavailabilityReasons maps a port to the reason no listener can be served on
// it, written as a clause that reads inside a sentence: "cannot bind to port N:
// <reason>. Choose another port." The reason also reaches the operator through
// the listener's status, so it names the flags whose configuration gives the
// number back.
type UnavailabilityReasons map[uint16]string

// ReasonFor returns the reason port cannot serve a listener, or "" when the
// number is not one of the instance's management ports.
func (r UnavailabilityReasons) ReasonFor(port uint16) string {
	return r[port]
}
