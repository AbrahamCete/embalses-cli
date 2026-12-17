# embalses-cli

Zero-dependency Go CLI and read-only stdio MCP server for **MITECO's Boletín Hidrológico Nacional** — Spain's current water reserves across 375 reservoirs and 16 river basins, hydroelectric reserves (GWh), weekly historical series from 1988 to present, and same-week multi-year drought comparisons.

No API key, no account, no cookies, no browser automation, and zero external Go dependencies. Release archives ship `CGO_ENABLED=0` static binaries with embedded `time/tzdata`; local `go install` builds work out of the box and report their module version automatically.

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
| `embalses show <reservoir>` | Snapshot for one reservoir (incl. GWh if hydroelectric) | `--human`, `--timeout` |
| `embalses history <reservoir>` | Deduplicated weekly time series (1988-present) | `--weeks`, `--from YYYY-MM-DD`, `--to YYYY-MM-DD`, `--human` |
| `embalses compare <reservoir>` | Same-week multi-year comparison & 10-year anomaly | `--years 1..35`, `--human`, `--timeout` |
| `embalses mcp` | Start the read-only stdio MCP server | — |
| `embalses version` | Print CLI version | `--human` |

`<reservoir>` accepts an accent-insensitive name (NFC/NFD safe) or numeric MITECO `EMBALSE_ID`. Ambiguous names return exit code `3` with the exact candidates and total match count instead of guessing.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Upstream, network, ArcGIS error, rate-limit (`403`/`429`), malformed response, or stdout write error |
| `2` | Invalid arguments, flags, `--timeout <= 0`, or invalid loopback mirror URL |
| `3` | Reservoir, basin, or historical range not found — or ambiguous match |

Errors are emitted on `stderr` as structured JSON by default (or sanitized plain text with `--human`).

## MCP server (`embalses mcp`)

`embalses mcp` runs a strictly read-only JSON-RPC 2.0 MCP server over stdio (`2025-06-18` and `2024-11-05`), enforcing lifecycle initialization, exact case-sensitive non-duplicate keys, UTF-8 validation, a 10 MiB per-line frame cap (draining oversized frames cleanly without terminating the stream), bounded concurrency (4 running / 16 in-flight), non-blocking `ping` and `notifications/cancelled`, and prompt shutdown on `SIGTERM`.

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

- **Upstream source**: Public keyless ArcGIS REST FeatureServers published by **MITECO** (Ministerio para la Transición Ecológica y el Reto Demográfico — Boletín Hidrológico Nacional): `Embalses_Mapa` (current weekly bulletin, 375 reservoirs) and `Embalses_Total` (historical series since January 1988).
- **Weekly bulletin cadence**: MITECO publishes one weekly bulletin (typically Tuesdays). Dates are emitted in explicit UTC (`YYYY-MM-DD`).
- **Duplicate-row deduplication**: MITECO's `Embalses_Total` layer occasionally contains duplicate rows for the same `(EMBALSE_ID, fecha)`; `embalses-cli` merges exact duplicates (reporting `duplicates_merged` in JSON) and fails explicitly with exit `1` if two duplicate rows report conflicting water volumes.
- **No fabricated zeros**: Hydroelectric energy fields (`energy_actual_gwh`, `energy_total_gwh`, `energy_percent`) are omitted for `Consuntivo` reservoirs instead of reporting `0 GWh`. Upstream ArcGIS HTTP 200 `{"error": ...}` responses fail explicitly with exit `1`.
- **Safety guards**: Blocks cross-origin and HTTPS→HTTP downgrade redirects; classifies `403`/`429` at headers without retrying; honors `503 Retry-After` within deadline bounds; caps response reads at 16 MiB.
- **Loopback-only test override**: `EMBALSES_BASE_URL` accepts only loopback hosts (`localhost`, `127.0.0.1`, `::1`) without credentials, queries, or fragments, solely for local mock testing.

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
