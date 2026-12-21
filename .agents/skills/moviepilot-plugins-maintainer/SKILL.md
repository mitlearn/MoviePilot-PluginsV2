---
name: moviepilot-plugins-maintainer
description: >-
  Architecture, workflow, and boundary specification for maintaining MoviePilot-PluginsV2
  across MoviePilot V2 (`plugins.v2/`), MoviePilot V3 (`plugins.v3/` + Vue 3 Module
  Federation UI), and MoviePilot-Neo-Go (`plugins.neo/` + `registry.json`). Activate
  whenever modifying plugin code, frontend UI, version manifests, offline tests, or
  CI/release workflows in this repository.
---

# MoviePilot-PluginsV2 Maintenance & Architecture Skill

Enforce these architectural boundaries, workflows, and verification gates whenever editing plugins, UI bundles, manifests, tests, or CI definitions in this repository.

## 1. Repository Generations & Hard Scope Boundaries

| Generation | Directory & Index | Target Core | Official Plugin Reference | Included Plugins | Scope Rule |
|---|---|---|---|---|---|
| **V2 Legacy** | `plugins.v2/`<br>`package.v2.json` | `<3.0.0` | `https://github.com/jxxghp/MoviePilot-Plugins` | `ProwlarrIndexer`, `JackettIndexer`, `TraktSync` | Security/bug-fix maintenance only; Python 3.9 typing (`Optional[...]`); never commit `__pycache__/*.pyc`. |
| **V3 Modern** | `plugins.v3/`<br>`package.v3.json` | `>=3.0.0` | `https://github.com/jxxghp/MoviePilot-Plugins` | `ProwlarrIndexer`, `JackettIndexer`, `TraktSync` | Pure `app.sdk.*` imports + Vue 3 Module Federation; `release: true`; V3 major >= `V2 major + 1` (unified `3.x`). |
| **Neo-Go** | `plugins.neo/`<br>`registry.json` | `Neo-Go >= v1.0.0` | `https://github.com/4Nest/moviepilot-neo-go-plugins` | `ProwlarrIndexer`, `JackettIndexer`, `CloudflareSpeedTest` | Standalone Go 1.27 (`api_version: 1`); **do NOT add `TraktSync`** unless explicitly requested. |

- **Strict Upstream Reference Isolation**:
  - Align `plugins.v2/`, `plugins.v3/`, `package.v*.json`, `.github/scripts/*`, and `.github/workflows/release.yml` strictly against **`https://github.com/jxxghp/MoviePilot-Plugins`** (and core `https://github.com/jxxghp/MoviePilot`).
  - Align `plugins.neo/`, `registry.json`, and `.github/workflows/plugin-pack.yml` strictly against **`https://github.com/4Nest/moviepilot-neo-go-plugins`** (and core SDK/CLI `https://github.com/4Nest/moviepilot-neo-go`). Never copy `jxxghp/MoviePilot-Plugins` patterns into `plugins.neo/`, and do not add extra CI steps absent from `4Nest/moviepilot-neo-go-plugins` (`ci.yml` / `publish-plugins.yml`) unless explicitly requested.

## 2. Non-Negotiable Invariants

### Security & Parsing (All Generations)
- **No secret leakage**: Every log, exception, ring buffer, and debug payload MUST run through `sanitize_url()` / `sanitize_text()` (`SanitizeURL` in Go) masking `apikey`, `api_key`, `X-Api-Key`, URL credentials, tokens, and secrets.
- **No plaintext secrets in DOM or frontend JSON**: Never return `settings.API_TOKEN` in `get_page()` or status payloads. Never put raw `apikey=` in `<a href>` DOM links—copy Torznab RSS URLs via authenticated admin endpoints (`GET /rss_url` in Python, `/rss-url` in Go).
- **XXE & size-bounded XML**: Never use `xml.dom.minidom` or `DomUtils`. Jackett parsers must enforce a `10 MiB` cap and reject `<!DOCTYPE` / `<!ENTITY` (Python `ElementTree`) or stream via `io.LimitReader(r, 10<<20)` (Go `encoding/xml`).
- **Deterministic ID extraction**: Strip the explicit domain prefix (`prowlarr_indexer.` / `jackett_indexer.`) and read persisted `indexer_id`—never call `.split(".")[-1]`.
- **Trakt auth & links**: Never restore `urn:ietf:wg:oauth:2.0:oob` or anonymous `/auth` HTML callbacks. Keep dual-mode (`public` 0-slot default + `device` OAuth with dynamic 24h `expires_in` refresh lock). TMDB URLs MUST use `"movie"` / `"tv"` (never `"电影"` / `"电视剧"`).

