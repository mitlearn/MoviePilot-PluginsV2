# MoviePilot-Neo-Go Plugin Architecture Reference

Applies to [plugins.neo/prowlarrindexer](../../../plugins.neo/prowlarrindexer/manifest.yaml), [plugins.neo/jackettindexer](../../../plugins.neo/jackettindexer/manifest.yaml), [registry.json](../../../registry.json), and [plugin-pack.yml](../../../.github/workflows/plugin-pack.yml).

## 1. Scope & Host Permission Boundaries

- **Included plugins**: `ProwlarrIndexer` and `JackettIndexer` (`v1.0.0`, `api_version: 1`, `runtime: binary`, Go `1.27`).
- **`TraktSync` excluded**: Do not port `TraktSync` to `plugins.neo/` unless explicitly authorized (Trakt free-tier limits active OAuth apps to 1).
- **Declared permissions** (`manifest.yaml`):
  `kv:read`, `kv:write`, `config:read`, `config:write`, `site:read`, `media:recognize`, `metadata:read`, `ui:esm`.
- **No `sidebar_nav`, no `iframe_entry` in YAML**: Matches UI spec (`UISpec` structs in Neo-Go `pkg/pluginsdk/manifest.go` accept `mode`, `esm_entry`, `esm_css`, `mount_protocol`). Keep `ui/index.html` alongside `ui/dist/index.mjs` without declaring unknown YAML keys.

## 2. Network & Hot-Overlay (`neo.sites.json`) Bridge

1. **Direct LAN requests**: Neo-Go's `/host/v1/net/fetch` blocks RFC1918/localhost/private CIDRs (`validateExternalFetchURL`). Always connect to local Prowlarr/Jackett instances directly via Go `net/http.Client` inside the plugin process.
2. **Jackett XML streaming**: [torznab.go](../../../plugins.neo/jackettindexer/torznab.go) enforces `io.LimitReader(r, 10<<20)` (10 MiB cap) via stdlib `encoding/xml` streaming decoder and bounds concurrent searches with a 6-slot channel semaphore.
3. **Host `site:read` & `neo.sites.json` exporter** ([exporter.go](../../../plugins.neo/prowlarrindexer/exporter.go)):
   - Calls `host.ListSites(ctx)` to mark which virtual domains (`prowlarr_indexer.<id>` / `jackett_indexer.<id>`) are registered in Neo「站点管理」.
   - Generates `HotOverlayConfig` (`neo.sites.json`, mapping each indexer into `supplements` with `rss_search_url` + `public: true` + `language: "en"`) AND `HotManifest` (`manifest.json` with lowercase SHA-256 hex digest of `neo.sites.json` bytes) for `<CONFIG_DIR>/sites/` hot reload.

## 3. Runtime Interfaces, MCP, Workflow & Proxy Routes

Both plugins satisfy:
`pluginsdk.Plugin`, `pluginsdk.UISchemaPlugin`, `pluginsdk.CronPlugin`, `pluginsdk.RuntimeStatusPlugin`, and `pluginsdk.HTTPProxyPlugin`.

- **Required `/ping` route**: Both `plugin.go` `HandleAction`/`ServeProxyHTTP` AND `manifest.yaml` `http_proxy.routes` MUST include `/ping` (`min_role: user`) so `mp-neo plugin validate --build` (`conformance.Run`) succeeds.
- **Admin UI routes**: `/status`, `/config`, `/test`, `/sync`, `/rss-url`, `/export-overlay`, `/trial-search` (`min_role: admin`). Never expose raw `apikey` values inside `/status` row items; return copyable RSS URLs only on explicit `/rss-url` / `/export-overlay` calls, and sanitize ring-buffer logs via `SanitizeURL()`.
- **Ecosystem hooks**:
  - `exports`: `search_torrents`, `list_indexers`, `export_neo_sites`
  - `mcp_tools` (`read_only: true`): `search_torrents`, `list_indexers`
  - `workflow_actions`: `search`, `poll_rss`
  - `/trial-search` enriches returned torrent titles using `host.RecognizeMedia` (NeoLex v2).

## 4. Quiet Workbench Hybrid UI & CI Build

- **Theme tokens** (`DESIGN.md`): Matte charcoal `#121418` canvas, `#181A20` surface, `#14161B` borderless recessed wells, `#6C5AE0` / `#A78BFA` Iris Violet accents, `#34D399` online dot, monospace logs & `tabular-nums`.
- **Dual UI deliverables**:
  - Vite + Vue 3 SFC source (`ui/package.json`, `ui/vite.config.ts`, `ui/src/App.vue`, `bridge.ts`, `main-shadow.ts`, `main-iframe.ts`). Keep `:disabled="bridge.mode === 'shadow'"` on `<Teleport>` modals.
  - Zero-dependency Shadow DOM ESM `ui/dist/index.mjs` (`export function mount(container, ctx)`) + `ui/dist/style.css` + self-contained Community sandbox `ui/index.html` (`mp-plugin-bridge` `postMessage` + `ResizeObserver`), escaping all dynamic HTML with `escHtml()`.
- **CI `plugin-pack.yml`**: Clones `4Nest/moviepilot-neo-go`, builds `/tmp/mp-neo`, temporarily adds `go mod edit -replace github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk=/tmp/mp-neo-src/pkg/pluginsdk` (reverted by `EXIT` trap), runs `go vet ./...`, `go test -v ./...`, `/tmp/mp-neo plugin validate --build`, and `/tmp/mp-neo plugin pack` into `registry.json`.
