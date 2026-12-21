# MoviePilot-Neo-Go Plugin Architecture Reference

Applies to [plugins.neo/prowlarrindexer](../../../plugins.neo/prowlarrindexer/manifest.yaml), [plugins.neo/jackettindexer](../../../plugins.neo/jackettindexer/manifest.yaml), [plugins.neo/cloudflarespeedtest](../../../plugins.neo/cloudflarespeedtest/manifest.yaml), [registry.json](../../../registry.json), and [plugin-pack.yml](../../../.github/workflows/plugin-pack.yml).

- **Official Plugin Reference**: `https://github.com/4Nest/moviepilot-neo-go-plugins` (canonical reference for Go plugin layout, Hybrid UI packaging, `ci.yml`, and `publish-plugins.yml`).
- **Core SDK & CLI Reference**: `https://github.com/4Nest/moviepilot-neo-go` (`pkg/pluginsdk/`, `cmd/mp-neo`).

## 1. Scope & Host Permission Boundaries

- **Included plugins**: `ProwlarrIndexer`, `JackettIndexer`, and `CloudflareSpeedTest` (`v1.0.0`, `api_version: 1`, `runtime: binary`, Go `1.27`).
- **`TraktSync` excluded**: Do not port `TraktSync` to `plugins.neo/` unless explicitly authorized (Trakt free-tier limits active OAuth apps to 1).
- **Declared permissions** (`manifest.yaml`, 7 minimal grants — no high-risk `ui:esm`):
  - Indexers (`ProwlarrIndexer` / `JackettIndexer`): `kv:read`, `kv:write`, `config:read`, `config:write`, `site:read`, `media:recognize`, `metadata:read`.
  - `CloudflareSpeedTest`: `kv:read`, `kv:write`, `config:read`, `config:write`, `site:read`, `metadata:read`, `notify:send`.
- **No `sidebar_nav`; native `ui.mode: json_schema` (`DeclarativeRenderer`)**: Because Neo-Go forces any third-party `community` plugin with `hybrid`/`esm` into an opaque-origin sandbox `<iframe>` backed by an HTTP `302` `/api/v1/plugin/assets-signed/...` redirect, all 3 Neo plugins use `ui.mode: json_schema` (omitting `esm_entry`, `esm_css`, `iframe_entry`, `mount_protocol`, and `ui:esm`) so Neo renders their full `UISchema(ctx)` directly using native React components (`DeclarativeRenderer.tsx`) with zero iframe, zero `302` redirect, and full desktop/mobile/PWA/webview compatibility.

## 2. Network & Hot-Overlay (`neo.sites.json`) Bridge

1. **Direct LAN requests**: Neo-Go's `/host/v1/net/fetch` blocks RFC1918/localhost/private CIDRs (`validateExternalFetchURL`). Always connect to local Prowlarr/Jackett instances directly via Go `net/http.Client` inside the plugin process.
2. **Jackett XML streaming**: [torznab.go](../../../plugins.neo/jackettindexer/torznab.go) enforces `io.LimitReader(r, 10<<20)` (10 MiB cap) via stdlib `encoding/xml` streaming decoder and bounds concurrent searches with a 6-slot channel semaphore.
3. **Host `site:read` & `neo.sites.json` exporter** ([exporter.go](../../../plugins.neo/prowlarrindexer/exporter.go)):
   - Calls `host.ListSites(ctx)` to mark which virtual domains (`prowlarr_indexer.<id>` / `jackett_indexer.<id>`) are registered in Neo「站点管理」.
   - Generates `HotOverlayConfig` (`neo.sites.json`, mapping each indexer into `supplements` with `rss_search_url` + `public: true` + `language: "en"`) AND `HotManifest` (`manifest.json` with lowercase SHA-256 hex digest of `neo.sites.json` bytes) for `<CONFIG_DIR>/sites/` hot reload.
