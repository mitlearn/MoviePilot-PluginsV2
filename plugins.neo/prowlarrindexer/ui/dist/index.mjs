// MoviePilot Neo — ProwlarrIndexer Shadow DOM ESM Bundle (zero runtime dependencies)
const DEFAULT_PLUGIN_ID = 'ProwlarrIndexer'
const DEFAULT_PLUGIN_TITLE = 'Prowlarr 索引器'
const DEFAULT_HOST_PLACEHOLDER = 'http://192.168.1.10:9696'
const DEFAULT_API_KEY_HELP = '在 Prowlarr Settings → General → Security 查看'
const DEFAULT_EXCHANGE_NAME = 'Prowlarr'

function escHtml(val) {
  return String(val ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

function safeHttpUrl(raw) {
  const s = String(raw || '').trim()
  return s.startsWith('http://') || s.startsWith('https://') ? s : ''
}

function categoryLabel(cat) {
  if (cat === 'movie') return '电影'
  if (cat === 'tv') return '剧集'
  if (cat === 'music') return '音乐'
  return String(cat || '')
}

function formatSize(bytes) {
  const n = Number(bytes || 0)
  if (!Number.isFinite(n) || n <= 0) return '0 MB'
  if (n >= 1024 ** 3) return `${(n / 1024 ** 3).toFixed(2)} GB`
  return `${(n / 1024 ** 2).toFixed(1)} MB`
}

async function copyText(text) {
  try {
    if (navigator?.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // Fallback below
  }
  try {
    const el = document.createElement('textarea')
    el.value = text
    el.setAttribute('readonly', '')
    el.style.position = 'fixed'
    el.style.opacity = '0'
    document.body.appendChild(el)
    el.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(el)
    return ok
  } catch {
    return false
  }
}

function downloadTextFile(filename, content) {
  const blob = new Blob([content], { type: 'application/json;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  a.style.display = 'none'
  document.body.appendChild(a)
  try {
    a.click()
  } finally {
    document.body.removeChild(a)
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
}

function createShadowBridge(ctx) {
  let theme = (ctx?.getTheme?.() ?? ctx?.theme) === 'light' ? 'light' : 'dark'
  const cleanSub = p => (String(p || '').startsWith('/') ? p : `/${p}`)

  return {
    pluginId: ctx?.pluginId || DEFAULT_PLUGIN_ID,
    getTheme: () => theme,
    onThemeChange: cb => {
      if (!ctx?.onThemeChange) return () => {}
      return ctx.onThemeChange(next => {
        theme = next === 'light' ? 'light' : 'dark'
        cb(theme)
      })
    },
    async fetchJSON(subPath, init) {
      const headers = {}
      let body
      if (init && init.body !== undefined) {
        headers['Content-Type'] = 'application/json'
        body = JSON.stringify(init.body)
      }
      const res = await ctx.fetch(cleanSub(subPath), {
        method: init?.method || 'GET',
        headers,
        body,
      })
      const text = await res.text().catch(() => '')
      let payload = {}
      if (text) {
        try {
          payload = JSON.parse(text)
        } catch {
          payload = { raw: text }
        }
      }
      if (!res.ok) {
        throw new Error(payload?.message || payload?.detail || `HTTP ${res.status}`)
      }
      return payload
    },
    toast(kind, msg) {
      const fn = ctx?.toast?.[kind] || ctx?.toast?.info
      if (typeof fn === 'function') fn(msg)
    },
  }
}

function renderWorkbench(container, bridge) {
  const ac = new AbortController()
  const { signal } = ac

  const state = {
    theme: bridge.getTheme(),
    activeTab: 'bridge',
    loadingStatus: false,
    syncing: false,
    exporting: false,
    testing: false,
    saving: false,
    searching: false,
    statusData: {
      plugin_id: bridge.pluginId || DEFAULT_PLUGIN_ID,
      plugin_name: DEFAULT_PLUGIN_TITLE,
      version: '1.0.0',
      enabled: false,
      configured: false,
      host: '',
      has_api_key: false,
      online: null,
      latency_ms: null,
      last_update: '',
      music_enabled: false,
      total_indexers: 0,
      private_count: 0,
      semiprivate_count: 0,
      synced_sites: 0,
      indexers: [],
      logs: [],
    },
    filterQuery: '',
    filterPrivacy: 'all',
    filterCategory: 'all',
    trialKeyword: '',
    trialMtype: '',
    trialIndexer: '',
    trialSearched: false,
    trialError: '',
    trialMeta: {},
    trialItems: [],
    form: {
      enabled: false,
      music_enabled: false,
      host: '',
      api_key: '',
      cron: '0 */12 * * *',
      proxy: false,
    },
    hasSavedKey: false,
    maskedKeyHint: '',
    testFeedback: null,
    exportModalOpen: false,
    exportData: null,
    rssModalOpen: false,
    rssModalInfo: null,
  }

  container.innerHTML = `
    <div class="neo-wb" data-theme="${escHtml(state.theme)}">
      <header class="neo-topbar">
        <div class="neo-title-wrap">
          <div class="neo-title-row">
            <h2 class="neo-title">${escHtml(DEFAULT_PLUGIN_TITLE)}</h2>
            <span class="neo-pill neo-mono">api_version: 1 · hybrid</span>
            <span class="neo-pill neo-pill-warn" data-el="status-pill">
              <span class="neo-dot"></span>
              <span data-el="status-pill-text">业务已停用</span>
            </span>
          </div>
          <p class="neo-sub" data-el="sub-line">服务地址：<span class="neo-mono">未配置</span></p>
        </div>
        <div class="neo-actions">
          <button type="button" class="neo-btn" data-el="btn-sync">同步索引器</button>
          <button type="button" class="neo-btn neo-btn-primary" data-el="btn-export">导出 neo.sites.json / RSS</button>
        </div>
      </header>

      <section class="neo-kpi-grid" data-el="kpi-grid"></section>

      <nav class="neo-tab-groove" aria-label="${escHtml(DEFAULT_EXCHANGE_NAME)} 工作台页签">
        <button type="button" class="neo-tab-btn is-active" data-tab="bridge">
          <span>索引器与 RSS 桥</span>
          <span class="neo-tab-count" data-el="tab-bridge-count">0</span>
        </button>
        <button type="button" class="neo-tab-btn" data-tab="sandbox">
          <span>实时试搜沙盒 (NeoLex v2)</span>
        </button>
        <button type="button" class="neo-tab-btn" data-tab="config">
          <span>基础配置</span>
        </button>
      </nav>

      <section class="neo-split" data-panel="bridge">
        <div class="neo-surface">
          <div class="neo-sec-head">
            <div>
              <h3 class="neo-sec-title">Torznab 索引器列表</h3>
              <p class="neo-sec-desc">仅保留 private / semiPrivate，自动过滤 public 与纯 XXX (6000)</p>
            </div>
            <button type="button" class="neo-btn neo-btn-sm" data-el="btn-refresh-idx">刷新</button>
          </div>
          <div class="neo-filter-row">
            <input type="text" class="neo-input neo-grow" data-el="filter-query" placeholder="筛选名称、虚拟域名或 ID..." />
            <select class="neo-select" data-el="filter-privacy">
              <option value="all">全部隐私</option>
              <option value="private">私有 (Private)</option>
              <option value="semiprivate">半私有 (SemiPrivate)</option>
            </select>
            <select class="neo-select" data-el="filter-category">
              <option value="all">全部分类</option>
              <option value="movie">电影 (2000)</option>
              <option value="tv">剧集 (5000)</option>
            </select>
          </div>
          <div class="neo-well" data-el="indexer-well"></div>
        </div>

        <div class="neo-surface">
          <div class="neo-sec-head">
            <div>
              <h3 class="neo-sec-title neo-mono" data-el="log-title">实时日志 · plugin:${escHtml(DEFAULT_PLUGIN_ID)}</h3>
              <p class="neo-sec-desc">环形缓冲最近 80 条 · 凭据已强制脱敏</p>
            </div>
            <button type="button" class="neo-btn neo-btn-sm" data-el="btn-refresh-log">刷新日志</button>
          </div>
          <div class="neo-log-well" data-el="log-well"></div>
        </div>
      </section>

      <section class="neo-surface" data-panel="sandbox" style="display:none">
        <div class="neo-sec-head">
          <div>
            <h3 class="neo-sec-title">实时试搜沙盒 (NeoLex v2 识别增强)</h3>
            <p class="neo-sec-desc">支持英文关键词、IMDb ID (tt...) 或中文影片名自动提取英文标题</p>
          </div>
        </div>
        <div class="neo-filter-row">
          <input type="text" class="neo-input neo-grow" data-el="trial-keyword" placeholder="输入关键词或 IMDb ID (如 The Matrix / tt0133093 / 星际穿越)" />
          <select class="neo-select" data-el="trial-mtype">
            <option value="">全部类型</option>
            <option value="movie">电影</option>
            <option value="tv">剧集</option>
          </select>
          <select class="neo-select" data-el="trial-indexer">
            <option value="">全部索引器</option>
          </select>
          <button type="button" class="neo-btn neo-btn-primary" data-el="btn-trial-search" disabled>实时试搜</button>
        </div>
        <div data-el="trial-notices"></div>
        <div data-el="trial-results"></div>
      </section>

      <section class="neo-surface" data-panel="config" style="display:none">
        <div class="neo-sec-head">
          <div>
            <h3 class="neo-sec-title">${escHtml(DEFAULT_EXCHANGE_NAME)} 服务与过滤配置</h3>
            <p class="neo-sec-desc">插件直连局域网 ${escHtml(DEFAULT_EXCHANGE_NAME)} 实例，API Key 仅用于服务端鉴权且永不写入日志</p>
          </div>
        </div>
        <div class="neo-form-grid">
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">启用插件</div>
              <div class="neo-help">开启定时同步、MCP 工具与工作流节点</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-enabled" />
          </label>
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">启用音乐分类 (3000–3999)</div>
              <div class="neo-help">默认关闭；开启后保留纯音乐站点与 3000 分类</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-music" />
          </label>
          <div class="neo-field-group">
            <label class="neo-label">服务器地址</label>
            <input type="text" class="neo-input neo-mono" data-el="cfg-host" placeholder="${escHtml(DEFAULT_HOST_PLACEHOLDER)}" />
            <span class="neo-help">须以 http:// 或 https:// 开头</span>
          </div>
          <div class="neo-field-group">
            <label class="neo-label">API 密钥</label>
            <input type="text" class="neo-input neo-mono neo-privacy" data-el="cfg-apikey" placeholder="输入 ${escHtml(DEFAULT_EXCHANGE_NAME)} API Key" />
            <span class="neo-help">${escHtml(DEFAULT_API_KEY_HELP)}</span>
          </div>
          <div class="neo-field-group">
            <label class="neo-label">定时同步周期 (5 段 Cron)</label>
            <input type="text" class="neo-input neo-mono" data-el="cfg-cron" placeholder="0 */12 * * *" value="0 */12 * * *" />
          </div>
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">使用环境代理</div>
              <div class="neo-help">默认直连局域网，勾选后读取环境变量 HTTP_PROXY</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-proxy" />
          </label>
        </div>
        <div data-el="test-feedback"></div>
        <div class="neo-actions">
          <button type="button" class="neo-btn" data-el="btn-test">测试连接</button>
          <button type="button" class="neo-btn neo-btn-tonal" data-el="btn-save">保存配置</button>
          <button type="button" class="neo-btn neo-btn-primary" data-el="btn-save-sync">保存并立即同步</button>
        </div>
      </section>

      <div data-el="modal-host"></div>
    </div>
  `

  const root = container.querySelector('.neo-wb')
  const q = sel => root.querySelector(`[data-el="${sel}"]`)

  const statusPillEl = q('status-pill')
  const statusPillTextEl = q('status-pill-text')
  const subLineEl = q('sub-line')
  const btnSync = q('btn-sync')
  const btnExport = q('btn-export')
  const kpiGridEl = q('kpi-grid')
  const tabBridgeCountEl = q('tab-bridge-count')
  const btnRefreshIdx = q('btn-refresh-idx')
  const btnRefreshLog = q('btn-refresh-log')
  const filterQueryEl = q('filter-query')
  const filterPrivacyEl = q('filter-privacy')
  const filterCategoryEl = q('filter-category')
  const indexerWellEl = q('indexer-well')
  const logTitleEl = q('log-title')
  const logWellEl = q('log-well')

  const trialKeywordEl = q('trial-keyword')
  const trialMtypeEl = q('trial-mtype')
  const trialIndexerEl = q('trial-indexer')
  const btnTrialSearch = q('btn-trial-search')
  const trialNoticesEl = q('trial-notices')
  const trialResultsEl = q('trial-results')

  const cfgEnabledEl = q('cfg-enabled')
  const cfgMusicEl = q('cfg-music')
  const cfgHostEl = q('cfg-host')
  const cfgApiKeyEl = q('cfg-apikey')
  const cfgCronEl = q('cfg-cron')
  const cfgProxyEl = q('cfg-proxy')
  const testFeedbackEl = q('test-feedback')
  const btnTest = q('btn-test')
  const btnSave = q('btn-save')
  const btnSaveSync = q('btn-save-sync')
  const modalHostEl = q('modal-host')

  const tabBtns = Array.from(root.querySelectorAll('.neo-tab-btn'))
  const panels = {
    bridge: root.querySelector('[data-panel="bridge"]'),
    sandbox: root.querySelector('[data-panel="sandbox"]'),
    config: root.querySelector('[data-panel="config"]'),
  }

  function filteredIndexers() {
    const kw = state.filterQuery.trim().toLowerCase()
    return (state.statusData.indexers || []).filter(item => {
      if (kw) {
        const hay = `${item.name || ''} ${item.domain || ''} ${item.indexer_id || ''}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      if (state.filterPrivacy !== 'all' && String(item.privacy || '').toLowerCase() !== state.filterPrivacy) {
        return false
      }
      if (state.filterCategory !== 'all' && !(item.categories || []).includes(state.filterCategory)) {
        return false
      }
      return true
    })
  }

  function renderHeaderAndKPI() {
    const s = state.statusData
    let pillCls = 'neo-pill neo-pill-ok'
    let pillTxt = '进程运行中'
    if (!s.enabled) {
      pillCls = 'neo-pill neo-pill-warn'
      pillTxt = '业务已停用'
    } else if (s.online === false) {
      pillCls = 'neo-pill neo-pill-err'
      pillTxt = '连接异常'
    }
    statusPillEl.className = pillCls
    statusPillTextEl.textContent = pillTxt

    const hostTxt = escHtml(s.host || '未配置')
    const syncPart = s.last_update ? ` · 上次同步 ${escHtml(s.last_update)}` : ''
    subLineEl.innerHTML = `服务地址：<span class="neo-mono">${hostTxt}</span>${syncPart}`

    btnSync.disabled = state.syncing || state.loadingStatus
    btnSync.textContent = state.syncing ? '同步中...' : '同步索引器'
    btnExport.disabled = state.exporting
    btnExport.textContent = state.exporting ? '生成中...' : '导出 neo.sites.json / RSS'
    btnRefreshIdx.disabled = state.loadingStatus

    const total = Number(s.total_indexers ?? 0)
    const priv = Number(s.private_count ?? 0)
    const semi = Number(s.semiprivate_count ?? 0)
    const synced = Number(s.synced_sites ?? 0)
    tabBridgeCountEl.textContent = String(total)
    logTitleEl.textContent = `实时日志 · plugin:${s.plugin_id || DEFAULT_PLUGIN_ID}`

    kpiGridEl.innerHTML = `
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>可用索引器</span>
          <span class="neo-pill neo-pill-ok"><span class="neo-dot"></span></span>
        </div>
        <div class="neo-kpi-val">${escHtml(total)}</div>
        <div class="neo-kpi-hint neo-tabular">${escHtml(priv)} 私有 / ${escHtml(semi)} 半私有 · ${escHtml(synced)} 已接入 Neo</div>
      </div>
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>MCP 工具暴露</span>
          <span class="neo-pill neo-pill-accent">read_only</span>
        </div>
        <div class="neo-kpi-val">2 Tools</div>
        <div class="neo-kpi-hint neo-mono">search_torrents · list_indexers</div>
      </div>
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>工作流动作节点</span>
          <span class="neo-pill">DAG</span>
        </div>
        <div class="neo-kpi-val">2 Nodes</div>
        <div class="neo-kpi-hint neo-mono">search · poll_rss</div>
      </div>
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>权限快照</span>
          <span class="neo-pill">UDS</span>
        </div>
        <div class="neo-kpi-val">8 Grants</div>
        <div class="neo-kpi-hint neo-mono">kv · config · site:read · media:recognize · ui:esm</div>
      </div>
    `
  }

  function renderSelectOptions() {
    const musicEnabled = Boolean(state.statusData.music_enabled)

    const prevFilterCat = filterCategoryEl.value || state.filterCategory
    filterCategoryEl.innerHTML = `
      <option value="all">全部分类</option>
      <option value="movie">电影 (2000)</option>
      <option value="tv">剧集 (5000)</option>
      ${musicEnabled ? '<option value="music">音乐 (3000)</option>' : ''}
    `
    if (!musicEnabled && state.filterCategory === 'music') state.filterCategory = 'all'
    filterCategoryEl.value = musicEnabled || prevFilterCat !== 'music' ? prevFilterCat : 'all'

    const prevMtype = trialMtypeEl.value || state.trialMtype
    trialMtypeEl.innerHTML = `
      <option value="">全部类型</option>
      <option value="movie">电影</option>
      <option value="tv">剧集</option>
      ${musicEnabled ? '<option value="music">音乐</option>' : ''}
    `
    if (!musicEnabled && state.trialMtype === 'music') state.trialMtype = ''
    trialMtypeEl.value = musicEnabled || prevMtype !== 'music' ? prevMtype : ''

    const prevIdx = trialIndexerEl.value || state.trialIndexer
    const opts = ['<option value="">全部索引器</option>']
    for (const idx of state.statusData.indexers || []) {
      opts.push(`<option value="${escHtml(idx.indexer_id)}">${escHtml(idx.name)}</option>`)
    }
    trialIndexerEl.innerHTML = opts.join('')
    if (prevIdx && Array.from(trialIndexerEl.options).some(o => o.value === prevIdx)) {
      trialIndexerEl.value = prevIdx
    } else {
      state.trialIndexer = ''
      trialIndexerEl.value = ''
    }
  }

  function renderIndexersAndLogs() {
    const items = filteredIndexers()
    if (items.length === 0) {
      indexerWellEl.innerHTML = `<div class="neo-empty">暂无匹配的索引器记录，请检查配置或点击右上角「同步索引器」</div>`
    } else {
      indexerWellEl.innerHTML = items
        .map(item => {
          const privBadge =
            item.privacy === 'private'
              ? '<span class="neo-badge neo-badge-accent">私有</span>'
              : '<span class="neo-badge neo-badge-info">半私有</span>'
          const syncBadge = item.synced
            ? '<span class="neo-badge neo-badge-ok">已接入 Neo</span>'
            : '<span class="neo-badge">未添加</span>'
          const catBadges = (item.categories || [])
            .map(c => `<span class="neo-badge">${escHtml(categoryLabel(c))}</span>`)
            .join('')
          return `
            <div class="neo-idx-row">
              <div class="neo-idx-main">
                <div class="neo-idx-top">
                  <span class="neo-idx-name">${escHtml(item.name)}</span>
                  ${privBadge}
                  ${syncBadge}
                </div>
                <div class="neo-idx-meta">
                  <span class="neo-mono">${escHtml(item.domain)}</span>
                  ${catBadges}
                </div>
              </div>
              <button
                type="button"
                class="neo-btn neo-btn-sm neo-btn-tonal"
                data-rss-id="${escHtml(item.indexer_id)}"
                data-rss-name="${escHtml(item.name)}"
              >复制 RSS</button>
            </div>
          `
        })
        .join('')
    }

    const logs = state.statusData.logs || []
    if (logs.length === 0) {
      logWellEl.innerHTML = `<div class="neo-empty">暂无日志</div>`
    } else {
      logWellEl.innerHTML = logs
        .map(
          log => `
            <div class="neo-log-line" data-level="${escHtml(log.level || 'INFO')}">
              <span class="neo-log-ts">${escHtml(log.timestamp || '')}</span>
              [${escHtml(log.level || 'INFO')}] ${escHtml(log.message || '')}
            </div>
          `,
        )
        .join('')
    }
  }

  function renderTrial() {
    btnTrialSearch.disabled = state.searching || !state.trialKeyword.trim()
    btnTrialSearch.textContent = state.searching ? '试搜中...' : '实时试搜'

    const notices = []
    if (state.trialMeta?.neolex_hint) {
      notices.push(`<div class="neo-inline-note" data-tone="info">${escHtml(state.trialMeta.neolex_hint)}</div>`)
    }
    if (state.trialError) {
      notices.push(`<div class="neo-inline-note" data-tone="err">${escHtml(state.trialError)}</div>`)
    }
    trialNoticesEl.innerHTML = notices.join('')

    if (state.searching) {
      trialResultsEl.innerHTML = `<div class="neo-empty">正在请求 ${escHtml(DEFAULT_EXCHANGE_NAME)} 并调用宿主 NeoLex v2 解析...</div>`
      return
    }
    if (state.trialSearched && state.trialItems.length === 0 && !state.trialError) {
      trialResultsEl.innerHTML = `<div class="neo-empty">未检索到匹配结果</div>`
      return
    }
    if (state.trialItems.length === 0) {
      trialResultsEl.innerHTML = ''
      return
    }

    const rows = state.trialItems
      .map(hit => {
        const href = safeHttpUrl(hit.page_url)
        const titleHtml = href
          ? `<a href="${escHtml(href)}" target="_blank" rel="noopener noreferrer" class="neo-hit-title">${escHtml(hit.title)}</a>`
          : `<span class="neo-hit-title">${escHtml(hit.title)}</span>`

        const badges = []
        if (hit.downloadvolumefactor === 0) badges.push('<span class="neo-badge neo-badge-ok">免费</span>')
        else if (hit.downloadvolumefactor === 0.5) badges.push('<span class="neo-badge neo-badge-info">50%</span>')
        if (hit.uploadvolumefactor === 2) badges.push('<span class="neo-badge neo-badge-warn">2xUp</span>')
        if (hit.category) badges.push(`<span class="neo-badge">${escHtml(categoryLabel(hit.category))}</span>`)

        const nx = hit.neolex
        let nxHtml = ''
        if (nx) {
          const nxParts = ['<span class="neo-badge neo-badge-accent">NeoLex v2</span>']
          if (nx.title) nxParts.push(`<span>${escHtml(nx.title)}</span>`)
          if (nx.year) nxParts.push(`<span class="neo-tabular">(${escHtml(nx.year)})</span>`)
          if (nx.type) nxParts.push(`<span class="neo-badge">${escHtml(nx.type)}</span>`)
          if (nx.resolution) nxParts.push(`<span class="neo-badge">${escHtml(nx.resolution)}</span>`)
          if (nx.video_codec) nxParts.push(`<span class="neo-badge">${escHtml(nx.video_codec)}</span>`)
          if (nx.release_group) nxParts.push(`<span class="neo-badge neo-mono">${escHtml(nx.release_group)}</span>`)
          if (nx.tmdb_id) nxParts.push(`<span class="neo-badge neo-mono">TMDB:${escHtml(nx.tmdb_id)}</span>`)
          nxHtml = `<div class="neo-neolex-strip">${nxParts.join('')}</div>`
        }

        return `
          <div class="neo-hit-row">
            <div class="neo-hit-top">
              ${titleHtml}
              <div class="neo-actions">${badges.join('')}</div>
            </div>
            <div class="neo-hit-meta">
              <span>大小：${escHtml(formatSize(hit.size))}</span>
              <span>做种：${escHtml(hit.seeders ?? 0)}</span>
              <span>下载：${escHtml(hit.peers ?? 0)}</span>
              ${Number(hit.grabs || 0) > 0 ? `<span>完成：${escHtml(hit.grabs)}</span>` : ''}
              <span>站点：${escHtml(hit.site_name || '-')}</span>
              ${hit.pubdate ? `<span>发布：${escHtml(hit.pubdate)}</span>` : ''}
            </div>
            ${nxHtml}
          </div>
        `
      })
      .join('')

    trialResultsEl.innerHTML = `<div class="neo-well">${rows}</div>`
  }

  function renderConfigFeedback() {
    cfgApiKeyEl.placeholder = state.hasSavedKey
      ? `已保存 (${state.maskedKeyHint}) · 留空保持不变`
      : `输入 ${DEFAULT_EXCHANGE_NAME} API Key`

    btnTest.disabled = state.testing
    btnTest.textContent = state.testing ? '测试中...' : '测试连接'
    btnSave.disabled = state.saving
    btnSaveSync.disabled = state.saving
    btnSaveSync.textContent = state.saving ? '保存中...' : '保存并立即同步'

    if (!state.testFeedback) {
      testFeedbackEl.innerHTML = ''
    } else {
      const tone = state.testFeedback.ok ? 'ok' : 'err'
      testFeedbackEl.innerHTML = `<div class="neo-inline-note" data-tone="${tone}">${escHtml(state.testFeedback.text)}</div>`
    }
  }

  function renderModals() {
    if (state.exportModalOpen && state.exportData) {
      const d = state.exportData
      const steps = (d.instructions || []).map(step => `<div>${escHtml(step)}</div>`).join('')
      modalHostEl.innerHTML = `
        <div class="neo-modal-mask" data-modal-backdrop="export">
          <div class="neo-modal">
            <div class="neo-modal-head">
              <h3 class="neo-modal-title">导出 Neo 热更新站点包 (neo.sites.json)</h3>
              <button type="button" class="neo-btn neo-btn-sm" data-modal-close="export">关闭</button>
            </div>
            <div class="neo-inline-note" data-tone="info">${steps}</div>
            <div class="neo-actions">
              <span class="neo-badge neo-badge-accent neo-mono">SHA-256: ${escHtml(d.sha256)}</span>
              <span class="neo-badge">共 ${escHtml(d.site_count)} 站 · 已接入 ${escHtml(d.synced_count)}</span>
            </div>
            <div class="neo-sec-head">
              <strong class="neo-mono">neo.sites.json</strong>
              <div class="neo-actions">
                <button type="button" class="neo-btn neo-btn-sm" data-export-action="copy-sites">复制内容</button>
                <button type="button" class="neo-btn neo-btn-sm neo-btn-primary" data-export-action="dl-sites">下载 neo.sites.json</button>
              </div>
            </div>
            <pre class="neo-pre">${escHtml(d.neo_sites_json)}</pre>
            <div class="neo-sec-head">
              <strong class="neo-mono">manifest.json</strong>
              <div class="neo-actions">
                <button type="button" class="neo-btn neo-btn-sm" data-export-action="copy-manifest">复制内容</button>
                <button type="button" class="neo-btn neo-btn-sm neo-btn-primary" data-export-action="dl-manifest">下载 manifest.json</button>
              </div>
            </div>
            <pre class="neo-pre">${escHtml(d.manifest_json)}</pre>
          </div>
        </div>
      `
      return
    }

    if (state.rssModalOpen && state.rssModalInfo) {
      modalHostEl.innerHTML = `
        <div class="neo-modal-mask" data-modal-backdrop="rss">
          <div class="neo-modal">
            <div class="neo-modal-head">
              <h3 class="neo-modal-title">${escHtml(state.rssModalInfo.name)} · Torznab RSS 地址</h3>
              <button type="button" class="neo-btn neo-btn-sm" data-modal-close="rss">关闭</button>
            </div>
            <p class="neo-sec-desc">请复制下方包含认证凭据的完整 RSS URL，切勿公开分享：</p>
            <pre class="neo-pre">${escHtml(state.rssModalInfo.rss_url)}</pre>
          </div>
        </div>
      `
      return
    }

    modalHostEl.innerHTML = ''
  }

  function renderAllDynamic() {
    renderHeaderAndKPI()
    renderSelectOptions()
    renderIndexersAndLogs()
    renderTrial()
    renderConfigFeedback()
  }

  function switchTab(next) {
    state.activeTab = next
    for (const btn of tabBtns) {
      btn.classList.toggle('is-active', btn.dataset.tab === next)
    }
    for (const [key, panel] of Object.entries(panels)) {
      panel.style.display = key === next ? '' : 'none'
    }
  }

  async function loadStatus() {
    state.loadingStatus = true
    renderHeaderAndKPI()
    try {
      const res = await bridge.fetchJSON('/status')
      if (res?.data) {
        state.statusData = res.data
      }
    } catch (err) {
      bridge.toast('error', err?.message || '获取状态失败')
    } finally {
      state.loadingStatus = false
      renderAllDynamic()
    }
  }

  async function loadConfig() {
    try {
      const res = await bridge.fetchJSON('/config')
      const cfg = res?.data
      if (cfg) {
        state.form.enabled = Boolean(cfg.enabled)
        state.form.music_enabled = Boolean(cfg.music_enabled)
        state.form.host = String(cfg.host || '')
        state.form.api_key = ''
        state.form.cron = String(cfg.cron || '0 */12 * * *')
        state.form.proxy = Boolean(cfg.proxy)
        state.hasSavedKey = Boolean(cfg.has_api_key)
        state.maskedKeyHint = String(cfg.api_key_masked || '')

        cfgEnabledEl.checked = state.form.enabled
        cfgMusicEl.checked = state.form.music_enabled
        cfgHostEl.value = state.form.host
        cfgApiKeyEl.value = ''
        cfgCronEl.value = state.form.cron
        cfgProxyEl.checked = state.form.proxy
        renderConfigFeedback()
      }
    } catch {
      // Keep silent before initial config save
    }
  }

  async function syncIndexers() {
    state.syncing = true
    renderHeaderAndKPI()
    try {
      const res = await bridge.fetchJSON('/sync', { method: 'POST', body: {} })
      if (!res?.success) bridge.toast('error', res?.message || '同步失败')
      else bridge.toast('success', res.message || '索引器同步完成')
      await loadStatus()
    } catch (err) {
      bridge.toast('error', err?.message || '同步请求失败')
    } finally {
      state.syncing = false
      renderHeaderAndKPI()
    }
  }

  async function openExportModal() {
    state.exporting = true
    renderHeaderAndKPI()
    try {
      const res = await bridge.fetchJSON('/export-overlay')
      if (!res?.success || !res?.data) {
        bridge.toast('error', res?.message || '导出失败')
        return
      }
      state.exportData = res.data
      state.exportModalOpen = true
      renderModals()
    } catch (err) {
      bridge.toast('error', err?.message || '导出失败')
    } finally {
      state.exporting = false
      renderHeaderAndKPI()
    }
  }

  async function copyRSS(indexerId, name) {
    try {
      const res = await bridge.fetchJSON(`/rss-url?indexer_id=${encodeURIComponent(indexerId)}`)
      if (!res?.success || !res?.data?.rss_url) {
        bridge.toast('error', res?.message || '获取 RSS 地址失败')
        return
      }
      const ok = await copyText(res.data.rss_url)
      if (ok) {
        bridge.toast('success', `已复制 ${name} 的 Torznab RSS 地址`)
      } else {
        state.rssModalInfo = { name, rss_url: res.data.rss_url }
        state.rssModalOpen = true
        renderModals()
      }
    } catch (err) {
      bridge.toast('error', err?.message || '获取 RSS 地址失败')
    }
  }

  async function runTrialSearch() {
    const kw = state.trialKeyword.trim()
    if (!kw) return
    state.searching = true
    state.trialSearched = true
    state.trialError = ''
    state.trialItems = []
    renderTrial()
    try {
      const res = await bridge.fetchJSON('/trial-search', {
        method: 'POST',
        body: {
          keyword: kw,
          mtype: state.trialMtype,
          indexer_id: state.trialIndexer,
          page: 0,
        },
      })
      if (!res?.success) {
        state.trialError = res?.message || '试搜失败'
        renderTrial()
        return
      }
      state.trialMeta = {
        effective_keyword: res.data?.effective_keyword,
        neolex_hint: res.data?.neolex_hint,
      }
      state.trialItems = res.data?.items || []
      await loadStatus()
    } catch (err) {
      state.trialError = err?.message || '试搜请求异常'
    } finally {
      state.searching = false
      renderTrial()
    }
  }

  async function testConnection() {
    state.testing = true
    state.testFeedback = null
    renderConfigFeedback()
    try {
      const res = await bridge.fetchJSON('/test', {
        method: 'POST',
        body: {
          host: state.form.host.trim(),
          api_key: state.form.api_key.trim() || undefined,
          proxy: state.form.proxy,
        },
      })
      state.testFeedback = { ok: Boolean(res?.success), text: res?.message || '测试完成' }
      await loadStatus()
    } catch (err) {
      state.testFeedback = { ok: false, text: err?.message || '连接测试失败' }
    } finally {
      state.testing = false
      renderConfigFeedback()
    }
  }

  async function saveConfig(syncNow) {
    state.saving = true
    renderConfigFeedback()
    try {
      const res = await bridge.fetchJSON('/config', {
        method: 'POST',
        body: {
          enabled: state.form.enabled,
          music_enabled: state.form.music_enabled,
          host: state.form.host.trim(),
          api_key: state.form.api_key.trim(),
          cron: state.form.cron.trim() || '0 */12 * * *',
          proxy: state.form.proxy,
          sync_now: syncNow,
        },
      })
      if (!res?.success) {
        bridge.toast('error', res?.message || '保存配置失败')
        return
      }
      bridge.toast('success', res.message || '配置已保存')
      state.form.api_key = ''
      cfgApiKeyEl.value = ''
      await Promise.all([loadConfig(), loadStatus()])
    } catch (err) {
      bridge.toast('error', err?.message || '保存配置失败')
    } finally {
      state.saving = false
      renderConfigFeedback()
    }
  }

  for (const btn of tabBtns) {
    btn.addEventListener('click', () => switchTab(btn.dataset.tab || 'bridge'), { signal })
  }

  btnSync.addEventListener('click', () => void syncIndexers(), { signal })
  btnExport.addEventListener('click', () => void openExportModal(), { signal })
  btnRefreshIdx.addEventListener('click', () => void loadStatus(), { signal })
  btnRefreshLog.addEventListener('click', () => void loadStatus(), { signal })

  filterQueryEl.addEventListener(
    'input',
    () => {
      state.filterQuery = filterQueryEl.value
      renderIndexersAndLogs()
    },
    { signal },
  )
  filterPrivacyEl.addEventListener(
    'change',
    () => {
      state.filterPrivacy = filterPrivacyEl.value
      renderIndexersAndLogs()
    },
    { signal },
  )
  filterCategoryEl.addEventListener(
    'change',
    () => {
      state.filterCategory = filterCategoryEl.value
      renderIndexersAndLogs()
    },
    { signal },
  )

  indexerWellEl.addEventListener(
    'click',
    ev => {
      const btn = ev.target instanceof Element ? ev.target.closest('[data-rss-id]') : null
      if (!btn) return
      const id = btn.getAttribute('data-rss-id') || ''
      const name = btn.getAttribute('data-rss-name') || id
      if (id) void copyRSS(id, name)
    },
    { signal },
  )

  trialKeywordEl.addEventListener(
    'input',
    () => {
      state.trialKeyword = trialKeywordEl.value
      btnTrialSearch.disabled = state.searching || !state.trialKeyword.trim()
    },
    { signal },
  )
  trialKeywordEl.addEventListener(
    'keyup',
    ev => {
      if (ev.key === 'Enter' && !btnTrialSearch.disabled) void runTrialSearch()
    },
    { signal },
  )
  trialMtypeEl.addEventListener(
    'change',
    () => {
      state.trialMtype = trialMtypeEl.value
    },
    { signal },
  )
  trialIndexerEl.addEventListener(
    'change',
    () => {
      state.trialIndexer = trialIndexerEl.value
    },
    { signal },
  )
  btnTrialSearch.addEventListener('click', () => void runTrialSearch(), { signal })

  cfgEnabledEl.addEventListener('change', () => { state.form.enabled = cfgEnabledEl.checked }, { signal })
  cfgMusicEl.addEventListener('change', () => { state.form.music_enabled = cfgMusicEl.checked }, { signal })
  cfgHostEl.addEventListener('input', () => { state.form.host = cfgHostEl.value }, { signal })
  cfgApiKeyEl.addEventListener('input', () => { state.form.api_key = cfgApiKeyEl.value }, { signal })
  cfgCronEl.addEventListener('input', () => { state.form.cron = cfgCronEl.value }, { signal })
  cfgProxyEl.addEventListener('change', () => { state.form.proxy = cfgProxyEl.checked }, { signal })

  btnTest.addEventListener('click', () => void testConnection(), { signal })
  btnSave.addEventListener('click', () => void saveConfig(false), { signal })
  btnSaveSync.addEventListener('click', () => void saveConfig(true), { signal })

  modalHostEl.addEventListener(
    'click',
    async ev => {
      const target = ev.target
      if (!(target instanceof Element)) return
      const backdrop = target.getAttribute('data-modal-backdrop')
      const closeName = target.closest('[data-modal-close]')?.getAttribute('data-modal-close')
      if (backdrop === 'export' || closeName === 'export') {
        state.exportModalOpen = false
        renderModals()
        return
      }
      if (backdrop === 'rss' || closeName === 'rss') {
        state.rssModalOpen = false
        renderModals()
        return
      }
      const actionBtn = target.closest('[data-export-action]')
      if (!actionBtn || !state.exportData) return
      const act = actionBtn.getAttribute('data-export-action')
      if (act === 'copy-sites') {
        const ok = await copyText(state.exportData.neo_sites_json)
        bridge.toast(ok ? 'success' : 'info', ok ? '已复制 neo.sites.json' : '当前沙箱受限，请在下方代码框中手动全选复制')
      } else if (act === 'dl-sites') {
        downloadTextFile('neo.sites.json', state.exportData.neo_sites_json)
      } else if (act === 'copy-manifest') {
        const ok = await copyText(state.exportData.manifest_json)
        bridge.toast(ok ? 'success' : 'info', ok ? '已复制 manifest.json' : '当前沙箱受限，请在下方代码框中手动全选复制')
      } else if (act === 'dl-manifest') {
        downloadTextFile('manifest.json', state.exportData.manifest_json)
      }
    },
    { signal },
  )

  window.addEventListener(
    'keydown',
    ev => {
      if (ev.key !== 'Escape') return
      if (state.exportModalOpen || state.rssModalOpen) {
        state.exportModalOpen = false
        state.rssModalOpen = false
        renderModals()
      }
    },
    { signal },
  )

  const unsubTheme = bridge.onThemeChange(next => {
    state.theme = next === 'light' ? 'light' : 'dark'
    root.setAttribute('data-theme', state.theme)
  })

  renderAllDynamic()
  void Promise.all([loadStatus(), loadConfig()])

  return () => {
    unsubTheme()
    ac.abort()
    container.innerHTML = ''
  }
}

export function mount(container, ctx) {
  const bridge = createShadowBridge(ctx)
  return renderWorkbench(container, bridge)
}
