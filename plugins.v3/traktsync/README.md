# TraktSync 插件使用说明 (MoviePilot V3)

> 本目录为 **MoviePilot V3 适配版 (v3.1.0)**（需要 MoviePilot v3.x）；V2 版见 `plugins.v2/traktsync`。

## 插件简介

TraktSync 是面向 MoviePilot V3 深度适配的 Trakt.tv 想看列表同步插件，采用纯 V3 SDK 模块化架构，并提供 Vue 3 模块联邦交互界面。

### 核心特性

- ✅ **双认证模式**：
  - **公开账号模式（免 OAuth，免费推荐）**：仅需 `Client ID` + `Trakt 用户名`，零 OAuth 配额占用，令牌永不过期。
  - **OAuth 授权模式（Device Flow）**：支持私密账号与私人列表，配置页内联 8 位设备授权码、自动轮询与 24h 令牌并发锁动态续期（已彻底淘汰旧版 `oob` 与回调域名）。
- ✅ **Watchlist 与自定义列表全同步**：支持电影、整剧及单季（`season`），自定义列表同步同样支持单季并自动修正订阅状态。
- ✅ **多源识别回退与身份迁移**：支持 `TMDB ID` -> `IMDb ID` -> `TVDB ID` -> `标题 + 年份` 四级识别回退，并幂等迁移旧版 `tmdbid` 历史至 `(media_source, media_id)` 与正确的 `movie`/`tv` TMDB 链接。
- ✅ **精确单季删除**：删除同步记录时可选择是否同步删除订阅；按 `(media_source, media_id, season)` 精确匹配，删除第 2 季不会误删第 1 季。
- ✅ **可选左侧导航入口**：内置独立「同步中心」全页，可在插件配置中按需开启显示到主界面左侧导航栏（默认关闭）。

---

## 认证配置指南

### 1. 创建 Trakt 应用

访问 [Trakt OAuth Applications](https://trakt.tv/oauth/applications/new) 创建应用：
- 仅使用 **公开账号模式**：只需获取 **Client ID**（Redirect URI 可填任意 `https://localhost`）。
- 使用 **OAuth 授权模式 (Device Flow)**：需获取 **Client ID** 与 **Client Secret**，在插件配置页点击 **获取设备授权码**，打开 `https://trakt.tv/activate` 输入 8 位授权码即可完成授权。

> [!NOTE]
> Trakt 免费账号最多允许 **1 个活跃 OAuth 应用**，且 Access Token 约 24 小时自动续期。如果您的 Watchlist 为公开状态，强烈建议优先使用免配额的「公开账号模式」。

---

## 模块结构

```text
plugins.v3/traktsync/
├── __init__.py          # 插件主入口、生命周期、调度器与回退 UI
├── models.py            # 数据模型、常量、脱敏工具与 TMDB URL 构造
├── client.py            # Trakt API v2 客户端（公开模式 / Device Flow / 24h 锁刷新）
├── sync_engine.py       # 同步引擎、身份迁移、多源识别与单季精确删除
├── api.py               # Bearer 鉴权 + 管理员校验 schemas.Response[T] API
├── package.json         # Vite + Vue 3 构建声明
├── vite.config.js       # @originjs/vite-plugin-federation 配置
├── src/components/      # Config.vue / AppPage.vue / Page.vue 源码
├── dist/assets/         # 预构建 ES Module Federation 产物
├── API_Document.md      # 插件 API 文档
└── README.md            # 使用说明
```
