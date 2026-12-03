# Frontend CustomResource

A `Frontend` Custom Resource carries the HAProxy `frontend` settings that HUG
**merges** into the frontend it generates for a VirtualListener: limits, timeouts,
logging, ACLs and request/response rules. It never replaces the generated
section, and it never decides which listener it configures — that belongs to a
`FrontendPolicy` (see [Frontend configuration and attachment policy](frontend.md)).

The CRD schema can be found here: [Frontend CRD](../../api/definition/gate.v3.haproxy.org_frontends.yaml)

The `spec` accepts all fields of the HAProxy `frontend` section (via the embedded
`models.Frontend` from client-native). Every field is optional.

---

## From a CR to a running frontend

```
HugConf ──selects──► FrontendPolicy ──rule targets a listener──► Frontend CR
```

A `Frontend` CR has no effect on its own. It is read only when a rule of the
policy selected by `HugConf.spec.frontendPolicyRef` names it for a listener, and
it configures the **physical frontend** of that listener — one per port, shared by
every listener bound to it.

## The Frontend CR

```yaml
apiVersion: gate.v3.haproxy.org/v3
kind: Frontend
metadata:
  namespace: platform
  name: standard-http
spec:
  maxconn: 20000
  client_timeout: 45000
  http_request_timeout: 10000
  http_connection_mode: http-keep-alive
  acl_list:
    - acl_name: policy_path
      criterion: path_beg
      value: /policied
  http_request_rule_list:
    - type: set-header
      hdr_name: X-Frontend-Policy
      hdr_format: standard
    - type: set-header
      hdr_name: X-Frontend-Policy-Path
      hdr_format: matched
      cond: if
      cond_test: policy_path
  http_after_response_rule_list:
    - type: set-header
      hdr_name: X-Served-By
      hdr_format: frontend-policy
```

`spec.name` is irrelevant for the merge: HUG blanks it before merging, so the CR
cannot rename the generated section. Names, binds, mode and provenance metadata
always come from HUG.

---

## What HUG keeps, and what the CR contributes

| Category | Fields | Behaviour |
|---|---|---|
| **Identity, always HUG's** | `name`, `binds`, `metadata` | `name` is not in the schema at all; `binds` and `metadata` exist but are discarded. The name is `<LinkID>_<VirtualListener>`, the binds are the listener's addresses and port, and the metadata records which resources produced the section. |
| **Mode, checked** | `mode` | May be omitted, or repeated with the listener's own mode (`http` for HTTP/HTTPS, `tcp` for TLS passthrough and TCP). A contradiction is refused at selection. |
| **Scalars, replaced** | limits, timeouts, options, `default_backend`, `from`, … | A field the CR sets takes the generated value's place. A field it omits keeps the generated value. |
| **Lists, appended** | `acl_list`, `http_request_rule_list`, `http_response_rule_list`, `http_after_response_rule_list`, `tcp_request_rule_list`, `http_error_rule_list`, `capture_list`, `filter_list`, `log_target_list`, … | The generated entries stay, and the CR's follow them in the same order as the CR lists them. |
| **Maps, merged** | `stats_options`, `stick_table`, … | Keys the CR sets replace the generated ones; the others stay. |

The merge is a merge of non-empty values: a field set to its zero value is a no-op,
so `maxconn: 0`, `disabled: false` or an empty string leave the generated value in
place. A generated setting can therefore be replaced, but not cleared — and a CR
cannot make HUG drop something it needs.

Three consequences are worth stating plainly:

* **HUG's routing always runs first.** The generated `http-request` rules (which
  fill `txn.host`, `txn.route` and the routing variables) and the generated
  `use_backend` rules precede the CR's rules. A CR cannot reorder them, and a
  `use_backend` it adds is only reached when HUG's own rules selected nothing.
* **Only one CR configures a frontend.** The policy picks a single `frontendRef`
  per listener; two rules competing for one port report `Conflicted` and the loser
  is not merged, not even field by field.
* **Zero values are not a way to opt out.** Clearing a generated directive is not
  supported: pass a value that replaces it, or do not select the CR for that
  listener.

---

## Configuration possibilities

### Limits and connections

| Field | Effect |
|---|---|
| `maxconn` | concurrent connections accepted by this frontend |
| `backlog` | pending-connection queue for a saturated frontend |
| `max_session_srv_conns` | connection cap per server reached from this frontend |
| `rate_limit_sessions` | session creation rate, as HAProxy's `rate-limit sessions` |
| `tarpit_timeout` | how long a tarpitted connection is kept |

### Timeouts

`client_timeout`, `client_fin_timeout`, `client_hs_timeout`,
`http_request_timeout`, `http_keep_alive_timeout`, `tarpit_timeout`.

Values are **milliseconds**, as in the client-native model: `client_timeout: 45000`
is HAProxy's `timeout client 45s`. `0` means the listener's inherited default is
left untouched.

### HTTP behaviour

`http_connection_mode` (`http-keep-alive`, `http-server-close`, `httpclose`),
`http_no_delay`, `http-buffer-request`, `http_use_proxy_header`,
`http_restrict_req_hdr_names`, `disable_h2_upgrade`, `h1_case_adjust_bogus_client`,
`forwarded`, `forwardfor`, `originalto`, `unique_id_header`, `unique_id_format`.

