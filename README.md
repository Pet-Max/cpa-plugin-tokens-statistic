<p align="center"><img src="images/logo.svg" width="120" alt="Tokens Statistic"></p>

<h1 align="center">Tokens Statistic</h1>

<p align="center">简体中文 | <a href="README_EN.md">English</a></p>

<p align="center">
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/License-MIT-blue"></a>
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/Pet-Max/cpa-plugin-tokens-statistic?logo=github&label=Release"></a>
  <a href="https://go.dev"><img alt="Go" src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoSize=auto&label=%E8%AF%AD%E8%A8%80"></a>
  <a href="https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases/latest"><img alt="Platform" src="https://img.shields.io/badge/Platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey"></a>
</p>

Tokens Statistic 是一个 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) 用量统计插件。安装后，管理中心会新增「Tokens Statistic」页面，记录每次调用的模型、Token 消耗、延迟、成败与缓存命中，并以服务健康状态、趋势图和多维明细表呈现，支持任意时间范围查询。所有统计与调用明细均保存在本地数据库，不上传第三方。

<p align="center"><img src="images/desktop/cn/dashboard-cards.png" width="720" alt="指标卡片"></p>
<p align="center">📸 <a href="preview.md">界面预览</a>（指标卡片 · 服务健康 · Tokens 分析 · 请求明细 · 模型明细 · 价格同步）</p>

## 主要功能

- **全面指标采集**：记录每次调用的模型、输入 / 输出 / 思考 / 缓存读取 / 缓存创建 Token、首字耗时 TTFT、延迟、TPS、成败状态、缓存命中率与估算费用
- **多维分组统计**：支持按模型、别名、上游响应模型、提供商、来源、执行器、认证类型、服务层级、思考强度与 API Key 组合分组，隐藏维度列时自动合并行
- **可视化与服务健康**：提供指标卡片、服务健康面板（覆盖最近 24 次调用及近 24 小时、近 24 天成功率滚动窗口）、Tokens 分析趋势图、模型明细表与请求明细表
- **灵活时间与粒度探索**：支持今天、最近 5 小时 / 7 天 / 30 天、当月及精确到秒的自定义区间。趋势图支持分钟至月聚合、滚轮缩放平移与单模型下钻
- **模型价格与费用估算**：支持手动维护价格与长上下文阶梯定价，可从 `models.dev` 同步参考价并配置提供商优先级、后缀忽略与模型映射，支持 USD / CNY 汇率切换
- **API Key 与显示偏好**：支持多 API Key 并集筛选并联动收窄来源与模型可选项，支持自定义备注。时间范围、区块显隐设置、表格每页条数、列显隐与 Token 单位均持久保存在本地数据库
- **报表导出与数据备份**：支持按当前筛选导出请求与模型明细 CSV，以及汇总统计图片 PNG，支持导出与导入 `.db` 文件完成全量备份与覆盖恢复
- **多语言与主题适配**：内置简体中文、繁体中文、英文、俄文、韩文、越南文、土耳其文 7 种语言，默认跟随管理中心主题与语言，独立访问时适配系统主题与浏览器语言
- **跨平台单文件插件**：提供 Linux、macOS 与 Windows 平台下 `amd64` / `arm64` 单文件动态库

## 部署

**方法 1（推荐）**：在 CPA 插件商店内一键安装。

**方法 2**：

