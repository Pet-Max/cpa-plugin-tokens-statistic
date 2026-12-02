<p align="center"><img src="images/logo.svg" width="120" alt="Tokens Statistic"></p>

<h1 align="center">Tokens Statistic</h1>

<p align="center">简体中文 | <a href="README_EN.md">English</a></p>

<p align="center">
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/License-MIT-blue"></a>
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/Pet-Max/cpa-plugin-tokens-statistic?logo=github&label=Release"></a>
  <a href="https://go.dev"><img alt="Go" src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoSize=auto&label=%E8%AF%AD%E8%A8%80"></a>
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases/latest"><img alt="Platform" src="https://img.shields.io/badge/Platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey"></a>
</p>

<p align="center">如果这个插件对你有帮助，欢迎点个 ⭐ Star，这是对我最好的认可与鼓励。</p>

<p align="center">
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/stargazers">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="images/star-banner-dark.svg">
      <source media="(prefers-color-scheme: light)" srcset="images/star-banner-light.svg">
      <img alt="Star Pet-Max/cpa-plugin-tokens-statistic on GitHub" src="images/star-banner-light.svg" width="560">
    </picture>
  </a>
</p>

Tokens Statistic 是一个 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) 用量统计插件。安装后会在管理中心新增「Tokens Statistic」页面，记录每次调用的模型、Token 消耗与耗时，追踪成败状态与缓存命中，并以服务健康、趋势图和多维明细表呈现，支持任意时间范围查询。所有数据仅存于本地数据库，不上传第三方。

<p align="center"><img src="images/desktop/cn/dashboard-cards.png" width="720" alt="指标卡片"></p>
<p align="center">📸 <a href="preview.md">查看完整界面预览</a> · 指标卡片 · 服务健康 · Tokens 分析 · 请求明细 · 模型明细 · 模型价格与同步</p>

## 主要功能

- **全面指标采集**：记录输入 / 输出 / 思考与缓存读写 Token，同时统计首字耗时 TTFT、总延迟与 TPS，以及成败状态、缓存命中率与预估花费
- **多维分组与明细表**：提供请求明细与模型明细视图，支持按模型、上游模型与 API Key 等 10 个维度自由组合分组，隐藏分组列即自动合并行
- **服务健康与趋势分析**：内置指标卡片、服务健康面板与 Tokens 分析趋势图，追踪最近 24 次调用及近 24 小时、24 天成功率滚动窗口，支持分钟至月聚合、滚轮缩放平移与单模型下钻
- **灵活时间范围**：支持今天、最近 5 小时 / 7 天 / 30 天、当月及精确到秒的自定义区间
- **模型价格与费用估算**：支持手动定价与长上下文阶梯计价，可从 `models.dev` 同步参考价并配置提供商优先级、后缀忽略与模型映射，支持 USD / CNY 汇率切换
- **筛选与偏好持久化**：支持多 API Key 并集筛选、来源与模型级联收窄及自定义备注。时间范围、显隐设置与分页、Token 单位等偏好均保存在本地数据库
- **报表导出与全量备份**：支持按当前筛选导出请求与模型明细 CSV，或生成汇总统计图片 PNG，同时支持 `.db` 完整备份与覆盖恢复
- **多语言与跨平台**：内置简体中文、繁体中文、英文、俄文、韩文、越南文与土耳其文 7 种语言，自动跟随管理中心或系统主题与语言。提供 Linux、macOS 与 Windows 平台 `amd64` / `arm64` 单文件动态库

## 部署

**推荐方式**：在 CPA 插件商店内一键安装。

**手动安装**：

1. 从 [Releases](https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases) 下载对应平台的 zip 并解压出动态库。
2. 将动态库放入 CLIProxyAPI 目录下的 `plugins/<系统>/<架构>/`。
3. 在 CLIProxyAPI 的 `config.yaml` 中启用插件。`enabled` 为必填项，宿主默认不加载未显式启用的插件：

```yaml
plugins:
  enabled: true
  configs:
    tokens-statistic:
      enabled: true
      # db: ""                         # 统计数据库路径，默认留空保存在与 plugins 同级的 data/tokens-statistic.db
      # retention: 365                 # 保留天数，支持 1–3650，默认 365，高流量建议 30–90
      # health_warn: 95                # 降级阈值，支持 0–100，默认 95
      # health_crit: 80                # 异常阈值，支持 0–100，默认 80
      # flush: ""                      # 批量写入间隔，支持 1s–1h，默认留空表示每条立即提交
      # secret: "请改为不少于32字节随机值" # API Key 加密密钥，公开部署须改为 ≥32 字节随机值，设为 "" 可关闭追踪，默认 123456
```

