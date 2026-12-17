# embalses-cli

Zero-dependency Go CLI and read-only stdio MCP server for **MITECO's Boletín Hidrológico Nacional** — Spain's peninsular water reserves across 375 reservoirs and 16 river basins, stored hydroelectric energy (GWh), weekly historical series from 1988 to present, and same-week multi-year drought comparisons.

No API key, no account, no cookies, no browser automation, and zero external Go dependencies. Release archives ship `CGO_ENABLED=0` standalone binaries with no external Go dependencies (statically linked on Linux; linked only to standard OS libraries on macOS and Windows) and embedded `time/tzdata`; local `go install` builds work out of the box and report their module version automatically.

## Quick start

```bash
go install github.com/AbrahamCete/embalses-cli/cmd/embalses@latest

# National reserve summary (or filter by one basin)
embalses summary --human
embalses summary --basin segura --human

# All 16 Spanish river basins sorted by reserve %
embalses basins --human

# Lowest-reserve consumptive reservoirs in a basin
embalses list --basin segura --use consuntivo --sort percent-asc --limit 10 --human

# Detailed snapshot for one reservoir (accent-insensitive name or numeric EMBALSE_ID)
embalses show portodemouros --human

# Deduplicated weekly historical series (1988-present, UTC dates)
embalses history celemin --weeks 12 --human

# Compare current bulletin week against the same week of the last 10 years
embalses compare celemin --years 10 --human
```

All commands output structured **JSON** to `stdout` by default; pass `--human` for terminal-safe output sanitized against ANSI escapes, control characters, and Unicode BiDi/line controls.

## Commands

| Command | Purpose | Key flags |
| --- | --- | --- |
| `embalses summary` | National or per-basin reserve summary + use breakdown | `--basin`, `--human`, `--timeout` |
| `embalses basins [query]` | List Spain's 16 river basins with aggregated reserves | `--search`, `--human`, `--timeout` |
| `embalses list [query]` | Filter & rank all 375 reservoirs | `--basin`, `--use`, `--search`, `--sort`, `--limit`, `--human` |
| `embalses show <reservoir>` | Snapshot for one reservoir (incl. stored GWh whenever reported) | `--human`, `--timeout` |
| `embalses history <reservoir>` | Deduplicated weekly time series (1988-present, incl. historical-only numeric IDs) | `--weeks` (default 52, 0 = all in range), `--from YYYY-MM-DD`, `--to YYYY-MM-DD`, `--human` |
| `embalses compare <reservoir>` | Same-week multi-year comparison & anomaly (excluding inconsistent source years) | `--years 1..35` (default 10), `--human`, `--timeout` |
| `embalses mcp` | Start the read-only stdio MCP server | — |
| `embalses version` | Print CLI version | `--human` |

`<reservoir>` accepts an accent-insensitive name (NFC/NFD safe) or numeric MITECO `EMBALSE_ID`. Ambiguous names return exit code `3` with the exact candidates and total match count instead of guessing. For `history`, positive numeric IDs not present in the current bulletin fall back directly to MITECO's historical archive (`Embalses_Total`).

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Upstream, network, ArcGIS error, rate-limit (`403`/`429`), malformed/conflicting data, or stdout write error (e.g. `ENOSPC`) |
| `2` | Invalid arguments, flags, calendar dates, `--timeout <= 0`, or invalid loopback mirror URL |
| `3` | Reservoir, basin, or historical range not found — or ambiguous match |

Errors are emitted on `stderr` as structured JSON by default (or sanitized plain text with `--human`). On Unix, writing to an already-closed stdout pipe follows standard Go/Unix `SIGPIPE` termination.

## MCP server (`embalses mcp`)

`embalses mcp` runs a strictly read-only JSON-RPC 2.0 MCP server over stdio (`2025-06-18` and `2024-11-05`). It requires `initialize` before `tools/list` and `tools/call` (while preserving pre-init `ping` and tolerant readiness after `initialize`), enforces RFC 8259 JSON whitespace, exact case-sensitive non-duplicate keys, strict UTF-8 and integral validation, a 10 MiB per-line frame cap (draining oversized frames cleanly without terminating the stream), bounded concurrency (4 running / 16 in-flight) with explicit timeout tool errors on server-side deadlines, strict `notifications/cancelled` parsing, and prompt shutdown on `SIGTERM` even if stdout is stalled.

