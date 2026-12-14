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
	"context"
	"slices"

	"github.com/haproxytech/client-native/v6/configuration"
	cfgoptions "github.com/haproxytech/client-native/v6/configuration/options"
	"github.com/haproxytech/client-native/v6/models"
	hugconfig "github.com/haproxytech/haproxy-unified-gateway/hug/configuration"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/constants"
)

// StatsFrontendPorts reports the ports the HAProxy stats frontend is bound to, one
// entry per port number.
//
// It reads the configuration file as it stands, so it has to run after
// StructuredFromFile: that is what adds the --stats-port binds when
// --add-stats-port asks for them. Reading the file rather than the flag is the
// point -- startup only adds or re-points the v4 and v6 binds it knows about, so a
// frontend that also carries binds declared by the configuration keeps serving
// them, and those are ports a listener cannot take for the same reason.
//
// A v4 and a v6 bind of one port are one entry: they are one port number. Binds
// that name no port at all, such as unix sockets, are left out.
func StatsFrontendPorts(hugConfig hugconfig.HUGConfig) ([]uint16, error) {
	confClient, err := configuration.New(
		context.Background(),
		cfgoptions.ConfigurationFile(hugConfig.HaproxyDirs.MainCfgFile),
		cfgoptions.TransactionsDir(hugConfig.HaproxyDirs.CfgDir),
		cfgoptions.UseMd5Hash,
		cfgoptions.HAProxyBin(hugConfig.HaproxyDirs.HaproxyBinary),
	)
	if err != nil {
		return nil, err
	}

	_, frontends, err := confClient.GetStructuredFrontends("")
	if err != nil {
		return nil, err
	}

	return portsBoundByStatsFrontend(frontends), nil
}

// portsBoundByStatsFrontend lists the ports the stats frontend binds, one entry per
// port number: the v4 and v6 binds of one number are one port. A bind that names no
// port, such as a unix socket, is left out, and a configuration with no stats
// frontend binds none of them.
func portsBoundByStatsFrontend(frontends models.Frontends) []uint16 {
	statsFrontend := findStatsFrontend(frontends)
	if statsFrontend == nil {
		return nil
	}

	bound := make(map[uint16]struct{}, len(statsFrontend.Binds))
	for _, bind := range statsFrontend.Binds {
		if bind.Port == nil {
			continue
		}
		if *bind.Port < 1 || *bind.Port > 65535 {
			continue
		}
		bound[uint16(*bind.Port)] = struct{}{}
	}

	if len(bound) == 0 {
		// Nothing bound: say so with the zero value rather than an empty list.
		return nil
	}

	ports := make([]uint16, 0, len(bound))
	for port := range bound {
		ports = append(ports, port)
	}
	slices.Sort(ports)
	return ports
}

// findStatsFrontend returns the stats frontend of the parsed configuration, or nil
// when it declares none.
func findStatsFrontend(frontends models.Frontends) *models.Frontend {
	for _, frontend := range frontends {
		if frontend.Name == constants.StatsFrontendName {
			return frontend
		}
	}
	return nil
}
