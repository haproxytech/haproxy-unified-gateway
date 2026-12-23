# HTTPRoute retry

HUG writes the rule's `retry` to the HAProxy backend that serves the rule.
`attempts` becomes `retries`. `codes` are added to `retry-on`.

| Rule setting | HAProxy backend |
|---|---|
| no `retry` | nothing changes |
| `attempts` not set | `retries 1` |
| `attempts: 0` | `retries 0` |
| `attempts: 3` | `retries 3` |
| `codes: [503, 504]` | `retry-on conn-failure 0rtt-rejected 503 504` |

- `attempts` counts retries after the first attempt. `attempts: 3` allows up to
  4 attempts in total.
- HUG retries when the connection to a server fails or early data (0-RTT) is
  rejected.
- HUG retries a status code only when `codes` names it.
- HUG does not retry a request whose connection broke after the request was
  sent.
- Retries stay in the backend: every attempt goes to the same Service and port.
- When no attempt is left, the client receives the last response of a server.

HAProxy copies the request into one buffer before it retries a status code.
The buffer is 16 KB by default. A request that does not fit is never retried on
a status code.

## Status-code retries can repeat a request

A status-code retry applies to every HTTP method, including POST, PATCH and
DELETE.

A listed status code does not prove that the server left the request
unprocessed. The server may have committed a write before it answered.

A retry can then repeat that operation, for example a payment or a database
update.

Set `codes` only when one of these holds:

- Repeating the request has no harmful effect.
- The server rejects duplicates, for example with an idempotency key.

To retry safe methods only, match a rule on the method and set `retry` on that
rule alone. Leave `codes` unset on rules that serve other methods.

## Accepted values

- `attempts`: from 0 to 65535.
- `codes`: 401, 403, 404, 408, 421, 425, 429, 500, 501, 502, 503, 504.
- `backoff`: not supported.

## Status conditions

A rule with an invalid `attempts` or `codes` value is dropped:

- All rules invalid: `Accepted: False`, reason `UnsupportedValue`.
- Some rules invalid: `PartiallyInvalid: True`, reason `UnsupportedValue`,
  message prefixed with `Dropped Rule`.

A rule with `backoff` sets `Accepted: False` with reason `UnsupportedValue`,
even when its other rules are valid. `PartiallyInvalid` is not set.

## Backend identity and Backend CRs

The `retry` setting is part of the backend name. Two rules with the same
Service, port and filters but different `retry` settings use two backends.
See [Backend identity](CustomResources/backend.md#backend-identity).

A rule with a `retry` field replaces the `retries` and `retry_on` values of
every Backend CR merged into its backend. A rule without `retry` keeps them.
See [Precedence](CustomResources/backend.md#precedence).