1. 从 [Releases](https://github.com/Pet-Max/cpa-plugin-tokens-statistic/releases) 下载对应平台的 zip 并解压，得到一个动态库文件。
2. 将动态库文件放入 CLIProxyAPI 目录下的 `plugins/<系统>/<架构>/`。
3. 在 CLIProxyAPI 的 config.yaml 中配置（`enabled` 必填，宿主默认不加载未显式启用的插件）：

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
| `db` | `<CLIProxyAPI 目录>/data/tokens-statistic.db` | 统计数据库文件路径。默认留空，自动保存在与 `plugins` 同级的 `data/tokens-statistic.db`。填写相对路径时按 CLIProxyAPI 工作目录解析 |
| `retention` | `365` | 分钟级统计与请求明细的保留天数，支持 `1`–`3650` 天，过期数据会自动清理。高流量部署建议调低至 `30`–`90` 天并配合 `flush: "5s"` 使用。网页端导出与导入备份上限为 `64 MiB`，数据库超出该大小后请直接备份宿主机上的 `.db` 文件 |
| `health_warn` | `95` | 服务健康面板的降级阈值，成功率低于该值时标黄。取值 `0`–`100`，必须大于 `health_crit` |
| `health_crit` | `80` | 服务健康面板的异常阈值，成功率低于该值时标红。取值 `0`–`100`，必须小于 `health_warn` |
| `flush` | 空 | 默认留空，表示每条记录到达后立即提交。填写 `1s`–`1h` 的时间间隔后按间隔批量写入，期间攒满 100 条也会提前写入。高并发或磁盘较慢时建议设为 `5s` |
| `secret` | `123456` | 用于加密并索引 API Key。默认 `123456` 仅限本地测试，公开部署请设为至少 32 字节随机值。在面板留空或配置中省略均会回退默认值，仅在 `config.yaml` 中显式设为 `""` 时禁用追踪。更换密钥后历史记录仍保留，但旧密文不再解密显示 |

## 隐私与安全

- 不采集也不保存 prompt、请求正文或响应正文，仅记录统计所需的元数据与计数
- 统计数据与请求明细始终保存在本地数据库中，不会上传至任何第三方。仅当手动同步 `models.dev` 参考价格或切换 CNY 汇率时，后端才会向 `models.dev` 或 `open.er-api.com` 发起只读 `GET` 请求拉取公开数据，不附带用户请求或用量信息
- 被统计的 API Key 以密文加指纹形式存储在数据库中，明文仅在通过管理密钥校验的管理接口按需返回，不会写入页面静态内容、日志或浏览器存储
- 仪表盘数据与全部管理操作均受 CLIProxyAPI 管理密钥保护。管理中心内自动复用已登录身份，独立访问时需验证管理密钥，默认仅保存在当前标签页的 `sessionStorage` 中并在关闭标签页后失效，仅主动勾选「记住凭据」后才会混淆保存在本地 `localStorage`
- 若启用了 API Key 追踪，公开部署请务必将默认密钥 `123456` 替换为至少 32 字节随机值，防止数据库或备份文件泄露后还原出明文 Key

## 构建与测试

以下内容适用于需要自行编译或参与贡献的开发者。本地构建脚本位于 `scripts/`，覆盖 Linux 与 Windows 共 4 个平台，产物仅输出到本地 `dist/` 且不提交进 Git。正式发布由仓库维护者推送 `v*` 标签触发 CI，自动构建含 macOS 在内的 6 个平台并发布稳定版 Release。在 macOS 本机也可直接执行 `go build -buildmode=c-shared` 编译，并通过 `scripts/verify-darwin.sh` 验证。构建需 Go 1.26+ 并开启 `CGO_ENABLED=1`，交叉编译推荐使用 [zig](https://zig.dev)，编译 Windows 或 Linux arm64 目标时也可分别使用 MinGW-w64 或 `aarch64-linux-gnu-gcc`。

| 平台 | 命令 |
|:--|:--|
| Linux amd64 | `bash scripts/build-linux-amd64.sh` |
| Linux arm64 | `bash scripts/build-linux-arm64.sh` |
| Windows amd64 / arm64 | `powershell -ExecutionPolicy Bypass -File scripts/build_dll.ps1` |

- **产物输出**：生成到 `dist/release/v<版本>/`，目录内包含对应平台的 `tokens-statistic_<版本>_<平台>.zip` 和 `checksums.txt`，打包格式与 CI Release 一致。版本号可通过 `VERSION` 环境变量覆盖
- **验证测试**：运行 `gofmt -w . && go vet ./... && go test -count=1 ./...`。可选的浏览器回归测试依赖 Node.js、Chrome / Edge 与通过 `npm ci` 安装的 `playwright-core`。标准安装路径下的浏览器会自动识别，位于其他路径时可设置 `CHROME_PATH`。缺少上述依赖时仅自动跳过浏览器回归测试，如需强制检查可设置 `REQUIRE_BROWSER_TESTS=1`

## 鸣谢

[AITNR](https://github.com/AITNR/cap-token-usage-tracker)

## License

[MIT](LICENSE)
