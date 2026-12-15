## ADDED Requirements

### Requirement: DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
`internal/host` and `cmd/bbops` SHALL run one Host admission check at the HTTP front door before dispatching `/control/*`, all `/cop/*` routes (including status and events), and middleware-handled `/ws/*` routes (optional direct-output `ui/Caddyfile` routes bypass it), then reuse single-`Origin`, scheme, hostname, and effective-port checks when `Origin` is present. Allowed hosts SHALL include loopback, validated `TelemetryWS`/`GraphWS` endpoint hosts, and repeatable `-allowed-host HOST`.

#### Scenario: DNS-rebinding, wildcard, and cross-origin requests fail closed across control, COP, and front-door WebSocket routes
- **WHEN** `bbops` receives `/control/*`, `/cop/*`, or front-door `/ws/*` requests with matching attacker `Host` and `Origin` (`evil.example:8080`), attacker `Host` with no `Origin`, wildcard/mapped/trailing-dot hosts (`0.0.0.0`, `[::]`, `[::ffff:127.0.0.1]`, `localhost.`), or cross-origin/cross-port `Origin` headers
- **THEN** every unauthorized request returns `403 Forbidden` before reaching actuation, COP director, or WebSocket upstreams

#### Scenario: Loopback, resolved WebSocket hosts, and repeatable allowed-host entries succeed while port-bearing or malformed flags fail closed
- **WHEN** `bbops` runs with loopback defaults, resolved non-wildcard `TelemetryWS`/`GraphWS` hosts, or repeatable `-allowed-host HOST` (one host per occurrence) versus port-bearing or malformed flags
- **THEN** with `-allowed-host gcs.boxbotix.local`, a request with Host `gcs.boxbotix.local` and Origin `http://GCS.BOXBOTIX.LOCAL:80` passes the guard on HTTP (alongside loopback and resolved WebSocket hosts), while supplying `-allowed-host gcs.boxbotix.local:80` or other malformed/wildcard entries fails offline validation and startup before bind