```json
{
  "mcpServers": {
    "embalses": {
      "command": "embalses",
      "args": ["mcp"]
    }
  }
}
```

Exposed read-only tools (`readOnlyHint: true`, `destructiveHint: false`):

- `embalses_summary` — National or per-basin reserve summary
- `embalses_list_basins` — List all 16 Spanish river basins
- `embalses_list_reservoirs` — Filter and rank reservoirs by basin, use, search, and sort order
- `embalses_show_reservoir` — Detailed snapshot for one reservoir
- `embalses_reservoir_history` — Deduplicated weekly time series (1988-present)
- `embalses_compare_years` — Same-week comparison against the prior N years (default 10)

## Data source and honest limits

- **Upstream source & peninsular coverage**: Public keyless ArcGIS REST FeatureServers published by **MITECO** (Ministerio para la Transición Ecológica y el Reto Demográfico — Boletín Hidrológico Nacional): `Embalses_Mapa` (current weekly bulletin, 375 peninsular reservoirs across 16 peninsular river basins) and `Embalses_Total` (weekly historical archive since January 1988, including historical-only numeric IDs). This reflects the official peninsular bulletin scope, not every impoundment in Spain.
- **Weekly bulletin cadence**: MITECO publishes one weekly bulletin (typically Tuesdays). Dates are emitted in explicit UTC (`YYYY-MM-DD`).
- **Scoped duplicate-row deduplication**: MITECO's `Embalses_Total` layer occasionally contains duplicate rows for the same `(EMBALSE_ID, fecha)`. `embalses-cli` applies date bounds first (pushing UTC bounds to ArcGIS and paginating with deterministic OID tie-breaking), merges exact duplicates within the requested window (`duplicates_merged`), and fails explicitly with exit `1` if duplicate rows inside the requested window disagree on raw observation fields.
- **Stored energy & no fabricated zeros**: Stored hydroelectric energy fields (`energy_actual_gwh`, `energy_total_gwh`, `energy_percent`) are emitted whenever MITECO reports a positive energy capacity (`energia_total > 0`), covering both `Hidroeléctrico` and energy-generating `Consuntivo` reservoirs, and preserving genuine `0 GWh` actual readings while omitting absent values and zero-capacity sentinels. Historical rows with positive water and zero capacity are preserved with `reserve_percent` omitted (`n/a` in `--human`) and a data-quality warning.
- **Upstream historical data quality**: Certain historical weeks in MITECO's `Embalses_Total` (for example 2024 bulletin 50) have volume/percentage ratio mismatches. `embalses-cli` flags inconsistent source rows (`inconsistent_source_row`, `data_quality_issues`, `data_quality_warnings`) without silently altering values, and excludes unresolved inconsistent prior years from derived `compare` averages and anomalies (`excluded_inconsistent_years`).
- **Safety guards**: Fails explicitly with exit `1` on ArcGIS HTTP 200 `{"error": ...}` or malformed payloads; blocks cross-origin and HTTPS→HTTP downgrade redirects (and treats malformed redirect targets as non-retryable without leaking raw URLs); classifies `403`/`429` at headers without retrying; honors bounded `503 Retry-After`; caps response reads at 16 MiB.
- **Loopback-only test override**: `EMBALSES_BASE_URL` accepts only loopback hosts (`localhost` and loopback IPs such as `127.0.0.1` / `::1`) without credentials, queries, fragments, or empty ports, solely for local mock testing.

## Development and verification

```bash
gofmt -l .
go vet ./...
go test -race -cover -count=1 ./...

# Opt-in live verification against MITECO ArcGIS REST
EMBALSES_LIVE=1 go test -v -count=1 ./internal/embalses -run TestClientLive
```

## License

MIT — see [LICENSE](LICENSE).
