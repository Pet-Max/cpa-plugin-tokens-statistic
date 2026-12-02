<p align="center"><img src="images/logo.svg" width="120" alt="Tokens Statistic"></p>

<h1 align="center">Tokens Statistic</h1>

<p align="center"><a href="README.md">简体中文</a> | English</p>

<p align="center">
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/License-MIT-blue"></a>
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/Pet-Max/cpa-plugin-tokens-statistic?logo=github&label=Release"></a>
  <a href="https://go.dev"><img alt="Go" src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoSize=auto&label=Language"></a>
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases/latest"><img alt="Platform" src="https://img.shields.io/badge/Platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey"></a>
</p>

Tokens Statistic is a usage-analytics plugin for [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI). Once installed, it adds a "Tokens Statistic" page to the Management Center that records each call's model, token usage, latency, outcome, and cache hits, presenting them through service health indicators, trend charts, and multi-dimensional detail tables across any time range. All usage statistics and request records stay in a local database and are never uploaded to third parties.

<p align="center"><img src="images/desktop/en/dashboard-cards.png" width="720" alt="Metric cards"></p>
<p align="center">📸 <a href="preview.md#english">Preview</a> (Metric cards · Service health · Tokens analysis · Request details · Model details · Pricing & sync)</p>

## Features

- **Comprehensive metrics**: Records model, input / output / reasoning / cache-read / cache-creation tokens, TTFT, latency, TPS, request outcome, cache hit rate, and estimated cost for every call
- **Multi-dimensional grouping**: Groups metrics flexibly by model, alias, upstream response model, provider, source, executor, auth type, service tier, reasoning effort, and API key, automatically merging rows when columns are hidden
- **Dashboards & service health**: Summary cards, a Service Health panel (tracking success rates over the last 24 calls plus rolling 24-hour and 24-day windows), a Tokens Analysis trend chart, model details, and per-request details
- **Flexible time ranges & trend exploration**: Supports Today, Last 5 hours / 7 days / 30 days, Current month, and second-precision custom ranges. Aggregate trends from minute to month granularity with scroll-wheel zoom, pan, and single-model drill-down
- **Model pricing & cost estimation**: Supports manual pricing and long-context tiered rates, syncs reference prices from `models.dev` with configurable provider priority, suffix stripping, and model mappings, and switches between USD and CNY
- **API-key filtering & persisted preferences**: Filter by multiple API keys as a union with cascading source and model choices, and manage custom labels. Time ranges, section visibility settings, table page sizes, column visibility, and token display units are persisted in the local database
- **Reports & database backups**: Export filtered request and model details as CSV or download a summary stats PNG image, and export a full `.db` backup or restore one to replace existing data
- **Multilingual & theme-aware UI**: Includes Simplified Chinese, Traditional Chinese, English, Russian, Korean, Vietnamese, and Turkish. Follows the Management Center theme and language by default, falling back to system theme and browser language when opened standalone
- **Cross-platform single-file binary**: Distributed as a standalone shared library for `amd64` and `arm64` across Linux, macOS, and Windows

## Deployment

**Method 1 (recommended)**: one-click install from the CPA plugin store.

**Method 2**:

1. Download the zip for your platform from [Releases](https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases) and extract the dynamic library.
2. Place the library under `plugins/<os>/<arch>/` in your CLIProxyAPI directory.
3. Configure it in CLIProxyAPI's config.yaml (`enabled` is required — the host does not load plugins that are not explicitly enabled):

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
| `db` | `<CLIProxyAPI dir>/data/tokens-statistic.db` | Path to the statistics database file. Leave empty to store automatically at `data/tokens-statistic.db` alongside `plugins`. Relative paths resolve against the CLIProxyAPI working directory |
| `retention` | `365` | Days to retain per-minute aggregates and request details, from `1` to `3650`. Expired records are pruned automatically. For high-traffic deployments, lowering this to `30`–`90` days together with `flush: "5s"` is recommended. Web backup export and restore are capped at `64 MiB`. Once the database exceeds that size, back up the `.db` file directly on the host |
| `health_warn` | `95` | Service Health degraded threshold, turning yellow below this success rate. Must be `0`–`100` and greater than `health_crit` |
| `health_crit` | `80` | Service Health error threshold, turning red below this success rate. Must be `0`–`100` and less than `health_warn` |
| `flush` | empty | Leave empty to commit every record immediately. Setting a `1s`–`1h` interval batches writes and flushes early once 100 records accumulate. `5s` is recommended for high traffic or slower disks |
| `secret` | `123456` | Key used for API-key encryption and indexing. Default `123456` is for local testing only, so use at least 32 random bytes in public deployments. Leaving it blank in the config panel or omitting it falls back to the default, and only setting `""` explicitly in `config.yaml` disables tracking. Rotating keys preserves history, though older ciphertext is no longer decrypted |

## Privacy and Security

- Prompts, request bodies, and response bodies are never collected or stored, keeping only the metadata and counters needed for statistics
- Usage statistics and request records remain in the local database and are never uploaded to third parties. Outbound read-only `GET` requests go only to `models.dev` or `open.er-api.com` when you manually sync reference prices or switch the display currency to CNY, without sending any user requests or usage data
- Tracked API keys are stored encrypted with keyed fingerprints. Plaintext is returned on demand only through authenticated management endpoints and is never written into static page markup, logs, or browser storage
- Dashboard access and all management operations require the CLIProxyAPI management key. Opening the dashboard inside the Management Center reuses your signed-in session automatically. Standalone access prompts for the management key, storing it in the current tab's `sessionStorage` by default so it clears once the tab closes, and persisting an obfuscated copy in `localStorage` only when "Remember credentials" is checked
- If API-key tracking is enabled on a public deployment, replace the default test secret `123456` with at least 32 random bytes so leaked database files or exported backups cannot reveal plaintext API keys

## Build and Test

The instructions below are for building from source or contributing. Local build scripts under `scripts/` cover 4 targets across Linux and Windows, outputting only to local `dist/` without being tracked by Git. Official releases are built by CI when a maintainer pushes a `v*` tag, publishing packages for all 6 platforms including macOS. On macOS itself, you can also compile natively with `go build -buildmode=c-shared` and verify with `scripts/verify-darwin.sh`. Building requires Go 1.26+ with `CGO_ENABLED=1`. Cross-compilation works best with [zig](https://zig.dev), while MinGW-w64 and `aarch64-linux-gnu-gcc` can also be used when targeting Windows or Linux arm64 respectively.

| Platform | Command |
|---|---|
| Linux amd64 | `bash scripts/build-linux-amd64.sh` |
| Linux arm64 | `bash scripts/build-linux-arm64.sh` |
| Windows amd64 / arm64 | `powershell -ExecutionPolicy Bypass -File scripts/build_dll.ps1` |

- **Artifacts**: Written to `dist/release/v<version>/`, containing `tokens-statistic_<version>_<platform>.zip` and `checksums.txt` for each built platform using the same packaging layout as CI releases. Override the version via `VERSION`
- **Tests**: Run `gofmt -w . && go vet ./... && go test -count=1 ./...`. Optional browser regression tests require Node.js, Chrome / Edge, and `playwright-core` installed via `npm ci`. Standard browser locations are detected automatically, or you can set `CHROME_PATH` for custom paths. When those browser dependencies are missing, only the browser regression tests are skipped automatically, unless `REQUIRE_BROWSER_TESTS=1` is set

## Acknowledgements

[AITNR](https://github.com/AITNR/cap-token-usage-tracker)

## License

[MIT](LICENSE)
