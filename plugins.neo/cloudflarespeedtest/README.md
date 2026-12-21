# Cloudflare IP优选 (`CloudflareSpeedTest`) — MoviePilot-Neo-Go 原生插件

面向 `moviepilot-neo-go`（Plugin API v1，Go 1.27 独立二进制进程）的原生 **Cloudflare CDN IP 优选插件**，基于 [XIU2/CloudflareSpeedTest](https://github.com/XIU2/CloudflareSpeedTest) (`cfst` v2.3.5+)，彻底消除旧版 Python 插件对 `CustomHosts` 联动与占位 IP 的繁琐配置痛点（解决 [thsrite/MoviePilot-Plugins#248](https://github.com/thsrite/MoviePilot-Plugins/issues/248)）。

## 核心特性

1. **内置 Neo 站点选择器 + CF 站点探测**：
   - 通过受权 `site:read` (`host.ListSites`) 直接读取 Neo「站点管理」站点列表，一键勾选需要走优选 IP 的站点，并支持额外自定义域名（如 `api.themoviedb.org`）。
   - 自动过滤不可写 Hosts 的 IP 地址与内部虚拟索引器域名（`prowlarr_indexer.*` / `jackett_indexer.*`），完整保留 `www.` / 子域名 FQDN。
   - 内置 `POST /sites/probe` 并发探测站点 `Server: cloudflare` / `CF-RAY` 响应头，支持「仅选 CF 站点」快捷勾选。
2. **独立隔离的受管 Hosts 引擎（Docker 友好）**：
   - 使用专属起止标记块 `# >>> MoviePilot-Neo CloudflareSpeedTest START >>>` ... `# <<< MoviePilot-Neo CloudflareSpeedTest END <<<`，不破坏宿主原有 `/etc/hosts` 条目。
   - 自动创建原始与滚动备份（支持一键恢复与一键清理），优先原子写入并兼容 Docker 挂载 `/etc/hosts` 的 `EBUSY`/`EXDEV` 原地覆写回退。
   - 若容器 `/etc/hosts` 只读，自动在接口与 UI 中提供一键复制受管 Hosts 区块与 `docker-compose.yml` `extra_hosts` 片段。
3. **IPv4 / IPv6 / 双栈独立测速（修复上游 `-f` 覆盖缺陷）**：
   - 支持 `ipv4`、`ipv6` 与 `dual` 双栈模式；双栈模式分别运行 `ip.txt` 与 `ipv6.txt` 两轮测速，同时写入 A / AAAA 记录，并在候选排行中支持单协议族切换生效。
   - 纯 Go 标准库完成 `result.csv` 解析、`.tar.gz` / `.zip` 解压（含 ZipSlip/TarSlip 与符号链接防护、64 MiB 限长、GitHub API SHA-256 校验与旧版本原子保留），不依赖 `wget` / `tar` / `sed` / `awk` / Shell。
4. **默认跟随 Neo 系统代理与自动核心管理（免重复配置）**：
   - 版本元数据查询（UTF-8 JSON）自动通过 `metadata:read` (`host.GetMetadataOptions` + `host.NetFetch(UseProxy: true)`) 复用 Neo 全局代理，凭据不离开宿主；若系统环境配置了 `GITHUB_TOKEN` / `GITHUB_KEY`（兼容 `MP_GITHUB_TOKEN` / `GITHUB_API_KEY`），会自动以 `Bearer` 认证查询官方 GitHub API 避免限流（绝不向第三方 `github_proxy` 镜像泄露 Key，遇 401/403 自动回退匿名查询）。
   - CFST 核心二进制自动按需安装与更新（GitHub 不可达时优雅保留现有本地二进制继续运行），下载默认自动继承系统 `GITHUB_PROXY` / `PROXY_HOST` / `HTTPS_PROXY` 环境变量并按 `GitHub 加速 -> 系统代理 -> 直连` 顺序回退（兼容 `http://`、`https://`、`socks5://`、`socks5h://`，全程脱敏不回显明文密码）。
   - 执行 `cfst` 子进程时自动剥离所有代理环境变量，确保测速真实反映本机直连 Cloudflare 路由。
5. **生态扩展**：
   - 定时任务（`speedtest`，支持热更新 Cron）、优选 IP 变动通知（`notify:send`）、工作流节点（`run_speedtest` / `apply_hosts`）、只读 MCP 工具（`get_cfst_status` / `list_cfst_results`）以及原生 `UISchemaPlugin` 声明式 React 界面（`ui.mode: json_schema`，零 iframe、零 `302` 重定向）。

## 权限清单（7 项）

`kv:read` · `kv:write` · `config:read` · `config:write` · `site:read` · `metadata:read` · `notify:send`

## HTTP 代理接口（`/_proxy/*`）

| 路径 | 方法 | 最小角色 | 说明 |
|---|---|---|---|
| `/ping` | `GET` | `user` | 健康检查与一致性校验 (`mp-neo plugin validate --build`) |
| `/status` | `GET` | `admin` | 总览快照（任务进度、CFST 二进制、代理路由、生效 IP、Hosts 同步、候选排行、历史、日志） |
| `/config` | `GET` / `POST` | `admin` | 读取（凭据脱敏）或更新插件配置 |
| `/sites` | `GET` | `admin` | 读取 Neo 站点列表、域名校验、Hosts 同步状态与 CF 探测缓存 |
| `/sites/bindings` | `POST` | `admin` | 快速保存已选站点与额外域名（支持 `apply_now: true`） |
| `/sites/probe` | `POST` | `admin` | 并发探测站点是否使用 Cloudflare CDN |
| `/speedtest/run` | `POST` | `admin` | 启动异步（默认）或同步测速任务 |
| `/speedtest/cancel` | `POST` | `admin` | 取消正在运行的测速或下载任务 |
| `/binary` | `GET` | `admin` | 查看 CFST 二进制状态与代理路由（`?check_latest=1` 检查最新版） |
| `/binary/update` | `POST` | `admin` | 安装 / 重装 / 检查 CFST 核心二进制 |
| `/hosts` | `GET` | `admin` | 查看当前受管 Hosts 区块、预览与 `docker_extra_hosts` |
| `/hosts/apply` | `POST` | `admin` | 将当前或指定优选 IP 写入受管 Hosts |
| `/hosts/clear` | `POST` | `admin` | 仅清理本插件托管区块 |
| `/hosts/restore` | `POST` | `admin` | 从最近备份恢复 Hosts 文件 |
