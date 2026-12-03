# Frontend configuration and attachment policy

A `Frontend` Custom Resource supplies a client-native `models.Frontend` fragment.
It does not create a listening socket on its own. A separate `FrontendPolicy`
associates configurations with Gateway or ListenerSet listeners.

The instance's **configured HugConf selects exactly one FrontendPolicy** using
`spec.frontendPolicyRef`. Unselected policies have no effect. The policy is an
administrative join table, not an opt-in annotation that a tenant can remove.

## Select the policy

For example, merge this field into the HugConf already selected by the controller:

```yaml
spec:
  frontendPolicyRef:
    namespace: platform
    name: frontend-tuning
```

The policy namespace defaults to the HugConf namespace. All policy, configuration
and target namespaces must be watched by the instance and readable through its
Kubernetes credentials. No extra ReferenceGrant is required for policy references:
selection by HugConf delegates authority to that policy. This is an administrative
HUG extension, not an assertion of conformance with every GEP-713 attachment rule.

Deleting the selected policy, or the HugConf holding the reference, is not an
error state: the association simply stops existing. The affected VirtualListeners
lose their attachment, the physical frontend is composed again from the generated
model alone, and the custom configuration disappears from the running file as soon
as the cycle applies. Because HugConf carries no status, a reference to a policy
that no longer exists leaves no condition anywhere -- only a controller log line --
and is indistinguishable in the API from a policy that selects nothing.

Write access to HugConf, the selected policy, or a Frontend CR it references is
security-sensitive: these objects can change a physical frontend shared by several
teams. Protect them with appropriate RBAC. The Backend CR trusted-namespace tuning
filter does not apply to this explicitly delegated frontend configuration.

## Define a configuration

```yaml
apiVersion: gate.v3.haproxy.org/v3
kind: Frontend
metadata:
  namespace: platform
  name: standard-http
spec:
  maxconn: 20000
  http_request_rule_list:
  - type: set-header
    hdr_name: X-HUG-Policy
    hdr_format: standard
```

What a Frontend CR can configure — limits, timeouts, logging, ACLs, request and
response rules, filters, error files, and what is refused on a `tcp`-mode frontend
— is documented in [Frontend CustomResource](frontend-cr.md), the counterpart of
the [Backend CustomResource](backend.md) reference.

HUG retains the generated name, binds, mode and owner metadata. A conflicting
explicit mode is rejected. HTTP rules cannot be applied to a TCP-mode frontend. The
CR's rule lists are appended to generated rules, not merged with other Frontend
CRs. Other supplied fields override generated values according to the existing
mergo field semantics; HAProxy validates the resulting transaction.

Rules are **frontend-wide**: they are not automatically guarded per tenant or
listener. References to two different hostnames on the same port can select the
same physical frontend, and its selected configuration affects both. Custom rules
must not corrupt HUG's routing variables or maps. Arbitrary HAProxy directives are
not made tenant-safe by attaching them through a policy.

## Bind listeners with ordered rules

```yaml
apiVersion: gate.v3.haproxy.org/v3
kind: FrontendPolicy
metadata:
  namespace: platform
  name: frontend-tuning
spec:
  rules:
  - name: public-http
    targetRefs:
    - group: gateway.networking.k8s.io
      kind: Gateway
      namespace: apps
      name: public
      sectionName: http
    frontendRef:
      name: standard-http
  - name: team-b-http
    targetNamespaces:
    - team-b
    frontendRef:
      name: team-b-http
```

The second rule applies `team-b-http` to every Gateway and ListenerSet of
namespace `team-b` that this instance manages. Rules are still ordered: if an
earlier rule already selected the frontend of one of those listeners, that
listener reports `Conflicted` against the earlier rule and the namespace rule
applies to the rest.

* Each rule has a unique name and **one** `frontendRef`.
* A rule must designate what it targets, by name (`targetRefs`) or by namespace
  (`targetNamespaces`), or both.
* `frontendRef.namespace` and `targetRefs[].namespace` default to the policy
  namespace, not the namespace of an HTTPRoute or a ListenerSet's parent.
* `sectionName` is optional. Without it, the rule targets all listeners declared
  in the Gateway or ListenerSet's own spec. A Gateway target does not implicitly
  name entries declared by a separate ListenerSet.
* A **namespace target** applies the rule to every Gateway and ListenerSet of that
  namespace which this instance manages, and therefore to all their listeners. It
  reports its result on each of them, and on the Namespace itself when the
  namespace holds no such resource (`reason: NoTargets`). A listener reached both
  by a `targetRef` and by a `targetNamespace` of the same rule is reported once.
* An entry contributed by a ListenerSet is identified through the ListenerSet,
  not through its parent Gateway.
* Unaccepted listeners or resources not served by this instance cannot establish
  a frontend configuration.
* There are at most 16 rules and 8 declared targets per rule; `targetNamespaces`
  is a set, so the API server rejects duplicates. These bounds are
  checked against both the static and runtime CEL budgets, including long names
  at maximum cardinality. Gateway API's
  `PolicyStatus` permits 16 ancestor results per rule. A wildcard expansion above
  that limit is rejected for that rule rather than silently truncated.

