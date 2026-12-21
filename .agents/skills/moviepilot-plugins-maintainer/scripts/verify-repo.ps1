$ErrorActionPreference = 'Stop'
$root = (Resolve-Path (Join-Path $PSScriptRoot '..\..\..\..')).Path
$failures = New-Object System.Collections.Generic.List[string]
$passes = New-Object System.Collections.Generic.List[string]

function Add-Pass([string]$msg) { $passes.Add("PASS: $msg") }
function Add-Fail([string]$msg) { $failures.Add("FAIL: $msg") }

# 1. Git hygiene: zero tracked .pyc
$pyc = git -C $root ls-files '*.pyc'
if ([string]::IsNullOrWhiteSpace(($pyc -join ''))) {
    Add-Pass 'Git has 0 tracked .pyc files'
} else {
    Add-Fail "Git still tracks .pyc files: $($pyc -join ', ')"
}

# 2. Check Skill structure & frontmatter
$skillPath = Join-Path $root '.agents\skills\moviepilot-plugins-maintainer\SKILL.md'
if (-not (Test-Path $skillPath)) {
    Add-Fail 'Missing .agents/skills/moviepilot-plugins-maintainer/SKILL.md'
} else {
    $skillRaw = Get-Content -Raw -Encoding UTF8 $skillPath
    if ($skillRaw -notmatch '(?s)^---\r?\nname:\s*moviepilot-plugins-maintainer\r?\ndescription:.*?---') {
        Add-Fail 'SKILL.md missing valid YAML frontmatter (name/description)'
    } else {
        Add-Pass 'Skill SKILL.md YAML frontmatter valid'
    }
    foreach ($refRel in @(
        'references/v3-architecture-and-ui.md',
        'references/neo-go-architecture.md',
        'references/v2-compat-and-release-gates.md',
        'scripts/verify-repo.ps1'
    )) {
        $refAbs = Join-Path (Split-Path $skillPath) $refRel
        if (-not (Test-Path $refAbs)) {
            Add-Fail "Skill missing referenced file: $refRel"
        }
    }
    Add-Pass 'All skill reference and script files present'
}

# 3. Check package.v2.json, package.v3.json, registry.json & version parity + SemVer major jump
try {
    $pkg2 = Get-Content -Raw -Encoding UTF8 (Join-Path $root 'package.v2.json') | ConvertFrom-Json
    $pkg3 = Get-Content -Raw -Encoding UTF8 (Join-Path $root 'package.v3.json') | ConvertFrom-Json
    $reg  = Get-Content -Raw -Encoding UTF8 (Join-Path $root 'registry.json')  | ConvertFrom-Json
    Add-Pass 'JSON parsing succeeded for package.v2.json, package.v3.json, registry.json'
} catch {
    Add-Fail "JSON parsing failed: $_"
}

function Parse-Semver([string]$v) {
    $clean = ($v.Trim()) -replace '^v', ''
    if ($clean -notmatch '^\d+(\.\d+)*$') { return $null }
    $parts = $clean.Split('.') | ForEach-Object { [int]$_ }
    while ($parts.Count -lt 3) { $parts += 0 }
    return ,$parts
}

function Compare-Semver($a, $b) {
    for ($i = 0; $i -lt 3; $i++) {
        if ($a[$i] -gt $b[$i]) { return 1 }
        if ($a[$i] -lt $b[$i]) { return -1 }
    }
    return 0
}

foreach ($entry in $pkg2.PSObject.Properties) {
    $pidKey = $entry.Name
    $meta = $entry.Value
    $dirName = $pidKey.ToLowerInvariant()
    $initPath = Join-Path $root "plugins.v2\$dirName\__init__.py"
    if (-not (Test-Path $initPath)) {
        Add-Fail "Missing $initPath"
        continue
    }
    $initText = Get-Content -Raw -Encoding UTF8 $initPath
    if ($initText -match 'plugin_version\s*(?::\s*str\s*)?=\s*["'']([^"'']+)["'']') {
        $srcVer = $Matches[1]
        if ($srcVer -ne $meta.version) {
            Add-Fail "V2 $pidKey version mismatch: package=$($meta.version) vs source=$srcVer"
        } else {
            Add-Pass "V2 $pidKey version matches ($srcVer)"
        }
    } else {
        Add-Fail "V2 $pidKey missing plugin_version in __init__.py"
    }
    if ($meta.system_version -ne '<3.0.0') {
        Add-Fail "V2 $pidKey system_version expected '<3.0.0', got '$($meta.system_version)'"
    }
    $histKeys = @($meta.history.PSObject.Properties.Name)
    if ($histKeys.Count -eq 0 -or $histKeys[0] -ne "v$($meta.version)") {
        Add-Fail "V2 $pidKey history[0] '$($histKeys[0])' != v$($meta.version)"
    }
}

