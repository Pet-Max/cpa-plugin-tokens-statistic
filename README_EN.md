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

Tokens Statistic is a usage analytics plugin for [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI). Once installed, it adds a **Tokens Statistic** page to the Management Center featuring metric cards, real-time throughput gauges, service health, trend charts, and multi-dimensional tables. Track live RPM and TPM alongside total calls, success and cache rates, token breakdowns, TTFT, and total latency over any time range, with filtering and grouping across multiple API keys. It also includes model pricing and cost estimation, CSV/PNG exports, `.db` backup and restore, and 7 built-in languages. All data stays in a local database and is never uploaded to third parties.

<p align="center"><img src="images/desktop/en/dashboard-cards.png" width="720" alt="Metric cards"></p>
<p align="center">📸 <a href="preview.md#english">Full preview</a> · Metric cards · Real-time throughput · Service health · Tokens analysis · Request details · Model details · Model pricing & sync</p>

## Deployment

**Recommended**: One-click install from the CPA Plugin Store.

**Manual install**:

1. Download the zip archive for your platform from [Releases](https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases) and extract the shared library.
2. Place the library under `plugins/<os>/<arch>/` in your CLIProxyAPI directory.
3. Enable the plugin in CLIProxyAPI's `config.yaml`. Setting `enabled: true` is required, as the host skips plugins that are not explicitly enabled:

```yaml
plugins:
  enabled: true
  configs:
    tokens-statistic:
      enabled: true
      # db: ""                         # Database path (empty defaults to data/tokens-statistic.db beside plugins)
      # retention: 365                 # Retention in days (1–3650, default 365; 30–90 recommended for high traffic)
      # health_warn: 95                # Degraded health threshold (0–100, default 95)
      # health_crit: 80                # Error health threshold (0–100, default 80)
      # flush: ""                      # Batch flush interval (1s–1h; empty commits each record immediately)
      # secret: "replace-with-a-32-plus-byte-random-secret" # API key encryption secret (>=32 UTF-8 bytes; shorter custom values fail startup; "" disables tracking; default 123456)
```

4. Configuration reference:

| Field | Default | Description |
|---|---|---|
| `db` | `<CLIProxyAPI dir>/data/tokens-statistic.db` | Database file path. Leave empty to store it in `data/` alongside `plugins`. Relative paths resolve against the working directory. |
| `retention` | `365` | Days to retain per-minute aggregates and request details (`1`–`3650`); expired records are pruned automatically. For high-traffic setups, `30`–`90` days with `flush: "5s"` is recommended. Web backup and restore are capped at `64 MiB`; back up larger `.db` files directly on the host. |
| `health_warn` | `95` | Degraded threshold for Service Health; status turns yellow when the success rate drops below this value. Range `0`–`100`, must be greater than `health_crit`. |
| `health_crit` | `80` | Error threshold for Service Health; status turns red when the success rate drops below this value. Range `0`–`100`, must be less than `health_warn`. |
| `flush` | empty | Leave empty to commit each record immediately. Set `1s`–`1h` to batch writes at that interval (flushing early once 100 records accumulate); `5s` is recommended for high concurrency or slower disks. |
| `secret` | `123456` | Secret used to encrypt and index API keys. The default `123456` is for local testing only. Use at least 32 random bytes for public deployments, as custom non-empty values under 32 bytes reject startup. Omitting this field or leaving it blank in the UI falls back to the default, and only an explicit `""` in `config.yaml` disables tracking. Rotating the secret preserves history, but previously encrypted keys can no longer be decrypted. |

## Privacy and Security

- Prompts, request bodies, and response bodies are never collected or stored; only the metadata and counters needed for analytics are recorded.
- All statistics and request details remain in your local database and are never uploaded to third parties. The only outbound traffic consists of read-only `GET` requests to `models.dev` (when manually syncing reference prices) or `open.er-api.com` (when switching to CNY), with no user data attached.
- Tracked API keys are stored as ciphertext alongside keyed fingerprints. Plaintext keys are returned on demand only through authenticated management endpoints and are never written to static page markup, logs, or browser storage. If tracking is enabled on a public deployment, be sure to replace the default `secret` so a leaked database cannot be used to recover plaintext keys.
- Dashboard access and all management operations are protected by the CLIProxyAPI management key. When opened inside the Management Center, the dashboard automatically reuses your signed-in session. Standalone access prompts for the key and keeps it in `sessionStorage` for the current tab (cleared on close); an obfuscated copy is saved to `localStorage` only when "Remember credentials" is checked.

## Build and Test

- **Prerequisites**: Go 1.26+ with `CGO_ENABLED=1`. For cross-compilation, [zig](https://zig.dev) is recommended, though MinGW-w64 and `aarch64-linux-gnu-gcc` also work. Zip packaging requires `zip` or `python` (the Windows build script uses `python`).
- **Local builds**: Build scripts output each platform's zip archive and `checksums.txt` to `dist/release/<version>/` (set `VERSION` to override the default version). `dist/` is gitignored.

| Platform | Command |
|---|---|
| Linux amd64 | `bash scripts/build-linux-amd64.sh` |
| Linux arm64 | `bash scripts/build-linux-arm64.sh` |
| Windows amd64 / arm64 | `powershell -ExecutionPolicy Bypass -File scripts/build_dll.ps1` |

- **Native macOS build**: Run `CGO_ENABLED=1 go build -buildmode=c-shared -o tokens-statistic.dylib .`, then verify with `bash scripts/verify-darwin-arm64.sh` or `bash scripts/verify-darwin-amd64.sh`.
- **Tests**: Run `gofmt -w . && go vet ./... && go test -count=1 ./...`. Browser regression tests are optional and require Node.js, Chrome or Edge (set `CHROME_PATH` for a custom binary), and `playwright-core` installed via `npm ci`. They are skipped automatically when those dependencies are unavailable; set `REQUIRE_BROWSER_TESTS=1` to enforce them.

## Acknowledgements

[AITNR](https://github.com/AITNR/cap-token-usage-tracker)

## License

[MIT](LICENSE)
