# One selected frontend configuration for two Gateways

This example needs the Frontend and FrontendPolicy CRDs, an instance running this
feature, and a GatewayClass named `haproxy` served by `gate.haproxy.org/hug`.
The instance must watch both namespaces used below and must not be restricted to
one different Gateway with `--gateway-ns-name`.

The two Gateways use distinct hostnames but the same HTTP port, 31080. They
therefore share one VirtualListener. The first policy rule wins; the second is
reported as a collision after target resolution.

Read the [reference](../../../documentation/CustomResources/frontend.md) before
granting access to the selected policy or its Frontend CRs.

## Deploy and select

```sh
kubectl apply -f resources.yaml
kubectl patch hugconf hugconf -n haproxy-unified-gateway --type merge \
  -p '{"spec":{"frontendPolicyRef":{"namespace":"frontend-policy-platform","name":"tuning"}}}'
```

Adjust the HugConf namespace/name to the object selected by your controller.
The patch preserves its existing Global, Defaults and logging configuration.
There is deliberately no replacement HugConf manifest in this directory.

## Inspect

```sh
kubectl get frontendpolicy tuning -n frontend-policy-platform -o yaml
```

Expected results:

* rule `first`: Gateway `gateway-a`, listener `http`, `Accepted=True`;
* rule `second`: Gateway `gateway-b`, listener `http`, `Accepted=False` with
  reason `Conflicted`, naming `first` and `standard-http`;
* the generated frontend `hug_http_31080` has `maxconn 20000`, not 10000;
* the first rule's `Programmed` becomes true after the transaction and reload.

These are ordinary valid listeners: no HTTPRoute is needed to create their
frontend. Without application routes, HTTP requests receive the generated
fallback response. This example tests policy attachment, not application routing.

To let both targets select the same configuration, change the second rule's
`frontendRef.name` to `standard-http`: both results become accepted and the CR is
applied only once. To give them independent frontend configurations, change the
second Gateway's listener to another available port. To change precedence,
reorder the policy's `spec.rules` list.

## Clean up

Remove the selection before deleting these namespaces:

```sh
kubectl patch hugconf hugconf -n haproxy-unified-gateway --type merge \
  -p '{"spec":{"frontendPolicyRef":null}}'
kubectl delete -f resources.yaml
```

Only use that patch if this example is still the selected policy. Selection
removal restores generated frontend settings; it does not select an arbitrary
other FrontendPolicy.