foreach ($entry in $pkg3.PSObject.Properties) {
    $pidKey = $entry.Name
    $meta = $entry.Value
    $dirName = $pidKey.ToLowerInvariant()
    $initPath = Join-Path $root "plugins.v3\$dirName\__init__.py"
    if (-not (Test-Path $initPath)) {
        Add-Fail "Missing $initPath"
        continue
    }
    $initText = Get-Content -Raw -Encoding UTF8 $initPath
    if ($initText -match 'plugin_version\s*(?::\s*str\s*)?=\s*["'']([^"'']+)["'']') {
        $srcVer = $Matches[1]
        if ($srcVer -ne $meta.version) {
            Add-Fail "V3 $pidKey version mismatch: package=$($meta.version) vs source=$srcVer"
        } else {
            Add-Pass "V3 $pidKey version matches ($srcVer)"
        }
    } else {
        Add-Fail "V3 $pidKey missing plugin_version in __init__.py"
    }
    if ($meta.release -ne $true) {
        Add-Fail "V3 $pidKey missing release=true"
    }
    if ($meta.system_version -ne '>=3.0.0') {
        Add-Fail "V3 $pidKey system_version expected '>=3.0.0', got '$($meta.system_version)'"
    }
    $v3Sem = Parse-Semver $meta.version
    $v2Meta = $pkg2.PSObject.Properties[$pidKey].Value
    $v2Sem = Parse-Semver $v2Meta.version
    if ($v3Sem[0] -lt ($v2Sem[0] + 1)) {
        Add-Fail "V3 $pidKey major jump check failed: v2=$($v2Meta.version), v3=$($meta.version)"
    } else {
        Add-Pass "V3 $pidKey major jump valid ($($v2Sem[0]).x -> $($v3Sem[0]).x)"
    }
    $histKeys = @($meta.history.PSObject.Properties.Name)
    if ($histKeys.Count -eq 0 -or $histKeys[0] -ne "v$($meta.version)") {
        Add-Fail "V3 $pidKey history[0] != v$($meta.version)"
    } else {
        $descOk = $true
        for ($i = 0; $i -lt $histKeys.Count - 1; $i++) {
            $a = Parse-Semver $histKeys[$i]
            $b = Parse-Semver $histKeys[$i + 1]
            if ((Compare-Semver $a $b) -lt 0) {
                $descOk = $false
                Add-Fail "V3 $pidKey history order invalid: $($histKeys[$i]) before $($histKeys[$i+1])"
            }
        }
        if ($descOk) { Add-Pass "V3 $pidKey history strictly descending ($($histKeys.Count) entries)" }
    }
}

if ($pkg3.TraktSync.description -match '。。' -or $pkg2.TraktSync.description -match '。。') {
    Add-Fail 'TraktSync description still contains double period 。。'
} else {
    Add-Pass 'TraktSync description punctuation clean'
}