### Logging

`httplog`, `httpslog`, `tcplog`, `clflog`, `tcp_clflog`, `logasap`,
`dontlognull`, `dontlog_normal`, `log_format`, `log_format_sd`, `log_tag`,
`log_target_list`, `log_steps`, `error_log_format`.

### ACLs and rules

```yaml
spec:
  acl_list:
    - acl_name: is_admin_path
      criterion: path_beg
      value: /admin
  http_request_rule_list:
    - type: deny
      deny_status: 403
      cond: if
      cond_test: is_admin_path
```

`acl_list` entries need `acl_name` and `criterion` (plus `value`, or an inline
match); the rules reference them through `cond`/`cond_test`, exactly as in a
`haproxy.cfg`. `http_request_rule_list` covers the HAProxy request actions; the
most useful ones here are `set-header`, `add-header`, `del-header`, `deny`,
`redirect`, `return`, `set-path`, `set-var`/`set-var-fmt`.

A `return` rule answers before any routing decision is used, which makes it the
cheapest way to give a listener a fixed answer:

```yaml
  http_request_rule_list:
    - type: return
      return_status_code: 418
      return_content_type: text/plain
      return_content_format: string
      return_content: '"the frontend policy answered"'
```

The value must reach the directive as **one token**: client-native refuses a bare
multi-word value (`multi-word values must be quoted`) and HAProxy refuses the
resulting line. The double quotes therefore have to be inside the YAML string, as
above; a single word needs no quoting.

`http_response_rule_list` and `http_after_response_rule_list` rewrite the
response; `http_error_rule_list` replaces error responses; `capture_list` records
request/response samples (as HAProxy's `capture request header` and friends).

### Filters and switching

`filter_list` accepts the HAProxy filters by `type`: `bwlim-in`, `bwlim-out`,
`cache`, `compression`, `comp-req`, `comp-res`, `fcgi-app`, `spoe`, `trace`,
`lua`. `force_be_switch_list` and `backend_switching_rule_list` add `use_backend`
decisions — subject to the ordering note above: they are evaluated after HUG's, so
an unconditional generated rule hides them.

### Error responses and files

`error_files` (`code` + `file`), `errorfiles_from_http_errors`, `errorloc302`,
`errorloc303`.

### TCP-mode frontends

A TLS-passthrough or TCP listener produces a `tcp` frontend. On those, the HTTP
rule lists are refused at selection (a frontend in `tcp` mode has no
`http-request`), while `tcp_request_rule_list`, `tcp_clflog`, `clitcpka*`,
`tcpka`, `tcp_smart_accept` and `quic_initial_rule_list` apply. Use `mode: tcp` in
the CR only on such a listener.

---

## Errors you will see, and what they mean

| Reported on the rule | Cause | Where it is decided |
|---|---|---|
| `Accepted=False`, `IncompatibleConfiguration` | the CR's `mode` contradicts the listener, an HTTP rule list is applied to a `tcp`-mode frontend, or the model fails its own validation | selection, before anything is written |
| `Accepted=False` **and** `Programmed=False`, `InvalidConfiguration` | the CR cannot be composed into a frontend at all | composition, before any transaction |
| `Programmed=False`, `ApplicationFailed` | the composed configuration was submitted and the commit or the reload refused it | the transaction |

Common ways to land in the last two rows:

* a timeout given in seconds (`45000` is 45 s; `45` is 45 ms);
* a `return` content that is not a single token;
* `from` pointing at a section that does not exist — HUG sets it to the generated
  defaults section, and the CR can overwrite it;
* `disabled: true`, which stops HAProxy from binding the port: the parser accepts
  it, so the refusal only shows up when HAProxy starts.

---

## What not to set

* `name`: not part of the schema — it is removed from the CRD at generation, because
  HUG derives the section name from the listener. `binds` and `metadata` exist but
  are discarded for the same reason.
* `mode`: only useful when it matches the listener; anything else is refused.
* `from`: HUG already points the frontend at the generated defaults section.
* HUG's own variables — `txn.host`, `txn.route`, `txn.backend`,
  `txn.selected_listener*`, and the map files they read. Rules run after HUG's and
  can read them; overwriting them breaks routing for every listener on the port.

Rules are frontend-wide. Two hostnames bound to the same port share one frontend,
so a rule added for one of them executes for the other as well. Draw the line with
`acl` conditions on `hdr(host)` when a rule must not affect a neighbour.

---

## Removing a configuration

The Frontend CR keeps applying for as long as a rule selects it. Removing that
rule, removing the reference from `HugConf.spec.frontendPolicyRef`, or deleting the
policy leaves the listeners without an attachment: the frontend is composed again
from the generated model alone, and the section is replaced as a whole, so every
rule the CR contributed disappears from the running configuration.

---

## References

* [Frontend configuration and attachment policy](frontend.md) — selection, ordered
  rules, status and integration coverage.
* [Frontend CRD](../../api/definition/gate.v3.haproxy.org_frontends.yaml) — the
  generated schema.
* [Example resources](../../example/customresource/frontend-policy/) — a policy and
  its Frontend CRs.
