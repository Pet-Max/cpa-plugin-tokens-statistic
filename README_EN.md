<p align="center"><img src="images/logo.svg" width="120" alt="Tokens Statistic"></p>

<h1 align="center">Tokens Statistic</h1>

<p align="center"><a href="README.md">简体中文</a> | English</p>

<p align="center">
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/License-MIT-blue"></a>
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/Pet-Max/cpa-plugin-tokens-statistic?logo=github&label=Release"></a>
  <a href="https://go.dev"><img alt="Go" src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoSize=auto&label=Language"></a>
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases/latest"><img alt="Platform" src="https://img.shields.io/badge/Platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey"></a>
</p>

<p align="center">If you find this plugin helpful, consider giving it a ⭐ Star. It means a lot and keeps me motivated.</p>

<p align="center">
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/stargazers">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="images/star-banner-dark.svg">
      <source media="(prefers-color-scheme: light)" srcset="images/star-banner-light.svg">
      <img alt="Star Pet-Max/cpa-plugin-tokens-statistic on GitHub" src="images/star-banner-light.svg" width="560">
    </picture>
  </a>
</p>

Tokens Statistic is a usage-analytics plugin for [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI). Once installed, it adds a "Tokens Statistic" page to the Management Center that records each call's model, token usage, latency, outcome, and cache hits, presenting them through service health indicators, trend charts, and multi-dimensional detail tables across any time range. All data stays in a local database and is never uploaded to third parties.

<p align="center"><img src="images/desktop/en/dashboard-cards.png" width="720" alt="Metric cards"></p>
<p align="center">📸 <a href="preview.md#english">Full Preview</a> · Metric cards · Service health · Tokens analysis · Request details · Model details · Model pricing & sync</p>

## Features

- **Comprehensive metrics**: Records input, output, reasoning, and cache read / creation tokens alongside TTFT, latency, TPS, request outcome, cache hit rate, and estimated cost
- **Multi-dimensional tables & grouping**: Provides request and model detail views with flexible grouping across 10 dimensions such as model, upstream model, and API key, automatically merging rows when grouping columns are hidden
- **Service health & trend analysis**: Includes metric cards, a Service Health panel tracking the last 24 calls plus rolling 24-hour and 24-day success-rate windows, and a Tokens Analysis chart with minute-to-month aggregation, scroll-wheel zoom, pan, and single-model drill-down
- **Flexible time ranges**: Supports Today, Last 5 hours / 7 days / 30 days, Current month, and second-precision custom intervals
- **Model pricing & cost estimation**: Supports manual pricing and long-context tiered rates, syncs reference prices from `models.dev` with configurable provider priority, suffix stripping, and model mappings, and switches between USD and CNY
- **Filtering & persisted preferences**: Supports union filtering across multiple API keys with cascading source and model options plus custom labels. Preferences including time range, visibility settings, page size, and token units are persisted in the local database
- **Reports & full backups**: Exports filtered request and model details as CSV or generates a summary stats PNG image, and supports exporting full `.db` backups and restoring them to replace existing data
- **Multilingual & cross-platform**: Includes Simplified Chinese, Traditional Chinese, English, Russian, Korean, Vietnamese, and Turkish, automatically following the Management Center or system theme and language. Distributed as a standalone shared library for `amd64` and `arm64` across Linux, macOS, and Windows

## Deployment

**Recommended**: One-click install from the CPA plugin store.

**Manual install**:

1. Download the zip for your platform from [Releases](https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases) and extract the shared library.
2. Place the library under `plugins/<os>/<arch>/` in your CLIProxyAPI directory.
3. Enable the plugin in CLIProxyAPI's `config.yaml`. `enabled` is required because the host skips plugins that are not explicitly enabled:

```yaml
plugins:
  enabled: true
  configs:
    tokens-statistic:
      enabled: true
      # db: ""                         # Statistics DB path, empty by default at data/tokens-statistic.db next to plugins
      # retention: 365                 # Retention days, 1–3650, default 365, 30–90 recommended for high traffic
      # health_warn: 95                # Degraded threshold, 0–100, default 95
      # health_crit: 80                # Error threshold, 0–100, default 80
      # flush: ""                      # Batch write interval, 1s–1h, empty by default to commit per record
      # secret: "replace-with-32+-random-bytes" # API-key encryption key, use >=32 random bytes for public deployments, "" disables tracking, default 123456
```