# 4. Federation remoteEntry.js & CSS Isolation Gate
$globalSelectorRegex = '^(?:html\b|body\b|:root\b|\*\s*(?:$|[,>+~.#[:])|\.v-|\.mdi-|\.rounded(?:\b|-)|\.elevation-\d+\b)'
foreach ($pluginDir in @('prowlarrindexer', 'jackettindexer', 'traktsync')) {
    $pRoot = Join-Path $root "plugins.v3\$pluginDir"
    $remoteEntry = Join-Path $pRoot 'dist\assets\remoteEntry.js'
    $viteCfg = Join-Path $pRoot 'vite.config.js'
    if (-not (Test-Path $viteCfg)) { Add-Fail "$pluginDir missing vite.config.js" }
    if (-not (Test-Path $remoteEntry)) {
        Add-Fail "$pluginDir missing $remoteEntry"
        continue
    }
    $sharedStyles = Get-ChildItem -Path $pRoot -Recurse -Filter 'styles-*.css' -ErrorAction SilentlyContinue | Where-Object { $_.FullName -match '__federation_shared_vuetify' }
    if ($sharedStyles) {
        Add-Fail "$pluginDir published forbidden shared vuetify styles"
    }
    $reText = Get-Content -Raw -Encoding UTF8 $remoteEntry
    $cssRefs = [regex]::Matches($reText, 'dynamicLoadingCss\s*\(\s*\[([^\]]*)\]')
    $cssChecked = 0
    foreach ($m in $cssRefs) {
        $arr = $m.Groups[1].Value
        $files = [regex]::Matches($arr, '[''"]([^''"]+\.css)[''"]')
        foreach ($fm in $files) {
            $cssRel = $fm.Groups[1].Value
            $cssPath = Join-Path (Split-Path $remoteEntry) $cssRel
            if (-not (Test-Path $cssPath)) {
                Add-Fail "$pluginDir remoteEntry references missing CSS: $cssRel"
            } else {
                $cssChecked++
                $cssRaw = Get-Content -Raw -Encoding UTF8 $cssPath
                $cssClean = [regex]::Replace($cssRaw, '/\*.*?\*/', '', 'Singleline')
                $ruleMatches = [regex]::Matches($cssClean, '(?:^|})\s*([^@{}][^{}]*)\{', 'Multiline')
                foreach ($rm in $ruleMatches) {
                    foreach ($sel in ($rm.Groups[1].Value -split ',')) {
                        $norm = ([regex]::Replace($sel, '\s+', ' ')).Trim()
                        if ($norm -match $globalSelectorRegex) {
                            Add-Fail "$pluginDir/$cssRel forbidden global selector: '$norm'"
                        }
                    }
                }
            }
        }
    }
    $jsRefs = [regex]::Matches($reText, '__federation_import\([''"]\.\/([^''"]+\.js)[''"]\)')
    foreach ($jm in $jsRefs) {
        $jsRel = $jm.Groups[1].Value
        $jsPath = Join-Path (Split-Path $remoteEntry) $jsRel
        if (-not (Test-Path $jsPath)) {
            Add-Fail "$pluginDir remoteEntry references missing JS: $jsRel"
        } else {
            $jsBody = Get-Content -Raw -Encoding UTF8 $jsPath
            if ($jsBody -match '\./__federation_fn_import[^''"]*\.js') {
                $helperPath = Join-Path (Split-Path $remoteEntry) ($Matches[0] -replace '^\./', '')
                if (-not (Test-Path $helperPath)) {
                    Add-Fail "$pluginDir/$jsRel missing helper $($Matches[0])"
                }
            }
        }
    }
    if ($pluginDir -eq 'traktsync') {
        if ($reText -notmatch '[''"]\./AppPage[''"]' -or $reText -notmatch '[''"]\./Config[''"]' -or $reText -notmatch '[''"]\./Page[''"]' -or $reText -notmatch 'export\s*\{') {
            Add-Fail 'traktsync remoteEntry missing ./Config, ./Page, ./AppPage, or ESM exports'
        } else {
            Add-Pass "traktsync Federation bundle exposes ./Config, ./Page, ./AppPage + $cssChecked isolated CSS files"
        }
    } else {
        if ($reText -match '[''"]\./AppPage[''"]' -or $reText -notmatch '[''"]\./Config[''"]' -or $reText -notmatch '[''"]\./Page[''"]' -or $reText -notmatch 'export\s*\{') {
            Add-Fail "$pluginDir remoteEntry should expose ONLY ./Config and ./Page (no ./AppPage)"
        } else {
            Add-Pass "$pluginDir Federation bundle exposes ONLY ./Config and ./Page + $cssChecked isolated CSS files"
        }
    }
}

