# MoviePilot Plugins Collection

<div align="center">

![MoviePilot](https://img.shields.io/badge/MoviePilot-V2%20%7C%20V3%20%7C%20Neo--Go-6C5AE0.svg)
![License](https://img.shields.io/badge/license-MIT-34D399.svg)

**跨三代架构的 MoviePilot 插件集合：索引器聚合集成 & Trakt 观影同步**

[生态矩阵](#-生态矩阵与版本映射) •
[V3 核心特性](#-moviepilot-v3-升级亮点) •
[Neo-Go 使用指引](#-moviepilot-neo-go-接入指引) •
[Trakt 双模式](#-traktsync-20252026-双认证模式) •
[开发与门禁](#-开发测试与-ci-门禁)

</div>

---

## 📦 生态矩阵与版本映射

| 代际 / 宿主 | 目录与清单 | 包含插件 | 适用版本 | 核心技术栈 |
|---|---|---|---|---|
| **MoviePilot V2** | `plugins.v2/`<br>[package.v2.json](package.v2.json) | `ProwlarrIndexer` (`v1.8.0`)<br>`JackettIndexer` (`v1.8.0`)<br>`TraktSync` (`v0.6.0`) | `<3.0.0` | Python V2 插件接口、安全 XML/日志脱敏与 Trakt 双认证回溯修复 |
| **MoviePilot V3** | `plugins.v3/`<br>[package.v3.json](package.v3.json) | `ProwlarrIndexer` (`v3.1.0`)<br>`JackettIndexer` (`v3.1.0`)<br>`TraktSync` (`v3.1.0`) | `>=3.0.0` | 纯 `app.sdk.*`、真异步并发、`ZoneInfo` 宿主调度、Pydantic `schemas.Response[T]`、Vue 3 Module Federation 工作台 |
| **MoviePilot-Neo-Go** | `plugins.neo/`<br>[registry.json](registry.json) | `ProwlarrIndexer` (`v1.0.0`)<br>`JackettIndexer` (`v1.0.0`)<br>`CloudflareSpeedTest` (`v1.0.0`) | `Neo-Go >= v1.0.0` | Go 1.27 独立进程 (`api_version: 1`)、UDS RPC、MCP 只读工具、工作流动作、`neo.sites.json` 导出、Cloudflare IP 优选与站点 Hosts 自动托管、Quiet Workbench UI |

> [!NOTE]
> `TraktSync` 暂不移植至 `moviepilot-neo-go`（因 Trakt 免费账号 1 个活跃应用限制，优先保障 MoviePilot V2/V3 的免 OAuth 公开模式体验）。

---

## ✨ MoviePilot V3 升级亮点

### 1. `ProwlarrIndexer` & `JackettIndexer` (`v3.1.0`)
- **站点管理一致体验**：保留虚拟站点注册（无 `"search"` 键避免 `SiteSpider` 误报错），通过只读 `ContextVar` 搜索桥透传当前搜索选站与 `mediainfo`，完全遵循「站点管理」勾选范围且消除旧版双搜猴子补丁。
- **真异步高并发**：Prowlarr 单次请求批量查询多 `indexerIds`；Jackett 使用 `asyncio.Semaphore(6)` 受控并发检索 + 安全 `ElementTree`（10 MiB 限长且拒绝 `<!DOCTYPE`/`<!ENTITY`）。
- **系统联动音乐分类**：动态读取宿主 `settings.MUSIC_ENABLE`，系统开启音乐搜索时自动放开 Torznab `3000–3999` 与纯音乐站，关闭时自动屏蔽，保持零多余配置开关。
- **Vue 3 联邦工作台**：配置弹窗内置连通性测试与策略状态条；详情工作台提供索引器矩阵、安全复制 RSS（走 Bearer `/rss_url` 接口，不在 DOM `<a>` 暴露明文 `apikey`）与实时试搜沙盒。

### 2. `TraktSync` (`v3.1.0`)
- **统一媒体身份与平滑迁移**：启动时幂等迁移旧 `history` 的 `tmdbid` 为 V3 `media_source` / `media_id`，支持 `TMDB → IMDb → TVDB → Title+Year` 多源回退识别，并修复 TMDB `404` 链接与自定义列表状态/单季同步缺陷。
- **单季精准删除**：按 `(media_source, media_id, season)` 精确删除记录与对应季订阅，绝不误删同一剧集的其它季。
- **可选左侧导航栏入口**：配置弹窗支持开启「显示到左侧导航栏」（默认关闭），启用后将同期中心挂载至左侧订阅菜单。

---

## 🧭 MoviePilot-Neo-Go 接入指引

在 `moviepilot-neo-go` 中，第三方插件进程通过受权 `site:read` 访问宿主站点，不直接向数据库写站。请通过以下两步将 Prowlarr / Jackett 索引器加入 Neo 聚合搜索与订阅 RSS：

1. **添加第三方插件源**
   在 Neo-Go 插件源配置中填入本仓库源索引地址（通过 CI workflow `.github/workflows/plugin-pack.yml` 打包发布并自动将带 `sha256` 的 `registry.json` 同步至 `main` 与 Release 附件）：
   ```
   https://raw.githubusercontent.com/mitlearn/MoviePilot-PluginsV2/main/registry.json
   ```
   > 也可直接使用对应 Release 附件中的固定版本源地址：`https://github.com/mitlearn/MoviePilot-PluginsV2/releases/download/v1.0.0/registry.json`。
2. **导出并启用 `neo.sites.json` 热更新**
   - 在插件的 **Quiet Workbench** 右上角点击 **「导出 neo.sites.json / RSS」**，下载生成的 `neo.sites.json` 与 SHA-256 校验文件 `manifest.json`。
   - 将两个文件放入 Neo 配置目录的 `<CONFIG_DIR>/sites/` 下（`BundleRegistry.ReloadHotOverlay` 自动免重启热加载）。
   - 在 Neo「站点管理」中添加对应虚拟域名（如 `prowlarr_indexer.12` / `jackett_indexer.iptorrents`）即可在主搜索与订阅中原生使用 Torznab 搜索和 RSS。
3. **`CloudflareSpeedTest` 原生 IP 优选与站点 Hosts 绑定**
   - 下载 `XIU2/CloudflareSpeedTest`（`cfst`）时原生遵守 Neo 代理配置（`metadata:read` `NetFetch` 复用宿主代理查询版本 + 继承 `GITHUB_PROXY` / `PROXY_HOST` 下载二进制并校验 SHA-256），运行 `cfst` 测速时自动剥离代理环境变量以确保直连延迟真实准确。
   - 通过「优选站点 & Hosts 映射」页签直接从 Neo「站点管理」（`site:read`）勾选需要加速的站点（支持一键探测 Cloudflare 站点），自动提取站点域名并写入受管 `# >>> MoviePilot-Neo CloudflareSpeedTest` Hosts 区块（彻底告别旧版需要联动 `CustomHosts` 与手填占位 IP 的痛点）；若容器内 `/etc/hosts` 只读，自动提供可复制 Hosts 片段与 Docker `extra_hosts` 降级指引。

---

## 🔐 TraktSync 2025–2026 双认证模式

| 模式 | 适用场景 | 免费 1-App 配额 | 凭据有效期 | 配置要点 |
|---|---|---|---|---|
| **公开账号模式（免 OAuth，推荐）** | 个人资料与列表设为公开的免费 Trakt 账号 | **0 占用** | 永不过期 | 仅需 Trakt 用户名 + Client ID |
| **OAuth Device Flow** | 私密账号或 Trakt VIP | 占用 1 个活跃应用连接 | Access Token 24h 自动静默续期 | 点击获取 8 位设备码并在 `trakt.tv/activate` 确认 |

> 旧版 `urn:ietf:wg:oauth:2.0:oob` 回调与详情页匿名 `/auth` HTML 端点均已彻底退役。

---

## 🛠 安装方式

### MoviePilot V2 / V3 插件市场（推荐）
1. 进入 **设置 → 插件 → 插件市场**，点击右上角设置添加仓库：
   ```
   https://github.com/mitlearn/MoviePilot-PluginsV2
   ```
2. 宿主会自动按版本匹配 `package.v2.json`（`<3.0.0`）或 `package.v3.json`（`>=3.0.0`）。

### 各插件详细文档
- V3：[ProwlarrIndexer](plugins.v3/prowlarrindexer/README.md) · [JackettIndexer](plugins.v3/jackettindexer/README.md) · [TraktSync](plugins.v3/traktsync/README.md)
- V2：[ProwlarrIndexer](plugins.v2/prowlarrindexer/README.md) · [JackettIndexer](plugins.v2/jackettindexer/README.md) · [TraktSync](plugins.v2/traktsync/README.md)
- Neo-Go：[CloudflareSpeedTest](plugins.neo/cloudflarespeedtest/README.md) · [registry.json](registry.json)

---

## 🧪 开发测试与 CI 门禁

仓库已集成完整自动化门禁：
- **V2 / V3 门禁**（[release.yml](.github/workflows/release.yml)）：
  - `python .github/scripts/check_plugin_versions.py package.v2.json package.v3.json`
  - `python .github/scripts/check_federation_css.py`
  - `pytest tests/v3/`
- **Neo-Go Go 插件打包门禁**（[plugin-pack.yml](.github/workflows/plugin-pack.yml)）：
  - 对 `plugins.neo/prowlarrindexer`、`plugins.neo/jackettindexer` 与 `plugins.neo/cloudflarespeedtest` 执行 `go vet ./...`、`go test -race -count=1 ./...`，发布时按官方 `4Nest/moviepilot-neo-go-plugins` 流程调用 `mp-neo plugin pack` 打包多架构 `.tar.gz` 并更新 `registry.json`。

---

## 🐛 反馈与致谢

- 提交问题：**[🐛 报告 Bug](https://github.com/mitlearn/MoviePilot-PluginsV2/issues/new?template=bug_report.yml)** | **[✨ 功能建议](https://github.com/mitlearn/MoviePilot-PluginsV2/issues/new?template=feature_request.yml)**
- 感谢 [MoviePilot](https://github.com/jxxghp/MoviePilot)、[MoviePilot-Plugins](https://github.com/jxxghp/MoviePilot-Plugins)、[moviepilot-neo-go](https://github.com/4Nest/moviepilot-neo-go)、[Prowlarr](https://github.com/Prowlarr/Prowlarr)、[Jackett](https://github.com/Jackett/Jackett) 与 [Trakt.tv](https://trakt.tv)。