4. Configuration reference:

| Field | Default | Description |
|---|---|---|
| `db` | `<CLIProxyAPI dir>/data/tokens-statistic.db` | Database file path. Leave empty to store it in `data/` alongside `plugins`. Relative paths resolve against the CLIProxyAPI working directory |
| `retention` | `365` | Days to retain per-minute aggregates and request details, from `1` to `3650`, with automatic expiry pruning. For high traffic, lowering this to `30`–`90` days alongside `flush: "5s"` is recommended. Web backup export and restore are capped at `64 MiB`, so back up larger `.db` files directly on the host |
| `health_warn` | `95` | Service Health degraded threshold, turning yellow below this success rate. Accepts `0`–`100` and must exceed `health_crit` |
| `health_crit` | `80` | Service Health error threshold, turning red below this success rate. Accepts `0`–`100` and must be below `health_warn` |
| `flush` | empty | Leave empty to commit each record immediately. Set `1s`–`1h` for batched writes with an early flush at 100 records. `5s` is recommended for high concurrency or slower disks |
| `secret` | `123456` | Key used for API-key encryption and indexing. Default `123456` is for local testing only, so use at least 32 random bytes on public deployments. Leaving it blank in the UI or omitting it falls back to the default, and only an explicit `""` in `config.yaml` disables tracking. Rotating keys preserves history, though older ciphertext is no longer decrypted |

## Privacy and Security

- Prompts, request bodies, and response bodies are never collected or stored, keeping only the metadata and counters required for statistics
- Statistics and request details stay in the local database and are never uploaded to third parties. Outbound read-only `GET` requests go only to `models.dev` or `open.er-api.com` for manual reference-price syncs or CNY exchange rates, without sending any user data
- Tracked API keys are stored encrypted with keyed fingerprints. Plaintext is returned on demand only through authenticated management endpoints and is never written to static markup, logs, or browser storage. When tracking is enabled on a public deployment, replace the default `secret` so a leaked database file cannot expose plaintext keys
- Dashboard access and all management operations require the CLIProxyAPI management key. Management Center embeds reuse your signed-in session automatically. Standalone access prompts for the key, keeping it in `sessionStorage` until the tab closes and writing an obfuscated copy to `localStorage` only when "Remember credentials" is checked

## Build and Test

- **Prerequisites**: Go 1.26+ with `CGO_ENABLED=1`. Cross-compilation works best with [zig](https://zig.dev), or with MinGW-w64 or `aarch64-linux-gnu-gcc`. Packaging release zips requires `zip` or `python`, and the Windows build script uses `python`
- **Local builds**: Build scripts write each platform zip and `checksums.txt` to `dist/release/<version>/`, and `VERSION` can override the version tag. `dist/` is excluded from Git

| Platform | Command |
|---|---|
| Linux amd64 | `bash scripts/build-linux-amd64.sh` |
| Linux arm64 | `bash scripts/build-linux-arm64.sh` |
| Windows amd64 / arm64 | `powershell -ExecutionPolicy Bypass -File scripts/build_dll.ps1` |

- **Native macOS build**: Run `CGO_ENABLED=1 go build -buildmode=c-shared -o tokens-statistic.dylib .`, then verify with `bash scripts/verify-darwin-arm64.sh` or `bash scripts/verify-darwin-amd64.sh`
- **Tests**: Run `gofmt -w . && go vet ./... && go test -count=1 ./...`. Optional browser regression tests require Node.js, Chrome or Edge, and `playwright-core` installed via `npm ci`, with `CHROME_PATH` for custom browser locations. Missing browser dependencies skip only browser tests automatically unless `REQUIRE_BROWSER_TESTS=1` is set

## Acknowledgements

[AITNR](https://github.com/AITNR/cap-token-usage-tracker)

## License

[MIT](LICENSE)
