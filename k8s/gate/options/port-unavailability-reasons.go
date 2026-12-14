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
package opt

import (
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/config"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/mgmtports"
)

// PortUnavailabilityReasons passes, per port, the reason no listener can be served
// on it because the instance already uses that port for one of its management
// endpoints, so listener validation can refuse it.
func PortUnavailabilityReasons(reasons mgmtports.UnavailabilityReasons) func(o *config.Configuration) error {
	return func(o *config.Configuration) error {
		o.PortUnavailabilityReasons = reasons
		return nil
	}
}
