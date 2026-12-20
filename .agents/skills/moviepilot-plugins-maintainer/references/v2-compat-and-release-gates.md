# V2 Maintenance & CI Release Gates Reference

Applies to [package.v2.json](../../../package.v2.json), [package.v3.json](../../../package.v3.json), [.github/scripts/](../../../.github/scripts/), and [.github/workflows/release.yml](../../../.github/workflows/release.yml).

- **Official Plugin Reference**: `https://github.com/jxxghp/MoviePilot-Plugins` (canonical reference for `plugins.v2/`, `plugins.v3/`, release scripts, and `release.yml`).

## 1. MoviePilot V2 Boundaries (`plugins.v2/`)

- **Versioning**: `package.v2.json` entries declare `"system_version": "<3.0.0"` and `"v3": false`. Keep V2 changes limited to security hardening, bug fixes, and parity for V2 users—do not rewrite V2 into V3 Federation or `app.sdk.*`.
- **Python 3.9 compatibility**: Avoid Python 3.10+ union syntax (`X | Y`); use `Optional[...]`, `List[...]`, `Dict[...]`, `Tuple[...]` in all `plugins.v2/` files (`schemas.py`, `agenttool.py`, `__init__.py`).
- **API Token rule**: Never embed `settings.API_TOKEN` in `get_page()` JSX/HTML schemas or frontend JSON. Backend `"auth": "apikey"` handlers use constant-time `hmac.compare_digest(str(apikey), str(settings.API_TOKEN))`.
- **Clean Git index**: Never track `__pycache__/` or `*.pyc`. Keep `.gitignore` covering `__pycache__/`, `*.py[cod]`, `node_modules/`, `dist/plugins/`, `.venv/`, `*.exe`, `*.test`.

## 2. Version & CSS Release Gates (`.github/scripts/`)

1. **`check_plugin_versions.py`**:
   - Reads `package.json` (if present), `package.v2.json`, and `package.v3.json`.
   - Extracts class literal `plugin_version = "..."` from `plugins*/<id_lc>/__init__.py` via AST and verifies exact equality with `package.*.json`.
   - For all `package.v3.json` entries:
     - Requires non-empty `history` dict sorted in **strictly descending SemVer order** with `history[0]` matching `"v" + version`.
     - Enforces **major version jump**: `v3_major >= legacy_v2_major + 1` (e.g. V2 `1.8.0` / `0.6.0` -> V3 `3.1.0`).
2. **`check_federation_css.py`**:
   - Scans every `plugins*/**/vite.config.*` and `plugins*/**/remoteEntry.js`.
   - Requires every Federation plugin to set `"release": true` in its `package.*.json`.
   - Forbids any `__federation_shared_vuetify/styles-*.css` file.
   - Parses every CSS file referenced by `dynamicLoadingCss([...])` and rejects any rule matching:
     `^(?:html\b|body\b|:root\b|\*\s*(?:$|[,>+~.#[:])|\.v-|\.mdi-|\.rounded(?:\b|-)|\.elevation-\d+\b)`

## 3. Release Workflow (`release.yml`)

- Runs only on `main` pushes touching packages/plugins/CI or `workflow_dispatch`.
- Conditionally runs `npm ci` (or `npm install --no-audit --no-fund` fallback) + `npm run build` for `plugins.v3/*/package.json`.
- Runs `pytest -q tests/v3`, `check_plugin_versions.py`, and `check_federation_css.py` BEFORE creating any GitHub Release.
- Release tags use `${plugin_id}_v${version}`, while attached zip assets MUST use **lowercase** `${plugin_id_lc}_v${version}.zip` (excluding `*/__pycache__/*`, `*.pyc`, `*/node_modules/*`).