# 5. V3 & V2 Architecture, SDK & Security Audits
$v3Forbidden = @(
    @{ Name = 'BackgroundScheduler'; Pattern = 'BackgroundScheduler' },
    @{ Name = 'pytz'; Pattern = '\bpytz\b' },
    @{ Name = 'app.core import'; Pattern = 'from\s+app\.core\b|import\s+app\.core\b' },
    @{ Name = 'from app.plugins import _PluginBase'; Pattern = 'from\s+app\.plugins\s+import\s+_PluginBase' },
    @{ Name = 'app.sdk._legacy'; Pattern = 'app\.sdk\._legacy' },
    @{ Name = 'xml.dom.minidom'; Pattern = 'minidom|DomUtils' },
    @{ Name = 'API_TOKEN leak'; Pattern = 'settings\.API_TOKEN' },
    @{ Name = 'legacy oauth oob'; Pattern = 'urn:ietf:wg:oauth:2\.0:oob' },
    @{ Name = 'TMDB 404 Chinese path'; Pattern = 'themoviedb\.org/电影|themoviedb\.org/电视剧' },
    @{ Name = 'brittle split dot -1'; Pattern = '\.split\(\s*["'']\.["'']\s*\)\s*\[-1\]' },
    @{ Name = 'old search patch'; Pattern = '_apply_search_patch' }
)

foreach ($pluginDir in @('prowlarrindexer', 'jackettindexer', 'traktsync')) {
    $pyFiles = Get-ChildItem (Join-Path $root "plugins.v3\$pluginDir\*.py") -File
    $combined = ($pyFiles | ForEach-Object { Get-Content -Raw -Encoding UTF8 $_.FullName }) -join "`n"
    foreach ($rule in $v3Forbidden) {
        $hits = $pyFiles | Where-Object { (Get-Content -Raw -Encoding UTF8 $_.FullName) -match $rule.Pattern }
        if ($hits) {
            Add-Fail "plugins.v3/$pluginDir contains forbidden $($rule.Name) in: $($hits.Name -join ', ')"
        }
    }
    if ($pluginDir -in @('prowlarrindexer', 'jackettindexer')) {
        if ($combined -notmatch 'MUSIC_ENABLE') { Add-Fail "plugins.v3/$pluginDir missing MUSIC_ENABLE linkage" }
        if ($combined -notmatch '_mp_ext_indexer_search_ctx_registry_v1') { Add-Fail "plugins.v3/$pluginDir missing shared SearchProviderOwner registry" }
        if ($combined -match 'def\s+get_sidebar_nav\s*\(') { Add-Fail "plugins.v3/$pluginDir MUST NOT define get_sidebar_nav" }
        if ($combined -notmatch 'AsyncRequestUtils') { Add-Fail "plugins.v3/$pluginDir missing AsyncRequestUtils" }
        Add-Pass "plugins.v3/$pluginDir passed V3 SDK, security, MUSIC_ENABLE, shared SearchProviderOwner & Q24-1B checks"
    } else {
        if ($combined -notmatch 'def\s+get_sidebar_nav\s*\(') { Add-Fail 'plugins.v3/traktsync missing get_sidebar_nav' }
        if ($combined -notmatch 'resolve_media_identity') { Add-Fail 'plugins.v3/traktsync missing resolve_media_identity' }
        if ($combined -notmatch 'oauth/device/code') { Add-Fail 'plugins.v3/traktsync missing Device Flow' }
        if ($combined -notmatch 'verify_public') { Add-Fail 'plugins.v3/traktsync missing public verify endpoint' }
        Add-Pass 'plugins.v3/traktsync passed V3 SDK, security, migration, dual-auth & Q24-1A checks'
    }
    $allWebFiles = Get-ChildItem (Join-Path $root "plugins.v3\$pluginDir") -Recurse -Include *.py,*.vue,*.js | Where-Object { $_.FullName -notmatch 'node_modules' }
    $domLeak = $allWebFiles | Where-Object { (Get-Content -Raw -Encoding UTF8 $_.FullName) -match '<a[^>]+href[^>]*rss|href\s*[:=][^`"\n]*apikey' }
    if ($domLeak) {
        Add-Fail "plugins.v3/$pluginDir possible apikey in <a href>: $($domLeak.Name -join ', ')"
    }
}

foreach ($traktFile in @(
    'plugins.v3/traktsync/dist/assets/__federation_expose_Config.js',
    'plugins.v3/traktsync/dist/assets/__federation_expose_AppPage.js',
    'plugins.v3/traktsync/src/components/Config.vue',
    'plugins.v3/traktsync/src/components/AppPage.vue'
)) {
    $tRaw = Get-Content -Raw -Encoding UTF8 (Join-Path $root $traktFile)
    if ($tRaw -notmatch 'res\.data && typeof res\.data') {
        Add-Fail "$traktFile missing Axios res.data envelope unwrapping"
    }
}
Add-Pass 'TraktSync V3 UI Axios res.data unwrapping verified'