4. **`CloudflareSpeedTest` Proxy Handling, Docker-Internal Hosts & CFST Management** ([proxy.go](../../../plugins.neo/cloudflarespeedtest/proxy.go), [cfst.go](../../../plugins.neo/cloudflarespeedtest/cfst.go), [hosts.go](../../../plugins.neo/cloudflarespeedtest/hosts.go)):
   - **Neo Subprocess Env Isolation & Optional Download Fallback**: Never bundle `cfst` binaries inside the plugin `.tar.gz` and never read Neo's DB/`app.env` directly. Because Neo-Go's `allowedPluginHostEnvKeys` strips `GITHUB_PROXY`/`PROXY_HOST`/`HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`/`GITHUB_TOKEN` from plugin subprocesses and `/host/v1/net/fetch` returns UTF-8 JSON strings (cannot carry binary `.tar.gz`), GitHub Releases API checks use `host.NetFetch(UseProxy: true)` (with optional system `GITHUB_TOKEN`/`GITHUB_KEY`, auto-fallback to anonymous on `401`/`403`, never sent to mirrors), while binary archive downloads use HTTP/1.1 (`ForceAttemptHTTP2: false`, non-nil `TLSNextProto` to avoid `http2: timeout awaiting response headers`) preferring system env → optional default-empty plugin fallback (`download_github_proxy` / `download_proxy_host`) → direct, plus auto-detecting local `dataDir`/`dataDir/bin`/`PATH` `cfst`.
   - **Direct Speedtest Isolation**: Strips all proxy & GitHub token env vars (`HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `GITHUB_TOKEN`, etc.) before running `exec.CommandContext(ctx, cfst, ...)` (`-p 0`, separate IPv4 & IPv6 passes in `dual` mode, strict flag allowlist).
   - **Site Selector & Docker-Internal `/etc/hosts` Priority**: Reads Neo sites via `host.ListSites(ctx)` (`SiteSummary{ID, Name, Domain, Enabled, Public, RSS}`), supports optional Cloudflare header probing (`POST /sites/probe`), excludes IP literals & virtual indexer domains, writes an isolated `# >>> MoviePilot-Neo CloudflareSpeedTest START/END >>>` block prioritizing Docker-internal `/etc/hosts` via direct in-place `O_WRONLY`+`Truncate(0)`+`Seek(0,0)`+`Write`+`Sync` + readback verification + `Init()` startup reconciliation (`reconcileDockerHostsOnce`), while detecting `/proc/self/mountinfo` to surface a clear non-blocking reminder when external host `/etc/hosts` is not bind-mounted alongside read-only copy/Docker `extra_hosts` guidance.

## 3. Runtime Interfaces, MCP, Workflow & Proxy Routes

All three Neo-Go plugins satisfy:
`pluginsdk.Plugin`, `pluginsdk.UISchemaPlugin`, `pluginsdk.CronPlugin`, `pluginsdk.RuntimeStatusPlugin`, and `pluginsdk.HTTPProxyPlugin`.

- **Required `/ping` route**: Both `plugin.go`/`handlers.go` `HandleAction`/`ServeProxyHTTP` AND `manifest.yaml` `http_proxy.routes` MUST include `/ping` (`min_role: user`) for manual `mp-neo plugin validate` (`conformance.Run`) compatibility (note: CI workflow aligns with `4Nest/moviepilot-neo-go-plugins` and does not run `plugin validate --build`).
- **Admin UI routes**: `/status`, `/config`, `/test`, `/sync`, `/rss-url`, `/export-overlay`, `/trial-search` (`min_role: admin`). Never expose raw `apikey` values inside `/status` row items; return copyable RSS URLs only on explicit `/rss-url` / `/export-overlay` calls, and sanitize ring-buffer logs via `SanitizeURL()`.
- **Ecosystem hooks**:
  - `exports`: `search_torrents`, `list_indexers`, `export_neo_sites`
  - `mcp_tools` (`read_only: true`): `search_torrents`, `list_indexers`
  - `workflow_actions`: `search`, `poll_rss`
  - `/trial-search` enriches returned torrent titles using `host.RecognizeMedia` (NeoLex v2).

## 4. Native Declarative UI (`json_schema`) & CI Build

- **Declarative UI contract (`DeclarativeRenderer.tsx` + `pkg/pluginsdk/ui_schema.go`)**:
  - All `SectionKindForm` sections share one `formValues` object loaded from `GET /config` and posted back to `POST /config`.
  - Because `pluginsdk.UIActionButton.Payload` has `json:"payload,omitempty"` and `DeclarativeRenderer.tsx` posts `btn.payload ?? formValues`, non-form POST buttons MUST set a non-empty `Payload` (e.g. `map[string]any{"source": "saved"}` / `map[string]any{"trigger": "ui"}`), reserving `Payload: nil` exclusively for form-submitting actions (`run_trial_search`, `test_form_connection` with `RefreshAfter: false`), and do NOT keep legacy `plugins.neo/*/ui/` directories (unconditionally packed by `mp-neo plugin pack`).
  - `CloudflareSpeedTest`: 3 tabs (`overview`, `sites`, `config`), 4 KPIs, context-aware `HeaderActions`, top-candidate quick-apply `action_bar`, IPv4/IPv6/diagnostics/history/logs `data_table`s, `selected_site_ids` `multiselect` + `extra_domains_text` `textarea` (`extra_domains_text` takes precedence over stale `extra_domains` in `POST /config`), Docker-internal `/etc/hosts` + unmounted external reminder `alert`s, and optional masked `download_github_proxy`/`download_proxy_host` fallback fields.
  - `ProwlarrIndexer` & `JackettIndexer`: 4 tabs (`bridge`, `sandbox`, `export`, `config`), 4 KPIs, 4 `HeaderActions`, NeoLex v2 trial search (`trial_keyword`/`trial_mtype`/`trial_indexer` -> `OpensDryRunView: true` -> `SectionKindDryRunTable` with flattened `media_tag`), sanitized `apikey=***` Torznab preview table (never exposing plaintext `api_key` in `UISchema`/`/status`/`GET /config`), and config form with live `/test` action bar.
- **CI `plugin-pack.yml`** (aligned with official `4Nest/moviepilot-neo-go-plugins` `ci.yml` + `publish-plugins.yml`): Checkouts `4Nest/moviepilot-neo-go` into `_core`, runs `CGO_ENABLED=0 go vet ./...` and `CGO_ENABLED=1 go test -race -count=1 ./...` on every push/PR; on `workflow_dispatch` or tag push, creates `_core/web/dist/index.html` + `assets/ci-placeholder.js`, builds `/tmp/mp-neo`, runs `/tmp/mp-neo plugin pack [flags] <dir>` (no extra `validate --build` or custom Python assertions), uploads Release assets, and syncs generated `registry.json` (with 64-char `sha256` digests) back to `main` (`[skip ci]`).