### MoviePilot V3 Boundaries
- **Imports & scheduling**: Use 100% canonical `app.sdk.*` + stdlib `zoneinfo.ZoneInfo`. Never import `app.core.*`, `from app.plugins import _PluginBase`, `app.sdk._legacy`, `pytz`, or `BackgroundScheduler`.
- **Search bridge (`SearchProviderOwner`)**: Keep virtual domains in「站点管理」WITHOUT a `"search"` key so `SiteSpider.__can_search()` skips silently. Both indexers MUST share the single `SearchProviderOwner._mp_ext_indexer_search_ctx_registry_v1` `ContextVar` registry keyed by `(plugin_tag, instance_key)`—never per-module globals or `_apply_search_patch` double-searching.
- **True async & host linkage**: Use `AsyncRequestUtils` (`Prowlarr`: single batched `/api/v1/search` with repeated `indexerIds`; `Jackett`: `asyncio.Semaphore(6)` bounded `asyncio.gather`). Music category `3000` and music-only indexers MUST dynamically follow `bool(getattr(settings, "MUSIC_ENABLE", False))`—add NO extra music toggle switch.
- **Clones & APIs**: Prefix scheduled job IDs in `get_service()` when `getattr(self, "_plugin_id", "")` is a virtual clone; support `PluginManager.running_plugins` in `agenttool.py`. All `get_api()` routes must declare `schemas.Response[T]` (`from app import schemas`) and admin verification on `"auth": "bear"` routes.
- **UI & Sidebar Nav**: `ProwlarrIndexer` and `JackettIndexer` expose ONLY `./Config` and `./Page` (no `get_sidebar_nav()`, no `./AppPage`). Only `TraktSync` exposes `./AppPage` and registers `get_sidebar_nav()` when `self.get_state() and bool(self._enable_sidebar_nav)` (default `False`). Every CSS rule in `dist/assets/*.css` MUST be prefixed (`.mp-prowlarr-*`, `.mp-jackett-*`, `.mp-trakt-*`).

### MoviePilot-Neo-Go Boundaries
- Connect directly to LAN Prowlarr/Jackett servers via Go `net/http` (do not route LAN calls through `/host/v1/net/fetch`, which blocks private IPs).
- Implement `/ping` in both `plugin.go` and `manifest.yaml` `http_proxy.routes` for `conformance.Run`.
- Integrate indexers into Neo search/RSS via [exporter.go](../../../plugins.neo/prowlarrindexer/exporter.go): read `host.ListSites` (`site:read`) and export `HotOverlayConfig` `neo.sites.json` (`rss_search_url`) + SHA-256 `HotManifest` `manifest.json`.
- For `CloudflareSpeedTest` (`plugins.neo/cloudflarespeedtest/`): never bundle `cfst` binaries and never read Neo's DB/`app.env` directly; use `host.NetFetch(UseProxy: true)` for GitHub Releases API lookups, HTTP/1.1 (`ForceAttemptHTTP2: false`) with system env → optional default-empty plugin download fallback (`download_github_proxy`/`download_proxy_host`) → direct for SHA-256-verified archive downloads (since Neo's `allowedPluginHostEnvKeys` strips proxy env vars from plugin subprocesses and `/host/v1/net/fetch` is UTF-8 JSON only); strip all proxy & GitHub token env vars when running `cfst` so speedtests measure direct routes; and prioritize Docker container-internal `/etc/hosts` (in-place write + readback verification + `Init()` startup reconciliation) while keeping a clear reminder when external host `/etc/hosts` is not mounted.
- Native Declarative UI (`ui.mode: json_schema`, NO `ui:esm`, NO `esm_entry`, NO `iframe_entry`): third-party `community` registries are forced into a sandbox `<iframe>` + `302` signed-asset redirect whenever `hybrid`/`esm` is declared, so all 3 Neo plugins render directly in Neo's native React `DeclarativeRenderer` via `UISchema(ctx)` (7 minimal permissions, zero iframe, zero `302`, 100% desktop/mobile/PWA/webview compatibility, and zero plaintext credentials in `UISchema`).

## 3. Maintenance & Release Workflows

1. **Before editing**: Read the relevant architecture reference:
   - V3 backend, `SearchProviderOwner` bridge, TraktSync engine & Vue Federation UI: [references/v3-architecture-and-ui.md](./references/v3-architecture-and-ui.md)
   - Neo-Go Go SDK, `neo.sites.json` overlay & native Declarative UI: [references/neo-go-architecture.md](./references/neo-go-architecture.md)
   - V2 boundaries, SemVer contracts & CI workflows: [references/v2-compat-and-release-gates.md](./references/v2-compat-and-release-gates.md)
2. **When changing V3 frontend**: Update BOTH `src/components/*.vue` AND the pre-built `dist/assets/` artifacts if Node/Vite is unavailable locally (preserve `unwrapResponse` Axios `res.data` handling and scoped CSS prefixes).
3. **When bumping versions**: Sync class `plugin_version` <-> `package.v*.json` (`"version"` and top key of descending `"history"`), keep `V3 major >= V2 major + 1`, and keep lowercase zip naming (`${plugin_id_lc}_v${version}.zip`) in release workflows.
4. **Mandatory Verification Step**: After every change, run the portable repo verification script and require **0 failures**:
   ```powershell
   powershell -NoProfile -ExecutionPolicy Bypass -File .agents/skills/moviepilot-plugins-maintainer/scripts/verify-repo.ps1
   ```
   When Python / Node / Go are available, additionally run:
   - `python .github/scripts/check_plugin_versions.py package.v2.json package.v3.json`
   - `python .github/scripts/check_federation_css.py`
   - `pytest -q tests/v3`
   - Inside each `plugins.neo/<name>`: `CGO_ENABLED=0 go vet ./...` and `CGO_ENABLED=1 go test -race -count=1 ./...`