foreach ($pluginDir in @('prowlarrindexer', 'jackettindexer', 'traktsync')) {
    $pyFiles = Get-ChildItem (Join-Path $root "plugins.v2\$pluginDir\*.py") -File
    foreach ($rule in @(
        @{ Name = 'xml.dom.minidom'; Pattern = 'minidom|DomUtils' },
        @{ Name = 'API_TOKEN leak outside hmac'; Pattern = 'settings\.API_TOKEN' },
        @{ Name = 'oob'; Pattern = 'urn:ietf:wg:oauth:2\.0:oob' },
        @{ Name = 'TMDB 404 Chinese path'; Pattern = 'themoviedb\.org/电影|themoviedb\.org/电视剧' },
        @{ Name = 'brittle split dot -1'; Pattern = '\.split\(\s*["'']\.["'']\s*\)\s*\[-1\]' },
        @{ Name = 'private _enabled access'; Pattern = '\._enabled\b' }
    )) {
        $hits = $pyFiles | Where-Object {
            $txt = Get-Content -Raw -Encoding UTF8 $_.FullName
            if ($rule.Name -eq 'private _enabled access' -and $_.Name -ne 'agenttool.py') { return $false }
            if ($rule.Name -eq 'API_TOKEN leak outside hmac') {
                $badLines = (Get-Content -Encoding UTF8 $_.FullName) | Where-Object { $_ -match 'API_TOKEN' -and $_ -notmatch 'hmac\.compare_digest' }
                return [bool]$badLines
            }
            return $txt -match $rule.Pattern
        }
        if ($hits) {
            Add-Fail "plugins.v2/$pluginDir failed V2 rule $($rule.Name) in: $($hits.Name -join ', ')"
        }
    }
    Add-Pass "plugins.v2/$pluginDir passed V2 security & cleanup checks"
}

# 6. Neo-Go checks
if (Test-Path (Join-Path $root 'plugins.neo\traktsync')) {
    Add-Fail 'plugins.neo/traktsync should not exist under current scope boundary'
}
foreach ($neoDir in @('prowlarrindexer', 'jackettindexer')) {
    $nRoot = Join-Path $root "plugins.neo\$neoDir"
    $req = @('manifest.yaml', 'go.mod', 'go.sum', 'main.go', 'plugin.go', 'client.go', 'exporter.go', 'plugin_test.go', 'icon.png')
    $missing = $req | Where-Object { -not (Test-Path (Join-Path $nRoot $_)) }
    if ($missing) {
        Add-Fail "plugins.neo/$neoDir missing: $($missing -join ', ')"
    } else {
        Add-Pass "plugins.neo/$neoDir has all required Go, manifest & declarative UI files"
    }
    $mRaw = Get-Content -Raw -Encoding UTF8 (Join-Path $nRoot 'manifest.yaml')
    if ($mRaw -match 'sidebar_nav') {
        Add-Fail "plugins.neo/$neoDir manifest.yaml contains disallowed sidebar_nav"
    }
    if ($mRaw -notmatch 'mode:\s*json_schema' -or $mRaw -match 'ui:esm' -or $mRaw -match 'iframe_entry:' -or $mRaw -match 'esm_entry:' -or $mRaw -match 'esm_css:' -or $mRaw -match 'mount_protocol:') {
        Add-Fail "plugins.neo/$neoDir manifest.yaml must use native ui.mode: json_schema without ui:esm, esm_entry, esm_css, iframe_entry, or mount_protocol"
    }
    if (Test-Path (Join-Path $nRoot 'ui')) {
        Add-Fail "plugins.neo/$neoDir must not retain legacy ui/ directory (mp-neo plugin pack bundles ui/ into release archives)"
    }
    if ($mRaw -notmatch 'prefix:\s*/ping') {
        Add-Fail "plugins.neo/$neoDir manifest.yaml missing /ping proxy route"
    }
    $expRaw = Get-Content -Raw -Encoding UTF8 (Join-Path $nRoot 'exporter.go')
    if ($expRaw -notmatch 'rss_search_url' -or $expRaw -notmatch 'sha256') {
        Add-Fail "plugins.neo/$neoDir exporter.go missing rss_search_url or sha256 manifest"
    }
    $pRaw = Get-Content -Raw -Encoding UTF8 (Join-Path $nRoot 'plugin.go')
    if ($pRaw -notmatch 'RenderModeJSONSchema' -or $pRaw -notmatch 'SectionKindDryRunTable') {
        Add-Fail "plugins.neo/$neoDir plugin.go missing RenderModeJSONSchema or SectionKindDryRunTable"
    }
}

