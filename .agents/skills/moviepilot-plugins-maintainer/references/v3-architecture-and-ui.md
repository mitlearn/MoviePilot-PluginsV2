# MoviePilot V3 Architecture & Frontend Federation Reference

Applies to [prowlarrindexer](../../../plugins.v3/prowlarrindexer/__init__.py), [jackettindexer](../../../plugins.v3/jackettindexer/__init__.py), [traktsync](../../../plugins.v3/traktsync/__init__.py), and [tests/v3](../../../tests/v3/).

- **Official Plugin Reference**: `https://github.com/jxxghp/MoviePilot-Plugins` (core runtime: `https://github.com/jxxghp/MoviePilot`).

## 1. Modular Package Layout

| Module | Prowlarr / Jackett Responsibility | TraktSync Responsibility |
|---|---|---|
| `__init__.py` | Lifecycle (`init_plugin`, `stop_service`, `get_service`, `get_render_mode`, `async_search_torrents`, `search_torrents`, `async_sync_sites_to_db`) | Lifecycle (`init_plugin`, `stop_service`, `get_service`, `get_render_mode`, `get_sidebar_nav`, `get_actions`, `get_command`) |
| `models.py` (+ `schemas.py`) | Concrete Pydantic response/request models for `schemas.Response[T]` (`schemas.py` re-exports from `models.py`) | Constants, `sanitize_text()`, `build_tmdb_url()`, custom list normalizers, Pydantic `schemas.Response[T]` models |
| `client.py` | Async/sync HTTP client (`AsyncRequestUtils` / `RequestUtils`), Prowlarr single-request batched `indexerIds`, Jackett `asyncio.Semaphore(6)` batching | `TraktClient`: `public` no-OAuth client + `device` OAuth Device Flow (`POST /oauth/device/code` & `/token`) + 24h lock-protected refresh |
| `parser.py` / `sync_engine.py` | `parser.py`: `MUSIC_ENABLE` category filtering, `extract_indexer_id`, `sanitize_url`, Jackett `ElementTree` XXE-safe XML parser | `sync_engine.py`: `migrate_history_identity`, `TMDB -> IMDb -> TVDB -> Title+Year` fallback, season-aware custom list + watchlist sync, single-season deletion |
| `search_context.py` | Shared `SearchProviderOwner` `ContextVar` bridge + single-pass Chinese fallback resolver | N/A |
| `api.py` | FastAPI route adapter (`require_superuser` via `verify_token` + `UserOper`) + `schemas.Response[T]` endpoints | `TraktSyncAPI`: 8 `auth: "bear"` + `_ensure_admin_user` routes returning `schemas.Response[T]` |
| `agenttool.py` | `PluginManager` (`app.sdk.plugin`), `get_state()`, async `async_api_search`, virtual clone traversal | N/A |

## 2. Import & Scheduling Rules

- **Allowed V3 SDK modules**: `app.sdk.plugin` (`_PluginBase`, `PluginManager`), `app.sdk.config.settings`, `app.sdk.logging.logger`, `app.sdk.events` (`Event`, `eventmanager`), `app.sdk.network` (`AsyncRequestUtils`, `RequestUtils`, `SitesHelper`), `app.sdk.media` (`MetaInfo`, `TorrentInfo`, `resolve_media_identity`, `normalize_media_source`), `app.sdk.services.MediaServerHelper`, `app.sdk.security.verify_token`, `app.sdk.utilities.StringUtils`, `app.schemas`, `app.schemas.types`, `app.db.oper.*`, `app.chain.*`, `app.agent.tools.base.MoviePilotTool`, `zoneinfo.ZoneInfo`.
- **Forbidden**: `app.core.*`, `from app.plugins import _PluginBase`, `app.sdk._legacy`, `pytz`, `BackgroundScheduler`.
- **Virtual Clone Job IDs**: In `get_service()`, check `clone_id = str(getattr(self, "_plugin_id", "") or "")`. When `clone_id` is non-empty and differs from `self.__class__.__name__`, prefix job IDs with `{clone_id}_` so virtual clones never overwrite each other in APScheduler.

## 3. Shared `SearchProviderOwner` ContextVar Bridge

Both `prowlarrindexer/search_context.py` and `jackettindexer/search_context.py` wrap `app.chain.search.provider.SearchProviderOwner._search_all_sites` and `_iter_torrent_events` to capture `{sites, mediainfo, keyword, area, mtype}` cleanly without modifying return values or triggering a second search.

- **Critical invariant**: State MUST live on `SearchProviderOwner._mp_ext_indexer_search_ctx_registry_v1` (shared dict with `RLock`, single `ContextVar`, `subscribers` set keyed by `(plugin_tag, instance_key)`).
- Never store per-module `_ORIG_*` globals independently: stopping `ProwlarrIndexer` while `JackettIndexer` is still enabled MUST NOT restore `SearchProviderOwner._search_all_sites`. Restore originals only when `reg["subscribers"]` becomes empty.

## 4. `TraktSync` Identity & Auth Boundaries

- **Identity migration**: `migrate_history_identity()` runs idempotently on `init_plugin()`, status, and load—converting `tmdbid` to `media_source`/`media_id`, stripping `"tmdbid"` once migrated, and rewriting `/电影/` or `/电视剧/` TMDB URLs to `/movie/` or `/tv/`.
- **Single-season deletion**: `delete_history(media_source, media_id, season, delete_subscribe=True)` matches exact `(media_source, media_id, season)` in both history and `SubscribeOper.list_by_media_identity()`, never deleting sibling seasons of the same series.
- **Sidebar Nav**: Only `TraktSync` implements `get_sidebar_nav()` (`section: "subscribe"`, `nav_key: "main"`), returning items strictly when `self.get_state() and bool(self._enable_sidebar_nav)` (default `False`).

## 5. Vue 3 Module Federation & CSS Isolation

- Each V3 plugin contains Vite sources (`package.json`, `vite.config.js`, `src/components/*.vue`) AND pre-built unminified ESM assets (`dist/assets/remoteEntry.js`, `__federation_fn_import.js`, `__federation_expose_*.js`, `__federation_expose_*.css`).
- **Exposes contract**:
  - `ProwlarrIndexer` & `JackettIndexer`: `./Config`, `./Page` ONLY (no `./AppPage`).
  - `TraktSync`: `./Config`, `./Page`, `./AppPage`.
- **Axios Envelope Contract**: Host `props.api` may return either a direct `{success, message, data}` body OR an Axios wrapper `{status, data: {success, message, data}}`. Always unwrap `res.data` when `'success' in res.data`!
- **CSS Gate**: Every selector in `dist/assets/*.css` MUST begin with a plugin-scoped prefix (`.mp-prowlarr-cfg`, `.mp-prowlarr-page`, `.mp-jackett-cfg`, `.mp-jackett-page`, `.mp-trakt-cfg`, `.mp-trakt-page`). Top-level `html`, `body`, `:root`, `*`, `.v-`, `.mdi-`, `.rounded`, or `.elevation-*` selectors fail `.github/scripts/check_federation_css.py`.

## 6. Offline Test Suite (`tests/v3/`)

- `tests/v3/conftest.py` installs lightweight `app.sdk.*`, `app.schemas`, `app.db.oper.*`, and `app.chain.*` stubs only if MoviePilot core is not on `PYTHONPATH`.
- All new features or bug fixes in `plugins.v3/` must add corresponding offline tests under `tests/v3/test_*_v3.py`.
