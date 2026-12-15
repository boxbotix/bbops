## ADDED Requirements

### Requirement: DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
`internal/host` and `cmd/bbops` SHALL unconditionally validate `r.Host` against a compiled host allowlist across `/control/*`, all `/cop/*` routes, and `/ws/*` (even when `Origin` is absent), and require any supplied `Origin` header to be a single origin matching `r.Host` in scheme, canonical host, and effective port. Defaults SHALL allow only loopback hosts plus non-wildcard HTTP/WebSocket bind hosts, with opt-in `AllowedHosts` / `-allowed-host` validated fail-closed offline and at startup.

#### Scenario: DNS-rebinding, wildcard, and cross-origin requests fail closed across control, COP, and WebSocket routes
- **WHEN** `bbops` receives `/control/*`, `/cop/*`, or `/ws/*` requests with matching attacker `Host` and `Origin` (`evil.example:8080`), attacker `Host` with no `Origin`, wildcard/mapped/trailing-dot hosts (`0.0.0.0`, `[::]`, `[::ffff:127.0.0.1]`, `localhost.`), or cross-origin/cross-port `Origin` headers
- **THEN** every unauthorized request returns `403 Forbidden` before reaching actuation, COP director, or WebSocket upstreams

#### Scenario: Loopback, non-wildcard listener, and explicitly allowlisted hosts succeed while invalid allowlist flags fail closed
- **WHEN** `bbops -validate` and `host.Start` receive valid loopback (`127.0.0.1`, `localhost`, `[::1]`), non-wildcard HTTP/WebSocket bind hosts, and valid `-allowed-host` entries (including `:80` default port and case-insensitive host matching) versus invalid wildcard, port-bearing, or malformed `-allowed-host` entries
- **THEN** invalid `-allowed-host` entries fail closed before listener bind, while valid loopback, non-wildcard listener, and allowlisted host requests succeed