# 6b. Neo-Go CloudflareSpeedTest checks
$cfRoot = Join-Path $root 'plugins.neo\cloudflarespeedtest'
$cfReq = @('manifest.yaml', 'go.mod', 'go.sum', 'main.go', 'plugin.go', 'handlers.go', 'proxy.go', 'cfst.go', 'hosts.go', 'plugin_test.go', 'icon.png', 'README.md')
$cfMissing = $cfReq | Where-Object { -not (Test-Path (Join-Path $cfRoot $_)) }
if ($cfMissing) {
    Add-Fail "plugins.neo/cloudflarespeedtest missing: $($cfMissing -join ', ')"
} else {
    Add-Pass 'plugins.neo/cloudflarespeedtest has all required Go, manifest, test & declarative UI files'
}
if (Test-Path (Join-Path $cfRoot 'manifest.yaml')) {
    $cfMan = Get-Content -Raw -Encoding UTF8 (Join-Path $cfRoot 'manifest.yaml')
    if ($cfMan -match 'sidebar_nav') {
        Add-Fail 'plugins.neo/cloudflarespeedtest manifest.yaml contains disallowed sidebar_nav'
    }
    if ($cfMan -notmatch 'mode:\s*json_schema' -or $cfMan -match 'ui:esm' -or $cfMan -match 'iframe_entry:' -or $cfMan -match 'esm_entry:' -or $cfMan -match 'esm_css:' -or $cfMan -match 'mount_protocol:') {
        Add-Fail 'plugins.neo/cloudflarespeedtest manifest.yaml must use native ui.mode: json_schema without ui:esm, esm_entry, esm_css, iframe_entry, or mount_protocol'
    }
    if (Test-Path (Join-Path $cfRoot 'ui')) {
        Add-Fail 'plugins.neo/cloudflarespeedtest must not retain legacy ui/ directory (mp-neo plugin pack bundles ui/ into release archives)'
    }
    if ($cfMan -notmatch 'prefix:\s*/ping' -or $cfMan -notmatch 'site:read' -or $cfMan -notmatch 'metadata:read' -or $cfMan -notmatch 'notify:send') {
        Add-Fail 'plugins.neo/cloudflarespeedtest manifest.yaml missing /ping route or required permissions (site:read, metadata:read, notify:send)'
    } else {
        Add-Pass 'plugins.neo/cloudflarespeedtest manifest.yaml routes and permissions valid'
    }
}
if ((Test-Path (Join-Path $cfRoot 'proxy.go')) -and (Test-Path (Join-Path $cfRoot 'cfst.go')) -and (Test-Path (Join-Path $cfRoot 'hosts.go'))) {
    $cfProxy = Get-Content -Raw -Encoding UTF8 (Join-Path $cfRoot 'proxy.go')
    $cfRunner = Get-Content -Raw -Encoding UTF8 (Join-Path $cfRoot 'cfst.go')
    $cfHosts = Get-Content -Raw -Encoding UTF8 (Join-Path $cfRoot 'hosts.go')
    if ($cfProxy -notmatch 'GITHUB_PROXY' -or $cfProxy -notmatch 'PROXY_HOST' -or $cfProxy -notmatch 'NetFetch' -or $cfProxy -notmatch 'SanitizeText') {
        Add-Fail 'plugins.neo/cloudflarespeedtest proxy.go missing Neo proxy inheritance or sanitization'
    } elseif ($cfRunner -notmatch 'SanitizedCommandEnv' -or $cfRunner -notmatch 'sha256') {
        Add-Fail 'plugins.neo/cloudflarespeedtest cfst.go missing proxy-stripped env or sha256 verification'
    } elseif ($cfHosts -notmatch 'MoviePilot-Neo CloudflareSpeedTest START' -or $cfHosts -notmatch 'docker_extra_hosts') {
        Add-Fail 'plugins.neo/cloudflarespeedtest hosts.go missing managed marker block or docker_extra_hosts'
    } else {
        Add-Pass 'plugins.neo/cloudflarespeedtest proxy inheritance, cfst isolation & managed hosts checks passed'
    }
}
if (Test-Path (Join-Path $cfRoot 'plugin.go')) {
    $cfPlug = Get-Content -Raw -Encoding UTF8 (Join-Path $cfRoot 'plugin.go')
    if ($cfPlug -notmatch 'RenderModeJSONSchema' -or $cfPlug -notmatch 'selected_site_ids' -or $cfPlug -notmatch 'extra_domains_text') {
        Add-Fail 'plugins.neo/cloudflarespeedtest plugin.go missing native json_schema UISchema fields'
    } else {
        Add-Pass 'plugins.neo/cloudflarespeedtest native json_schema UISchema verified'
    }
}
$regIds = @($reg.plugins | ForEach-Object { $_.id }) | Sort-Object
if (($regIds -join ',') -ne 'CloudflareSpeedTest,JackettIndexer,ProwlarrIndexer') {
    Add-Fail "registry.json plugins unexpected: $($regIds -join ',')"
} else {
    Add-Pass 'registry.json lists CloudflareSpeedTest, JackettIndexer, ProwlarrIndexer'
}
$packYml = Get-Content -Raw -Encoding UTF8 (Join-Path $root '.github\workflows\plugin-pack.yml')
if ($packYml -notmatch 'plugins\.neo/cloudflarespeedtest' -or $packYml -notmatch 'web/dist/index\.html' -or $packYml -notmatch 'Sync generated registry\.json back to main' -or $packYml -match 'plugin validate') {
    Add-Fail '.github/workflows/plugin-pack.yml failed alignment checks (cloudflarespeedtest, web/dist placeholder, registry sync, no extra plugin validate)'
} else {
    Add-Pass '.github/workflows/plugin-pack.yml aligned with official moviepilot-neo-go-plugins workflow'
}