4. 配置字段说明：

| 字段 | 默认值 | 说明 |
|---|---|---|
| `db` | `<CLIProxyAPI 目录>/data/tokens-statistic.db` | 数据库路径，留空自动存于与 `plugins` 同级的 `data/` 目录，相对路径按工作目录解析 |
| `retention` | `365` | 分钟级统计与请求明细保留天数，取值 `1`–`3650`，过期自动清理。高流量建议调至 `30`–`90` 天并配合 `flush: "5s"`。网页备份导入导出上限 `64 MiB`，超出后请直接备份宿主机 `.db` 文件 |
| `health_warn` | `95` | 服务健康降级阈值，成功率低于该值标黄。取值 `0`–`100` 且须大于 `health_crit` |
| `health_crit` | `80` | 服务健康异常阈值，成功率低于该值标红。取值 `0`–`100` 且须小于 `health_warn` |
| `flush` | 空 | 留空每条立即提交。设为 `1s`–`1h` 则按间隔批量写入，攒满 100 条也会提前落盘，高并发或慢盘建议设为 `5s` |
| `secret` | `123456` | API Key 加密与索引密钥。默认值仅限本地测试，公开部署须改为至少 32 字节随机值。面板留空或省略均回退默认值，仅在 `config.yaml` 显式设为 `""` 才禁用追踪。换密钥后历史保留，旧密文不再解密 |

## 隐私与安全

- 不采集也不保存 prompt、请求正文或响应正文，仅记录统计所需的元数据与计数
- 统计与明细仅存于本地数据库，不上传第三方。仅手动同步参考价或切换 CNY 汇率会向 `models.dev` 或 `open.er-api.com` 发起只读 `GET` 请求，不携带任何用户数据
- 被统计的 API Key 以密文和指纹存入数据库，明文仅经管理密钥校验后按需返回，不写入页面静态内容、日志或浏览器存储。启用追踪且公开部署时，请务必替换默认 `secret` 防止库文件泄露后还原明文
- 仪表盘与全部管理操作均受 CLIProxyAPI 管理密钥保护。管理中心内自动复用登录态，独立访问需验证管理密钥，默认仅存于当前标签页 `sessionStorage` 并在关闭后失效，勾选「记住凭据」后才混淆存入 `localStorage`

## 构建与测试

- **环境要求**：Go 1.26+ 并开启 `CGO_ENABLED=1`。交叉编译推荐 [zig](https://zig.dev)，也可用 MinGW-w64 或 `aarch64-linux-gnu-gcc`。打包 zip 依赖 `zip` 或 `python`，其中 Windows 构建脚本使用 `python`
- **本地构建**：脚本产物默认输出到 `dist/release/<版本>/`，含对应平台 zip 与 `checksums.txt`，可通过 `VERSION` 覆盖版本号。`dist/` 不提交进 Git

| 平台 | 命令 |
|---|---|
| Linux amd64 | `bash scripts/build-linux-amd64.sh` |
| Linux arm64 | `bash scripts/build-linux-arm64.sh` |
| Windows amd64 / arm64 | `powershell -ExecutionPolicy Bypass -File scripts/build_dll.ps1` |

- **macOS 本机构建**：直接执行 `CGO_ENABLED=1 go build -buildmode=c-shared -o tokens-statistic.dylib .`，再用 `bash scripts/verify-darwin-arm64.sh` 或 `bash scripts/verify-darwin-amd64.sh` 验证
- **验证测试**：运行 `gofmt -w . && go vet ./... && go test -count=1 ./...`。浏览器回归测试为可选项，依赖 Node.js、Chrome / Edge 与 `npm ci` 安装的 `playwright-core`，自定义浏览器路径可设 `CHROME_PATH`。缺少环境时会自动跳过，强制校验可设 `REQUIRE_BROWSER_TESTS=1`

## 鸣谢

[AITNR](https://github.com/AITNR/cap-token-usage-tracker)

## License

[MIT](LICENSE)
