package definition

import (
	_ "embed"
)

//go:embed gate.v3.haproxy.org_backends.yaml
var backends []byte

//go:embed gate.v3.haproxy.org_hugconfs.yaml
var hugConf []byte

//go:embed gate.v3.haproxy.org_huggates.yaml
var hugGates []byte

//go:embed gate.v3.haproxy.org_globals.yaml
var globals []byte

//go:embed gate.v3.haproxy.org_defaults.yaml
var defaults []byte

//go:embed gate.v3.haproxy.org_frontends.yaml
var frontends []byte

//go:embed gate.v3.haproxy.org_frontendpolicies.yaml
var frontendPolicies []byte

// getCRDs returns a map of CRD definitions
func getCRDs() map[string][]byte {
	return map[string][]byte{
		"backends.gate.v3.haproxy.org":         backends,
		"frontends.gate.v3.haproxy.org":        frontends,
		"frontendpolicies.gate.v3.haproxy.org": frontendPolicies,
		"globals.gate.v3.haproxy.org":          globals,
		"huggates.gate.v3.haproxy.org":         hugGates,
		"hugconfs.gate.v3.haproxy.org":         hugConf,
		"defaults.gate.v3.haproxy.org":         defaults,
	}
}