# 7. GitHub CI assets & release rules
foreach ($wf in @('.github/scripts/check_plugin_versions.py', '.github/scripts/check_federation_css.py', '.github/scripts/select_plugin_release_dir.sh', '.github/workflows/release.yml', '.github/workflows/plugin-pack.yml')) {
    if (Test-Path (Join-Path $root $wf)) {
        Add-Pass "CI asset present: $wf"
    } else {
        Add-Fail "Missing CI asset: $wf"
    }
}
$relYml = Get-Content -Raw -Encoding UTF8 (Join-Path $root '.github\workflows\release.yml')
if ($relYml -notmatch 'plugin_id_lc\}_v\$\{version\}\.zip' -or $relYml -notmatch 'pytest -q tests/v3') {
    Add-Fail '.github/workflows/release.yml missing lowercase zip asset name or pytest gate'
} else {
    Add-Pass '.github/workflows/release.yml lowercase zip naming and pytest gate verified'
}

# 8. Optional native Python CI gates when real Python interpreter is available
$pyCmd = Get-Command python3 -ErrorAction SilentlyContinue
if (-not $pyCmd) { $pyCmd = Get-Command python -ErrorAction SilentlyContinue }
if ($pyCmd -and $pyCmd.Source -notmatch 'WindowsApps') {
    Push-Location $root
    try {
        & $pyCmd.Source '.github/scripts/check_plugin_versions.py' 'package.v2.json' 'package.v3.json'
        if ($LASTEXITCODE -ne 0) { Add-Fail 'Python check_plugin_versions.py failed' } else { Add-Pass 'Python check_plugin_versions.py passed' }
        & $pyCmd.Source '.github/scripts/check_federation_css.py'
        if ($LASTEXITCODE -ne 0) { Add-Fail 'Python check_federation_css.py failed' } else { Add-Pass 'Python check_federation_css.py passed' }
    } finally {
        Pop-Location
    }
}

$passes | ForEach-Object { Write-Output $_ }
if ($failures.Count -gt 0) {
    Write-Output '--- FAILURES ---'
    $failures | ForEach-Object { Write-Output $_ }
    exit 1
}
Write-Output "`nALL CHECKS PASSED: $($passes.Count) passed, 0 failed."
