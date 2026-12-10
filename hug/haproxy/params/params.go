// Copyright 2025 HAProxy Technologies LLC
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
package params

import "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy"

type Params struct {
	haproxy.HaproxyDirs
	Test           bool
	ForceRestart   bool
	UseWithGopherd bool
	// RuntimeUpdateHaproxy lets the applier push map, certificate and server
	// updates through the runtime socket instead of relying on the reload alone.
	RuntimeUpdateHaproxy bool
	// StoreMapsOnDisk lets the applier write map files. When off, the maps are
	// expected to reach HAProxy through the runtime socket alone; a reload then
	// loses them, so this must be combined with RuntimeUpdateHaproxy=false (or a
	// process that never reloads).
	StoreMapsOnDisk bool
	// StoreCertificateOnDisk does the same for certificate and crt-list files.
	StoreCertificateOnDisk bool
}