### Validation and precedence

OpenAPI and CEL reject invalid kinds, empty lists, duplicate rule names, repeated
explicit targets and whole-resource/section overlaps within the same policy. A
rule that declares neither form of target is refused. Optional namespace aliases
(omitted versus explicitly local), target existence, and collisions that require
resolving listener ports are handled at reconcile.

Rules are an **atomic ordered list**. When different targets resolve to the same
VirtualListener, the **first applicable rule wins**. Later rules selecting another
Frontend CR are `Accepted=False, reason=Conflicted`; their message names the winning
rule and configuration. Several targets selecting the same CR apply it once.
There is no election by resource age and no composition of competing Frontend CRs.

An unresolved or structurally incompatible rule does not reserve the frontend.
Errors during the subsequent HAProxy commit/reload do not trigger a fallback to a
competing CR: the normal transaction/retry path applies and the last running
configuration is not replaced by a rejected transaction.

A removed selection or a missing referenced configuration no longer contributes
custom fields: the frontend is rebuilt from its generated definition and any next
applicable rule. A missing selected FrontendPolicy is not replaced by another
policy object. For mandatory administrative protection, also control policy
lifecycle and which new listeners may be exposed.

## Status

The policy has one status entry per rule. Each entry embeds the Gateway API
`PolicyStatus`: `ancestors`, `ancestorRef`, `controllerName`, and conditions.
`ancestorRef` is a standard `ParentReference` without a custom `rulesName` field.
A whole-resource target expands into listener-specific ancestor references.

```yaml
status:
  rules:
  - name: public-http
    ancestors:
    - ancestorRef:
        group: gateway.networking.k8s.io
        kind: Gateway
        namespace: apps
        name: public
        sectionName: http
      controllerName: gate.haproxy.org/hug
      conditions:
      - type: Accepted
        status: "False"
        reason: Conflicted
        message: 'VirtualListener http_8080 already uses Frontend platform/standard selected by earlier rule "first"'
```

Conditions also contain `observedGeneration` and `lastTransitionTime` (omitted
above). `Accepted` reports selection, while `Programmed` reports configuration
application: pending, successfully applied, or failed. Reasons distinguish
`GatewayNotFound`, `ListenerSetNotFound`, `SectionNotFound`, `FrontendCRNotFound`,
`ListenerNotAccepted`, `IncompatibleConfiguration`, `Conflicted`, `NoTargets` and
`TooManyAncestors`. The two refusals are kept apart because they point at different
places: a Frontend CR that cannot be composed into a frontend model makes the
targets report `Accepted=False` and `Programmed=False` with reason
`InvalidConfiguration`, and nothing is submitted; a commit or reload error makes
them report `Programmed=False` with reason `ApplicationFailed`. A cycle whose result
never reaches the controller is not reported at all: its listeners keep
`Programmed` pending, and the cycle is replayed, because the configuration may well
have been applied and a failure claim there would be false.

Policy status writes preserve ancestors published by other controller names and
ignore snapshots from an older generation or a deleted/recreated policy UID.
A policy should be dedicated to its controller instance: separate instances with
the same controllerName must not independently publish conflicting results into
the same policy object.

## Integration coverage

The dedicated `test/integration/frontendpolicy` suite runs the Kubernetes API
server, the real controller and HAProxy, and reads the status back from the API.
It checks both the committed frontend and HTTP responses, rather than treating
successful model selection as proof that the proxy applied it.

| Case | Verified behavior |
|---|---|
| Selection, update and correction | First-rule precedence on a shared frontend; scalar and request-rule replacement after a Frontend-only update; `Programmed=False` on HAProxy validation failure; old traffic preserved; correction applied without editing the policy |
| ListenerSet and selection switch | ListenerSet-specific ancestor references; the new policy becomes active; the old policy's owned status is cleared; selection removal restores generated settings |
| Missing references | Distinct Gateway, ListenerSet, section and Frontend errors; creating a missing Frontend or Gateway triggers a fresh resolution and status update |
| Existing routing | Custom response rules and generated HTTPRoute routing work together; removing the policy removes its rules without removing the route |

Run only this package when checking the feature:

```sh
KUBEBUILDER_ASSETS=/path/to/envtest/k8s ENVTEST_VERSION=1.35.0 \
HAPROXY_BIN=/path/to/haproxy POD_IP=127.0.0.1 POD_NAME=test POD_NAMESPACE=default \
go test -p 1 -count=1 -timeout 240s ./test/integration/frontendpolicy
```

The suite needs a binary that supports master-worker reloads as well as initial
startup. A wrapper around a non-system dynamic loader must preserve its wrapper
as `argv[0]`, or HAProxy's re-execution can lose the loader settings.

Frontend updates use client-native's **structured** replacement API: changing
only FrontendBase would leave previous request/response rules, ACLs and binds in
the transaction, even though the scalar fields and status appeared updated.

See the [example](../../example/customresource/frontend-policy/) and generated
[Frontend](../../api/definition/gate.v3.haproxy.org_frontends.yaml) and
[FrontendPolicy](../../api/definition/gate.v3.haproxy.org_frontendpolicies.yaml)
CRD definitions.
