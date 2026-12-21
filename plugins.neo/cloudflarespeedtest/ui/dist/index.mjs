// MoviePilot Neo — CloudflareSpeedTest Shadow DOM ESM Bundle (zero runtime dependencies)
const DEFAULT_PLUGIN_ID = 'CloudflareSpeedTest'
const DEFAULT_PLUGIN_TITLE = 'Cloudflare IP优选'
const POLL_INTERVAL_MS = 2000
const MARKER_START = '# >>> MoviePilot-Neo CloudflareSpeedTest START >>>'
const MARKER_END = '# <<< MoviePilot-Neo CloudflareSpeedTest END <<<'

function escHtml(val) {
  return String(val ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

function makeBridgeError(message, status, payload) {
  const err = new Error(message)
  err.status = status
  err.payload = payload
  return err
}

function fmtTime(raw) {
  if (!raw) return ''
  const s = String(raw).trim()
  if (s.includes('T')) {
    const d = new Date(s)
    if (!Number.isNaN(d.getTime())) {
      const pad = n => String(n).padStart(2, '0')
      return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
    }
  }
  return s
}

function fmtLatency(ms) {
  const n = Number(ms)
  if (!Number.isFinite(n) || n <= 0) return '--'
  return `${n.toFixed(1)} ms`
}

function fmtSpeed(mbs) {
  const n = Number(mbs)
  if (!Number.isFinite(n) || n <= 0) return '仅测延迟 (-dd)'
  return `${n.toFixed(2)} MB/s`
}

function fmtLoss(rate) {
  const n = Number(rate)
  if (!Number.isFinite(n) || n < 0) return '0.0%'
  const pct = n <= 1 ? n * 100 : n
  return `${pct.toFixed(1)}%`
}

function modeLabel(mode) {
  if (mode === 'ipv6') return 'IPv6'
  if (mode === 'dual') return '双栈'
  return 'IPv4'
}

function triggerLabel(t) {
  if (t === 'cron') return '定时'
  if (t === 'workflow') return '工作流'
  return '手动'
}

function sourceLabel(src) {
  if (src === 'env') return '系统环境'
  if (src === 'plugin_fallback') return '插件兜底'
  if (src === 'neo_host' || src === 'neo') return 'Neo 全局'
  return ''
}

function shouldOpenHostsFallback(hostsObj) {
  return Boolean(hostsObj && (hostsObj.writable === false || hostsObj.managed_block_preview))
}

function hostsStatusInfo(st) {
  if (st === 'synced') return { text: 'Hosts 已同步', cls: 'neo-badge-ok' }
  if (st === 'stale') return { text: 'IP 过期', cls: 'neo-badge-warn' }
  if (st === 'invalid') return { text: '不可绑定', cls: 'neo-badge-err' }
  return { text: '未映射', cls: '' }
}

function isIPAddress(host) {
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(host)) return true
  return host.includes(':')
}

function extractCanonicalHost(raw) {
  const s = String(raw || '').trim()
  if (!s || /[\s#]/.test(s)) return ''
  let candidate = s
  if (candidate.includes('://')) {
    try {
      candidate = new URL(candidate).hostname
    } catch {
      return ''
    }
  } else if (candidate.includes('/') || candidate.includes(':')) {
    try {
      candidate = new URL(`https://${candidate}`).hostname
    } catch {
      // keep raw candidate to fail validation below
    }
  }
  candidate = candidate.replace(/^\[|\]$/g, '').replace(/\.+$/, '').trim().toLowerCase()
  if (!candidate || candidate.length > 253) return ''
  if (isIPAddress(candidate) || candidate === 'localhost') return ''
  if (candidate.startsWith('prowlarr_indexer.') || candidate.startsWith('jackett_indexer.')) return ''
  if (!candidate.includes('.')) return ''
  const labels = candidate.split('.')
  return labels.every(lb => lb.length >= 1 && lb.length <= 63 && /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(lb))
    ? candidate
    : ''
}

function formatDockerYaml(lines) {
  if (!lines || lines.length === 0) return '# 尚无可用优选 IP 与绑定域名'
  return ['extra_hosts:', ...lines.map(l => `  - "${l}"`)].join('\n')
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
        throw makeBridgeError(payload?.message || payload?.detail || `HTTP ${res.status}`, res.status, payload)
      }
      return payload
    },
    toast(kind, msg) {
      const text = String(msg || '').trim()
      if (!text) return
      const fn = ctx?.toast?.[kind] || ctx?.toast?.info
      if (typeof fn === 'function') fn(text)
    },
  }
}

function renderWorkbench(container, bridge) {
  const ac = new AbortController()
  const { signal } = ac
  let pollTimer = null
  let wasTaskRunning = false

  const state = {
    theme: bridge.getTheme(),
    activeTab: 'overview',
    candidateFamily: 'ipv4',
    loadingStatus: false,
    loadingSites: false,
    triggeringRun: false,
    cancellingRun: false,
    updatingBinary: false,
    probingSites: false,
    savingBindings: false,
    applyingHosts: false,
    clearingHosts: false,
    restoringHosts: false,
    savingConfig: false,
    dismissedTaskError: '',
    statusData: {
      plugin_id: bridge.pluginId || DEFAULT_PLUGIN_ID,
      plugin_name: DEFAULT_PLUGIN_TITLE,
      version: '1.0.0',
      api_version: 1,
      render_mode: 'hybrid',
      enabled: false,
      cron: '0 4 * * *',
      ip_mode: 'ipv4',
      task: { running: false, kind: '', run_id: '', phase: 'idle', phase_label: '空闲', started_at: '', elapsed_sec: 0, ip_mode: 'ipv4', last_error: '' },
      binary: { name: 'cfst', installed: false, version: '', latest_version: '', update_available: false, binary_path: '', data_dir: '', os_arch: 'linux/amd64', asset_name: '', sha256_verified: false, ip_v4_lines: 0, ip_v6_lines: 0, error: '' },
      proxy: { mode: 'auto', neo_host_proxy_enabled: false, effective_github_proxy: '', github_proxy_source: '', effective_proxy_host_masked: '', proxy_host_source: '', api_route_summary: '直连 GitHub API', download_route_summary: '直连 GitHub' },
      active: { primary_ip: '', ipv4: '', ipv6: '', ipv4_metrics: null, ipv6_metrics: null },
      targets: { selected_site_count: 0, extra_domain_count: 0, resolved_domains: [], orphaned_site_ids: [], orphaned_domains: [] },
      hosts: { path: '/etc/hosts', writable: true, error: '', in_docker: false, external_hosts_mounted: false, scope_note: '', managed_active: false, in_sync: true, mapped_domain_count: 0, target_domain_count: 0, managed_block_preview: '', current_managed_block: '', docker_extra_hosts: [], entries: [], last_applied_at: '', has_backup: false },
      last_run: null,
      results_v4: [],
      results_v6: [],
      history: [],
      logs: [],
    },
    sitesData: {
      site_source_ok: true,
      site_source_error: '',
      total: 0,
      enabled_count: 0,
      selected_count: 0,
      orphaned_site_ids: [],
      orphaned_domains: [],
      extra_domains: [],
      sites: [],
    },
    siteSearch: '',
    siteFilter: 'all',
    draftSiteIds: [],
    draftExtraText: '',
    sitesDirty: false,
    form: {
      enabled: false,
      cron: '0 4 * * *',
      notify: true,
      auto_update_hosts: true,
      hosts_path: '',
      ip_mode: 'ipv4',
      disable_download: false,
      test_threads: 200,
      ping_times: 4,
      download_count: 5,
      download_time: 10,
      test_port: 443,
      test_url: '',
      httping: false,
      cf_colo: '',
      max_latency_ms: 300,
      max_loss_rate: 0.25,
      min_speed_mbs: 0,
      all_ip: false,
      timeout_seconds: 180,
      additional_args: '',
      download_github_proxy: '',
      download_proxy_host: '',
    },
    configFeedback: null,
    dlFallbackAutoOpened: false,
    confirmModal: null,
    fallbackModal: null,
  }

  container.innerHTML = `
    <div class="neo-wb" data-theme="${escHtml(state.theme)}">
      <header class="neo-topbar">
        <div class="neo-title-wrap">
          <div class="neo-title-row">
            <h2 class="neo-title">${escHtml(DEFAULT_PLUGIN_TITLE)}</h2>
            <span class="neo-pill neo-mono">api_version: 1 · hybrid</span>
            <span class="neo-pill neo-pill-warn" data-el="status-pill">
              <span class="neo-dot" data-el="status-dot"></span>
              <span data-el="status-pill-text">加载中</span>
            </span>
            <span class="neo-pill neo-mono" data-el="binary-pill">cfst</span>
            <span class="neo-pill" data-el="proxy-pill">代理：检测中</span>
          </div>
          <p class="neo-sub neo-tabular" data-el="sub-line">正在读取 CloudflareSpeedTest 状态...</p>
        </div>
        <div class="neo-actions">
          <button type="button" class="neo-btn neo-btn-primary" data-el="btn-run-top" disabled>立即测速</button>
          <button type="button" class="neo-btn" data-el="btn-bin-top">下载 / 更新 CFST</button>
          <button type="button" class="neo-btn" data-el="btn-cfg-top">配置</button>
        </div>
      </header>

      <div data-el="top-banners"></div>

      <section class="neo-kpi-grid" data-el="kpi-grid"></section>

      <nav class="neo-tab-groove" aria-label="CloudflareSpeedTest 工作台页签">
        <button type="button" class="neo-tab-btn is-active" data-tab="overview">
          <span>测速总览 &amp; 优选结果</span>
          <span class="neo-tab-count" data-el="tab-overview-count">0</span>
        </button>
        <button type="button" class="neo-tab-btn" data-tab="sites">
          <span>优选站点 &amp; Hosts 映射</span>
          <span class="neo-tab-count" data-el="tab-sites-count">0</span>
        </button>
        <button type="button" class="neo-tab-btn" data-tab="config">
          <span>测速参数 &amp; 调度设置</span>
        </button>
      </nav>

      <!-- Tab 1: Overview -->
      <section class="neo-split" data-panel="overview">
        <div class="neo-stack">
          <div class="neo-surface">
            <div class="neo-sec-head">
              <div>
                <h3 class="neo-sec-title">候选优选 IP 排行</h3>
                <p class="neo-sec-desc">来自最近一次 cfst 测速结果 · 可随时切换任一候选 IP 并写入托管 Hosts</p>
              </div>
              <div class="neo-actions">
                <div class="neo-tab-groove neo-tab-groove-sm" role="tablist" aria-label="IP 协议切换">
                  <button type="button" class="neo-tab-btn neo-tab-btn-sm is-active" data-family="ipv4">
                    IPv4 <span class="neo-tab-count" data-el="cnt-v4">0</span>
                  </button>
                  <button type="button" class="neo-tab-btn neo-tab-btn-sm" data-family="ipv6">
                    IPv6 <span class="neo-tab-count" data-el="cnt-v6">0</span>
                  </button>
                </div>
                <button type="button" class="neo-btn neo-btn-sm neo-btn-tonal" data-el="btn-replay-top">重放最优 IP</button>
                <button type="button" class="neo-btn neo-btn-sm" data-el="btn-refresh-status">刷新</button>
              </div>
            </div>
            <div class="neo-well" data-el="candidates-well"></div>
            <details class="neo-details" data-el="history-details">
              <summary class="neo-details-summary">
                <span>最近测速历史</span>
                <span class="neo-badge" data-el="history-count">0 条记录</span>
              </summary>
              <div class="neo-details-body" data-el="history-body"></div>
            </details>
          </div>
        </div>

        <div class="neo-surface">
          <div class="neo-sec-head">
            <div>
              <h3 class="neo-sec-title">CFST 与 Neo 代理运行环境</h3>
              <p class="neo-sec-desc">下载自动继承代理且密码脱敏 · 测速进程强制直连 Cloudflare</p>
            </div>
          </div>
          <div class="neo-well neo-well-compact" data-el="env-well"></div>
          <div class="neo-divider"></div>
          <div class="neo-sec-head">
            <div>
              <h3 class="neo-sec-title neo-mono" data-el="log-title">实时日志 · plugin:${escHtml(DEFAULT_PLUGIN_ID)}</h3>
              <p class="neo-sec-desc">环形缓冲最近日志 · 代理凭据已强制脱敏</p>
            </div>
            <button type="button" class="neo-btn neo-btn-sm" data-el="btn-refresh-log">刷新日志</button>
          </div>
          <div class="neo-log-well" data-el="log-well"></div>
        </div>
      </section>

      <!-- Tab 2: Sites & Hosts -->
      <section class="neo-stack" data-panel="sites" style="display:none">
        <div data-el="hosts-diag"></div>
        <div data-el="sites-notices"></div>

        <div class="neo-split">
          <div class="neo-surface">
            <div class="neo-sec-head">
              <div>
                <h3 class="neo-sec-title">站点优选 Hosts 绑定（Neo 站点管理）</h3>
                <p class="neo-sec-desc">直接勾选目标站点并自动提取域名，彻底告别手动维护 Hosts 文本</p>
              </div>
              <div class="neo-actions">
                <button type="button" class="neo-btn neo-btn-sm neo-btn-tonal" data-el="btn-probe-sites">检测 CF 站点</button>
                <button type="button" class="neo-btn neo-btn-sm" data-el="btn-refresh-sites">刷新站点</button>
              </div>
            </div>

            <div class="neo-filter-row">
              <input type="text" class="neo-input neo-grow" data-el="site-search" placeholder="筛选站点名称或域名..." />
              <select class="neo-select" data-el="site-filter">
                <option value="all">全部站点</option>
                <option value="selected">已勾选</option>
                <option value="enabled">仅启用站点</option>
                <option value="cf">仅 Cloudflare 站点</option>
                <option value="mapped">已写入 Hosts</option>
                <option value="invalid">不可绑定</option>
              </select>
            </div>

            <div class="neo-sec-head">
              <div class="neo-actions">
                <button type="button" class="neo-btn neo-btn-sm" data-el="btn-sel-all">全选有效</button>
                <button type="button" class="neo-btn neo-btn-sm" data-el="btn-sel-enabled">仅选启用</button>
                <button type="button" class="neo-btn neo-btn-sm neo-btn-tonal" data-el="btn-sel-cf" disabled>仅选 CF 站点</button>
                <button type="button" class="neo-btn neo-btn-sm" data-el="btn-sel-clear">清空</button>
              </div>
              <span class="neo-help neo-tabular" data-el="site-sel-summary">已选 0 / 0 有效站点</span>
            </div>

            <div class="neo-well" data-el="sites-well"></div>

            <details class="neo-details" data-el="extra-details">
              <summary class="neo-details-summary">
                <span>额外自定义域名（可选）</span>
                <span class="neo-badge" data-el="extra-count">0 个域名</span>
              </summary>
              <div class="neo-details-body">
                <p class="neo-sec-desc">用于添加不在 Neo 站点管理中的 Cloudflare 域名（每行一个或逗号分隔，支持 # 注释）</p>
                <textarea class="neo-textarea neo-mono" rows="4" data-el="extra-textarea" placeholder="例如：&#10;api.themoviedb.org&#10;image.tmdb.org&#10;# 支持井号注释"></textarea>
                <div data-el="extra-validation"></div>
              </div>
            </details>
          </div>

          <div class="neo-surface">
            <div class="neo-sec-head">
              <div>
                <h3 class="neo-sec-title">Hosts 托管区块预览</h3>
                <p class="neo-sec-desc">仅管理专用标记区间内条目，不改动 Hosts 其余内容</p>
              </div>
              <div class="neo-actions">
                <span class="neo-badge neo-badge-warn" data-el="dirty-badge" style="display:none">未保存变更</span>
                <button type="button" class="neo-btn neo-btn-sm" data-el="btn-copy-hosts">复制片段</button>
                <button type="button" class="neo-btn neo-btn-sm" data-el="btn-docker-hosts">Docker 格式</button>
              </div>
            </div>

            <pre class="neo-pre" data-el="hosts-preview"></pre>

            <div class="neo-hosts-actions">
              <button type="button" class="neo-btn neo-btn-primary" data-el="btn-run-update-hosts">立即测速并更新 Hosts</button>
              <button type="button" class="neo-btn neo-btn-tonal" data-el="btn-replay-hosts">仅重放当前最优 IP 到 Hosts</button>
              <div class="neo-hosts-actions-row">
                <button type="button" class="neo-btn" data-el="btn-save-bindings">保存站点绑定</button>
                <button type="button" class="neo-btn" data-el="btn-restore-hosts" disabled>恢复备份</button>
                <button type="button" class="neo-btn neo-btn-danger-soft" data-el="btn-clear-hosts" disabled>清理托管 Hosts 条目</button>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- Tab 3: Config -->
      <section class="neo-surface" data-panel="config" style="display:none">
        <div class="neo-sec-head">
          <div>
            <h3 class="neo-sec-title">运行、定时调度与 Hosts 目标</h3>
            <p class="neo-sec-desc">配置定时自动测速、Hosts 写入目标与 Neo 结果通知</p>
          </div>
        </div>

        <div class="neo-form-grid">
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">启用插件与定时优选</div>
              <div class="neo-help">开启 Cron 自动测速、MCP 查询与工作流动作节点</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-enabled" />
          </label>
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">测速完成后自动写入 Hosts</div>
              <div class="neo-help">自动将最优 IP 写入目标 Hosts 文件的托管区块</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-auto-hosts" checked />
          </label>
          <div class="neo-field-group">
            <label class="neo-label">定时测速周期 (5 段 Cron)</label>
            <input type="text" class="neo-input neo-mono" data-el="cfg-cron" placeholder="0 4 * * *" value="0 4 * * *" />
            <span class="neo-help">示例：每天 04:00 为 <span class="neo-mono">0 4 * * *</span>，每 12 小时为 <span class="neo-mono">0 */12 * * *</span></span>
          </div>
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">推送结果通知</div>
              <div class="neo-help">测速完成或异常时通过 Neo 通知渠道发送摘要</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-notify" checked />
          </label>
          <div class="neo-field-group neo-span-2">
            <label class="neo-label">目标 Hosts 文件路径（可选）</label>
            <input type="text" class="neo-input neo-mono" data-el="cfg-hosts-path" placeholder="留空默认 /etc/hosts（Docker 挂载自定义路径时可填写，如 /config/hosts）" />
          </div>
        </div>

        <div class="neo-divider"></div>

        <div class="neo-sec-head">
          <div>
            <h3 class="neo-sec-title">CloudflareST (cfst) 测速参数</h3>
            <p class="neo-sec-desc">支持 IPv4 / IPv6 / 双栈独立测速；开启仅测延迟 (-dd) 可数秒完成优选</p>
          </div>
        </div>

        <div class="neo-form-grid">
          <div class="neo-field-group">
            <label class="neo-label">IP 协议模式</label>
            <select class="neo-select" data-el="cfg-ip-mode">
              <option value="ipv4">仅 IPv4（推荐）</option>
              <option value="ipv6">仅 IPv6</option>
              <option value="dual">IPv4 + IPv6 双栈（分别独立测速）</option>
            </select>
          </div>
          <div class="neo-field-group">
            <label class="neo-label">下载测速地址 (-url，可选)</label>
            <input type="text" class="neo-input neo-mono" data-el="cfg-test-url" placeholder="留空使用 cfst 内置默认测速地址" />
          </div>
        </div>

        <div class="neo-form-grid-3">
          <div class="neo-field-group">
            <label class="neo-label">延迟并发数 (-n)</label>
            <input type="number" min="1" max="1000" class="neo-input neo-tabular" data-el="cfg-threads" value="200" />
            <span class="neo-help">1–1000（低配设备建议 100–200）</span>
          </div>
          <div class="neo-field-group">
            <label class="neo-label">延迟测试次数 (-t)</label>
            <input type="number" min="1" max="20" class="neo-input neo-tabular" data-el="cfg-ping-times" value="4" />
          </div>
          <div class="neo-field-group">
            <label class="neo-label">测速端口 (-tp)</label>
            <input type="number" min="1" max="65535" class="neo-input neo-tabular" data-el="cfg-port" value="443" />
          </div>
          <div class="neo-field-group">
            <label class="neo-label">平均延迟上限 ms (-tl)</label>
            <input type="number" min="10" max="9999" class="neo-input neo-tabular" data-el="cfg-max-lat" value="300" />
          </div>
          <div class="neo-field-group">
            <label class="neo-label">丢包率上限 (-tlr)</label>
            <input type="number" min="0" max="1" step="0.05" class="neo-input neo-tabular" data-el="cfg-max-loss" value="0.25" />
            <span class="neo-help">0.00–1.00（默认 0.25）</span>
          </div>
          <div class="neo-field-group">
            <label class="neo-label">下载速度下限 MB/s (-sl)</label>
            <input type="number" min="0" max="1000" step="0.5" class="neo-input neo-tabular" data-el="cfg-min-speed" value="0" />
            <span class="neo-help">0 表示不限速下限</span>
          </div>
          <div class="neo-field-group">
            <label class="neo-label">下载测速 IP 数 (-dn)</label>
            <input type="number" min="1" max="50" class="neo-input neo-tabular" data-el="cfg-dl-count" value="5" />
          </div>
          <div class="neo-field-group">
            <label class="neo-label">单 IP 下载时长秒 (-dt)</label>
            <input type="number" min="1" max="60" class="neo-input neo-tabular" data-el="cfg-dl-time" value="10" />
          </div>
          <div class="neo-field-group">
            <label class="neo-label">单次任务超时（秒）</label>
            <input type="number" min="30" max="900" class="neo-input neo-tabular" data-el="cfg-timeout" value="180" />
          </div>
        </div>

        <div class="neo-form-grid">
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">仅测延迟模式 (-dd)</div>
              <div class="neo-help">跳过下载测速，仅按延迟与丢包率快速优选</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-disable-dl" />
          </label>
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">HTTPing 测速模式 (-httping)</div>
              <div class="neo-help">使用 HTTPing 测延迟，支持配合下方地区码过滤</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-httping" />
          </label>
          <label class="neo-switch-card">
            <div>
              <div class="neo-label">测速全部 IP (-allip)</div>
              <div class="neo-help">测试 IP 段内全部地址（耗时明显增加，默认关闭）</div>
            </div>
            <input type="checkbox" class="neo-switch" data-el="cfg-allip" />
          </label>
          <div class="neo-field-group">
            <label class="neo-label">匹配指定机房地区码 (-cfcolo)</label>
            <input type="text" class="neo-input neo-mono" data-el="cfg-colo" placeholder="例如 HKG,NRT,SIN" />
          </div>
          <div class="neo-field-group neo-span-2">
            <label class="neo-label">额外命令行参数（可选）</label>
            <input type="text" class="neo-input neo-mono" data-el="cfg-extra-args" placeholder="例如 -httping-code 200（禁止包含 shell 元字符）" />
            <span class="neo-help">由 Go 服务端安全拆分 argv 透传，绝不经过 shell 解析</span>
          </div>
        </div>

        <div class="neo-divider"></div>

        <div class="neo-well neo-well-compact" data-el="cfg-proxy-diag"></div>

        <details class="neo-details" data-el="cfg-dl-fallback-details">
          <summary class="neo-details-summary">
            <span>CFST 下载加速兜底（可选 · 仅用于下载压缩包）</span>
            <span class="neo-badge" data-el="cfg-dl-fallback-badge">默认留空</span>
          </summary>
          <div class="neo-details-body">
            <p class="neo-sec-desc">
              Neo 宿主会隔离插件子进程环境变量且 <span class="neo-mono">/host/v1/net/fetch</span> 仅支持文本 JSON，无法透传二进制压缩包。若直连下载 GitHub 压缩包超时，可在此填写加速前缀或代理地址；留空时保持直连。测速进程始终强制清除代理并直连 Cloudflare。
            </p>
            <div class="neo-form-grid">
              <div class="neo-field-group">
                <label class="neo-label">GitHub 下载加速前缀（可选）</label>
                <input type="text" class="neo-input neo-mono" data-el="cfg-dl-gh-proxy" placeholder="例如 https://gh-proxy.com/" />
                <span class="neo-help">仅拼接到 GitHub Release 下载 URL，不向镜像站发送任何 Token</span>
              </div>
              <div class="neo-field-group">
                <label class="neo-label">下载代理地址（可选）</label>
                <input type="text" class="neo-input neo-mono" data-el="cfg-dl-proxy-host" placeholder="例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:7891" />
                <span class="neo-help">支持 http/https/socks5/socks5h；凭据自动脱敏存储，留空保存可清除</span>
              </div>
            </div>
          </div>
        </details>

        <div data-el="cfg-feedback"></div>

        <div class="neo-actions">
          <button type="button" class="neo-btn" data-el="btn-reset-params">恢复默认参数</button>
          <button type="button" class="neo-btn neo-btn-tonal" data-el="btn-save-cfg">保存配置</button>
          <button type="button" class="neo-btn neo-btn-primary" data-el="btn-save-run">保存并立即测速</button>
        </div>
      </section>

      <div data-el="modal-host"></div>
    </div>
  `

  const root = container.querySelector('.neo-wb')
  const q = sel => root.querySelector(`[data-el="${sel}"]`)

  const statusPillEl = q('status-pill')
  const statusDotEl = q('status-dot')
  const statusPillTextEl = q('status-pill-text')
  const binaryPillEl = q('binary-pill')
  const proxyPillEl = q('proxy-pill')
  const subLineEl = q('sub-line')
  const btnRunTop = q('btn-run-top')
  const btnBinTop = q('btn-bin-top')
  const btnCfgTop = q('btn-cfg-top')
  const topBannersEl = q('top-banners')
  const kpiGridEl = q('kpi-grid')
  const tabOverviewCountEl = q('tab-overview-count')
  const tabSitesCountEl = q('tab-sites-count')

  const cntV4El = q('cnt-v4')
  const cntV6El = q('cnt-v6')
  const btnReplayTop = q('btn-replay-top')
  const btnRefreshStatus = q('btn-refresh-status')
  const candidatesWellEl = q('candidates-well')
  const historyCountEl = q('history-count')
  const historyBodyEl = q('history-body')
  const envWellEl = q('env-well')
  const logTitleEl = q('log-title')
  const btnRefreshLog = q('btn-refresh-log')
  const logWellEl = q('log-well')

  const hostsDiagEl = q('hosts-diag')
  const sitesNoticesEl = q('sites-notices')
  const btnProbeSites = q('btn-probe-sites')
  const btnRefreshSites = q('btn-refresh-sites')
  const siteSearchEl = q('site-search')
  const siteFilterEl = q('site-filter')
  const btnSelAll = q('btn-sel-all')
  const btnSelEnabled = q('btn-sel-enabled')
  const btnSelCF = q('btn-sel-cf')
  const btnSelClear = q('btn-sel-clear')
  const siteSelSummaryEl = q('site-sel-summary')
  const sitesWellEl = q('sites-well')
  const extraDetailsEl = q('extra-details')
  const extraCountEl = q('extra-count')
  const extraTextareaEl = q('extra-textarea')
  const extraValidationEl = q('extra-validation')
  const dirtyBadgeEl = q('dirty-badge')
  const btnCopyHosts = q('btn-copy-hosts')
  const btnDockerHosts = q('btn-docker-hosts')
  const hostsPreviewEl = q('hosts-preview')
  const btnRunUpdateHosts = q('btn-run-update-hosts')
  const btnReplayHosts = q('btn-replay-hosts')
  const btnSaveBindings = q('btn-save-bindings')
  const btnRestoreHosts = q('btn-restore-hosts')
  const btnClearHosts = q('btn-clear-hosts')

  const cfgEnabledEl = q('cfg-enabled')
  const cfgAutoHostsEl = q('cfg-auto-hosts')
  const cfgCronEl = q('cfg-cron')
  const cfgNotifyEl = q('cfg-notify')
  const cfgIpModeEl = q('cfg-ip-mode')
  const cfgTestUrlEl = q('cfg-test-url')
  const cfgThreadsEl = q('cfg-threads')
  const cfgPingTimesEl = q('cfg-ping-times')
  const cfgPortEl = q('cfg-port')
  const cfgMaxLatEl = q('cfg-max-lat')
  const cfgMaxLossEl = q('cfg-max-loss')
  const cfgMinSpeedEl = q('cfg-min-speed')
  const cfgDlCountEl = q('cfg-dl-count')
  const cfgDlTimeEl = q('cfg-dl-time')
  const cfgTimeoutEl = q('cfg-timeout')
  const cfgDisableDlEl = q('cfg-disable-dl')
  const cfgHttpingEl = q('cfg-httping')
  const cfgAllipEl = q('cfg-allip')
  const cfgColoEl = q('cfg-colo')
  const cfgExtraArgsEl = q('cfg-extra-args')
  const cfgProxyDiagEl = q('cfg-proxy-diag')
  const cfgDlFallbackDetailsEl = q('cfg-dl-fallback-details')
  const cfgDlFallbackBadgeEl = q('cfg-dl-fallback-badge')
  const cfgDlGhProxyEl = q('cfg-dl-gh-proxy')
  const cfgDlProxyHostEl = q('cfg-dl-proxy-host')
  const cfgHostsPathEl = q('cfg-hosts-path')
  const cfgFeedbackEl = q('cfg-feedback')
  const btnResetParams = q('btn-reset-params')
  const btnSaveCfg = q('btn-save-cfg')
  const btnSaveRun = q('btn-save-run')
  const modalHostEl = q('modal-host')

  const tabBtns = Array.from(root.querySelectorAll('.neo-tab-btn[data-tab]'))
  const familyBtns = Array.from(root.querySelectorAll('.neo-tab-btn[data-family]'))
  const panels = {
    overview: root.querySelector('[data-panel="overview"]'),
    sites: root.querySelector('[data-panel="sites"]'),
    config: root.querySelector('[data-panel="config"]'),
  }

  function isTaskRunning() {
    return Boolean(state.statusData.task?.running)
  }

  function primaryMetrics() {
    const a = state.statusData.active || {}
    if (state.statusData.ip_mode === 'ipv6') return a.ipv6_metrics || a.ipv4_metrics || null
    return a.ipv4_metrics || a.ipv6_metrics || null
  }

  function hasActiveIPForMode() {
    const mode = state.statusData.ip_mode || state.form.ip_mode || 'ipv4'
    const v4 = Boolean(state.statusData.active?.ipv4)
    const v6 = Boolean(state.statusData.active?.ipv6)
    if (mode === 'ipv6') return v6
    if (mode === 'dual') return v4 || v6
    return v4
  }

  function parseExtraDomains() {
    const sel = new Set(state.draftSiteIds)
    const siteHosts = new Set()
    for (const s of state.sitesData.sites || []) {
      if (s.host_valid && sel.has(Number(s.id)) && s.host) siteHosts.add(String(s.host).toLowerCase())
    }
    const valid = []
    const invalid = []
    const duplicates = []
    const seen = new Set()
    for (const rawLine of String(state.draftExtraText || '').split(/\r?\n/)) {
      const line = rawLine.split('#')[0].trim()
      if (!line) continue
      for (const part of line.split(/[\s,;]+/)) {
        const token = part.trim()
        if (!token) continue
        const canonical = extractCanonicalHost(token)
        if (!canonical) {
          if (!invalid.includes(token)) invalid.push(token)
          continue
        }
        if (siteHosts.has(canonical)) {
          if (!duplicates.includes(canonical)) duplicates.push(canonical)
          continue
        }
        if (!seen.has(canonical)) {
          seen.add(canonical)
          valid.push(canonical)
        }
      }
    }
    return { valid, invalid, duplicates }
  }

  function computeResolvedDomains() {
    const out = []
    const seen = new Set()
    const sel = new Set(state.draftSiteIds)
    for (const s of state.sitesData.sites || []) {
      if (s.host_valid && sel.has(Number(s.id)) && s.host) {
        const h = String(s.host).toLowerCase()
        if (!seen.has(h)) {
          seen.add(h)
          out.push(h)
        }
      }
    }
    for (const d of parseExtraDomains().valid) {
      if (!seen.has(d)) {
        seen.add(d)
        out.push(d)
      }
    }
    return out
  }

  function computeLiveHostsPreview() {
    if (!state.sitesDirty && state.statusData.hosts?.managed_block_preview) {
      return String(state.statusData.hosts.managed_block_preview)
    }
    const domains = computeResolvedDomains()
    const mode = state.statusData.ip_mode || state.form.ip_mode || 'ipv4'
    const ipv4 = String(state.statusData.active?.ipv4 || '').trim()
    const ipv6 = String(state.statusData.active?.ipv6 || '').trim()
    const lines = [
      MARKER_START,
      `# Updated: ${state.sitesDirty ? '预览（未保存变更）' : '实时预览'} | Mode: ${mode} | Domains: ${domains.length}`,
    ]
    if (domains.length === 0) {
      lines.push('# 尚未勾选站点或填写额外域名')
    } else {
      const needV4 = mode === 'ipv4' || mode === 'dual'
      const needV6 = mode === 'ipv6' || mode === 'dual'
      if (needV4 && !ipv4) lines.push('# 提示：完成 IPv4 测速后将替换 <BEST_IPV4>')
      if (needV6 && !ipv6) lines.push('# 提示：完成 IPv6 测速后将替换 <BEST_IPV6>')
      for (const dom of domains) {
        if (needV4) lines.push(`${ipv4 || '<BEST_IPV4>'} ${dom}`)
        if (needV6) lines.push(`${ipv6 || '<BEST_IPV6>'} ${dom}`)
      }
    }
    lines.push(MARKER_END)
    return lines.join('\n')
  }

  function computeLiveDockerExtraHosts() {
    if (!state.sitesDirty && Array.isArray(state.statusData.hosts?.docker_extra_hosts) && state.statusData.hosts.docker_extra_hosts.length > 0) {
      return state.statusData.hosts.docker_extra_hosts
    }
    const domains = computeResolvedDomains()
    const mode = state.statusData.ip_mode || state.form.ip_mode || 'ipv4'
    const ipv4 = String(state.statusData.active?.ipv4 || '').trim()
    const ipv6 = String(state.statusData.active?.ipv6 || '').trim()
    const lines = []
    for (const dom of domains) {
      if ((mode === 'ipv4' || mode === 'dual') && ipv4) lines.push(`${dom}:${ipv4}`)
      if ((mode === 'ipv6' || mode === 'dual') && ipv6) lines.push(`${dom}:${ipv6}`)
    }
    return lines
  }

  function stopPolling() {
    if (pollTimer !== null) {
      window.clearInterval(pollTimer)
      pollTimer = null
    }
  }

  function syncPolling(running) {
    if (running) {
      if (pollTimer === null) {
        pollTimer = window.setInterval(() => {
          void loadStatus(true)
        }, POLL_INTERVAL_MS)
      }
    } else {
      stopPolling()
    }
  }

  function openHostsFallbackModal(title, errorText, hostsObj) {
    const block = String(hostsObj?.managed_block_preview || computeLiveHostsPreview() || '')
    const docker = Array.isArray(hostsObj?.docker_extra_hosts) && hostsObj.docker_extra_hosts.length > 0
      ? hostsObj.docker_extra_hosts
      : computeLiveDockerExtraHosts()
    state.fallbackModal = { title, errorText: errorText || '', hostsBlock: block, dockerLines: docker }
    renderModals()
  }

  function renderHeaderAndKPI() {
    const s = state.statusData
    const running = isTaskRunning()
    const b = s.binary || {}
    const p = s.proxy || {}
    const a = s.active || {}
    const h = s.hosts || {}
    const t = s.targets || {}
    const m = primaryMetrics()

    let pillCls = 'neo-pill neo-pill-ok'
    let pillTxt = '运行就绪'
    let pulse = false
    if (running) {
      pillCls = 'neo-pill neo-pill-accent'
      const lbl = s.task?.kind === 'binary_update' ? '更新 CFST 中' : '测速中'
      const ph = s.task?.phase_label || s.task?.phase
      pillTxt = ph && ph !== 'idle' ? `${lbl} · ${ph}` : lbl
      pulse = true
    } else if (!b.installed) {
      pillCls = 'neo-pill neo-pill-warn'
      pillTxt = 'CFST 未安装'
    } else if (!s.enabled) {
      pillCls = 'neo-pill neo-pill-warn'
      pillTxt = '定时已停用'
    } else if (s.last_run?.status === 'failed' || s.task?.last_error) {
      pillCls = 'neo-pill neo-pill-err'
      pillTxt = '最近异常'
    }
    statusPillEl.className = pillCls
    statusDotEl.className = pulse ? 'neo-dot neo-dot-pulse' : 'neo-dot'
    statusPillTextEl.textContent = pillTxt

    if (running && s.task?.kind === 'binary_update') {
      binaryPillEl.className = 'neo-pill neo-mono neo-pill-accent'
      binaryPillEl.textContent = 'CFST 下载中...'
    } else if (!b.installed) {
      binaryPillEl.className = 'neo-pill neo-mono neo-pill-warn'
      binaryPillEl.textContent = `cfst 未安装 · ${b.os_arch || 'linux/amd64'}`
    } else if (b.update_available && b.latest_version) {
      binaryPillEl.className = 'neo-pill neo-mono neo-pill-accent'
      binaryPillEl.textContent = `${b.name || 'cfst'} ${b.version} → ${b.latest_version}`
    } else {
      binaryPillEl.className = 'neo-pill neo-mono neo-pill-ok'
      binaryPillEl.textContent = `${b.name || 'cfst'} ${b.version || '已安装'} · ${b.os_arch || ''}`
    }

    const routeTxt = p.download_route_summary || (p.neo_host_proxy_enabled ? 'Neo 代理' : '直连 GitHub')
    const hasDownloadProxy = Boolean(p.effective_github_proxy || p.effective_proxy_host_masked)
    if (hasDownloadProxy) {
      proxyPillEl.className = 'neo-pill neo-pill-info'
      proxyPillEl.textContent = `下载：${routeTxt}`
    } else if (p.neo_host_proxy_enabled) {
      proxyPillEl.className = 'neo-pill neo-pill-warn'
      proxyPillEl.textContent = 'API 经 Neo · 下载直连'
    } else {
      proxyPillEl.className = 'neo-pill'
      proxyPillEl.textContent = '代理：直连 GitHub'
    }
    proxyPillEl.title = `API: ${p.api_route_summary || '直连'} | 下载: ${routeTxt}`

    if (a.primary_ip) {
      const mPart = m ? `（${escHtml(fmtLatency(m.latency_ms))} · ${escHtml(fmtSpeed(m.speed_mbs))}）` : ''
      const runPart = s.last_run?.finished_at ? ` · 上次测速 ${escHtml(fmtTime(s.last_run.finished_at))}` : ''
      subLineEl.innerHTML = `当前优选 IP：<span class="neo-mono">${escHtml(a.primary_ip)}</span>${mPart} · 托管 ${escHtml(h.mapped_domain_count ?? 0)} / ${escHtml(h.target_domain_count ?? 0)} 域名${runPart}`
    } else {
      subLineEl.textContent = '尚未测速 · 请先确认 CFST 二进制已就绪，并在「优选站点 & Hosts 映射」勾选需要加速的站点'
    }

    btnRunTop.disabled = running || state.triggeringRun
    btnRunTop.textContent = running && s.task?.kind !== 'binary_update' ? '测速中...' : '立即测速'
    btnBinTop.disabled = running || state.updatingBinary
    btnBinTop.className = !b.installed || b.update_available ? 'neo-btn neo-btn-tonal' : 'neo-btn'
    btnBinTop.textContent = state.updatingBinary || (running && s.task?.kind === 'binary_update') ? '下载中...' : '下载 / 更新 CFST'

    const banners = []
    if (running) {
      const kindTitle = s.task?.kind === 'binary_update' ? 'CFST 下载更新中' : 'CloudflareST 测速运行中'
      const ph = s.task?.phase_label || s.task?.phase || '执行中'
      banners.push(`
        <div class="neo-inline-note" data-tone="info">
          <div class="neo-banner-row">
            <div class="neo-banner-main neo-tabular">
              <span class="neo-dot neo-dot-pulse"></span>
              <strong>${escHtml(kindTitle)}</strong>
              <span>${escHtml(ph)}</span>
              <span class="neo-badge neo-badge-accent">${escHtml(modeLabel(s.task?.ip_mode || s.ip_mode))}</span>
              <span class="neo-mono">已耗时 ${escHtml(s.task?.elapsed_sec ?? 0)}s</span>
            </div>
            <button type="button" class="neo-btn neo-btn-sm neo-btn-danger-soft" data-banner-act="cancel" ${state.cancellingRun ? 'disabled' : ''}>
              ${state.cancellingRun ? '取消中...' : '取消任务'}
            </button>
          </div>
        </div>
      `)
    } else if (!b.installed) {
      const dirHint = b.data_dir ? `离线环境也可手动放置到 <span class="neo-mono">${escHtml(b.data_dir)}</span>。` : ''
      const errHint = b.error ? ` <span style="color:var(--neo-err)">最近错误：${escHtml(b.error)}</span>` : ''
      banners.push(`
        <div class="neo-inline-note" data-tone="warn">
          <div class="neo-banner-row">
            <div class="neo-banner-main">
              <span>尚未检测到 <span class="neo-mono">cfst</span> 二进制文件（架构 <span class="neo-mono">${escHtml(b.os_arch || 'linux/amd64')}</span>）。下载路径：<strong>${escHtml(routeTxt)}</strong>（自动校验 SHA-256）。${dirHint}${errHint}</span>
            </div>
            <div class="neo-actions">
              <button type="button" class="neo-btn neo-btn-sm neo-btn-primary" data-banner-act="download" ${state.updatingBinary ? 'disabled' : ''}>
                立即下载 CFST
              </button>
              <button type="button" class="neo-btn neo-btn-sm" data-banner-act="config-proxy">
                配置下载加速
              </button>
            </div>
          </div>
        </div>
      `)
    }
    if (!running && s.task?.last_error && state.dismissedTaskError !== s.task.last_error) {
      banners.push(`
        <div class="neo-inline-note" data-tone="err">
          <div class="neo-banner-row">
            <div class="neo-banner-main">上次任务异常：${escHtml(s.task.last_error)}</div>
            <button type="button" class="neo-btn neo-btn-sm" data-banner-act="dismiss-err">知道了</button>
          </div>
        </div>
      `)
    }
    topBannersEl.innerHTML = banners.join('')

    const v4Len = (s.results_v4 || []).length
    const v6Len = (s.results_v6 || []).length
    tabOverviewCountEl.textContent = String(v4Len + v6Len)
    tabSitesCountEl.textContent = String(computeResolvedDomains().length)
    cntV4El.textContent = String(v4Len)
    cntV6El.textContent = String(v6Len)
    logTitleEl.textContent = `实时日志 · plugin:${s.plugin_id || DEFAULT_PLUGIN_ID}`

    let kpi1Hint = '点击右上角「立即测速」获取优选节点'
    if (s.ip_mode === 'dual' && a.ipv6) {
      kpi1Hint = `IPv6: ${a.ipv6}`
    } else if (s.last_run?.finished_at) {
      kpi1Hint = `上次 ${fmtTime(s.last_run.finished_at)}${m?.colo ? ` · ${m.colo}` : ''}`
    }
    const latPillCls = m ? (Number(m.latency_ms) <= 160 ? 'neo-pill neo-tabular neo-pill-ok' : 'neo-pill neo-tabular neo-pill-warn') : 'neo-pill neo-tabular'
    const hostsPillCls = !h.writable ? 'neo-pill neo-pill-err' : h.in_sync ? 'neo-pill neo-pill-ok' : 'neo-pill neo-pill-warn'
    const hostsPillTxt = !h.writable ? '只读' : h.in_sync ? '已同步' : '待同步'

    kpiGridEl.innerHTML = `
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>当前优选 IP</span>
          <span class="neo-pill ${a.primary_ip ? 'neo-pill-accent' : ''}">${escHtml(modeLabel(s.ip_mode))}</span>
        </div>
        <div class="neo-kpi-val neo-kpi-val-mono">${escHtml(a.primary_ip || '未测速')}</div>
        <div class="neo-kpi-hint neo-tabular">${escHtml(kpi1Hint)}</div>
      </div>
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>延迟与下载速度</span>
          <span class="${latPillCls}">${escHtml(m ? fmtLatency(m.latency_ms) : '--')}</span>
        </div>
        <div class="neo-kpi-val">${escHtml(m ? fmtSpeed(m.speed_mbs) : '--')}</div>
        <div class="neo-kpi-hint neo-tabular">丢包 ${escHtml(fmtLoss(m?.loss_rate))} · IPv4 ${escHtml(v4Len)} / IPv6 ${escHtml(v6Len)} 候选</div>
      </div>
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>托管 Hosts 域名</span>
          <span class="${hostsPillCls}">${escHtml(hostsPillTxt)}</span>
        </div>
        <div class="neo-kpi-val">${escHtml(h.mapped_domain_count ?? 0)} / ${escHtml(h.target_domain_count ?? 0)}</div>
        <div class="neo-kpi-hint neo-tabular">站点 ${escHtml(t.selected_site_count ?? 0)} · 自定义 ${escHtml(t.extra_domain_count ?? 0)} · ${escHtml(h.path || '/etc/hosts')}</div>
      </div>
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>CFST 与代理继承</span>
          <span class="neo-pill neo-mono ${b.sha256_verified ? 'neo-pill-ok' : ''}">${escHtml(b.os_arch || 'linux/amd64')}</span>
        </div>
        <div class="neo-kpi-val neo-kpi-val-mono">${escHtml(b.installed ? b.version || '已安装' : '未安装')}</div>
        <div class="neo-kpi-hint">${escHtml(routeTxt)} · 测速直连</div>
      </div>
    `
  }

  function renderOverview() {
    const s = state.statusData
    const list = state.candidateFamily === 'ipv6' ? s.results_v6 || [] : s.results_v4 || []
    for (const btn of familyBtns) {
      btn.classList.toggle('is-active', btn.dataset.family === state.candidateFamily)
    }
    btnReplayTop.disabled = state.applyingHosts || !hasActiveIPForMode()
    btnRefreshStatus.disabled = state.loadingStatus

    if (list.length === 0) {
      candidatesWellEl.innerHTML = `<div class="neo-empty">暂无 ${escHtml(state.candidateFamily.toUpperCase())} 候选测速结果，请点击右上角「立即测速」</div>`
    } else {
      const inSync = Boolean(s.hosts?.in_sync)
      candidatesWellEl.innerHTML = list
        .map((item, idx) => {
          const rank = item.rank || idx + 1
          const activeBadge = item.active ? '<span class="neo-badge neo-badge-ok">当前生效</span>' : ''
          const coloBadge = item.colo ? `<span class="neo-badge neo-badge-info neo-mono">${escHtml(item.colo)}</span>` : ''
          const speedCls = Number(item.speed_mbs) > 0 ? 'neo-speed-em' : ''
          const sentPart = Number(item.sent) > 0 ? `<span>收发：${escHtml(item.received)}/${escHtml(item.sent)}</span>` : ''
          const btnCls = item.active && inSync ? 'neo-btn neo-btn-sm' : 'neo-btn neo-btn-sm neo-btn-tonal'
          const btnLbl = item.active && inSync ? '重放 Hosts' : '设为优选并写 Hosts'
          return `
            <div class="neo-row">
              <div class="neo-row-main">
                <div class="neo-row-top">
                  <span class="neo-rank ${rank === 1 ? 'neo-rank-top' : ''}">#${escHtml(rank)}</span>
                  <span class="neo-row-name neo-mono neo-tabular">${escHtml(item.ip)}</span>
                  ${activeBadge}
                  ${coloBadge}
                </div>
                <div class="neo-row-meta">
                  <span>延迟：${escHtml(fmtLatency(item.latency_ms))}</span>
                  <span>丢包：${escHtml(fmtLoss(item.loss_rate))}</span>
                  <span class="${speedCls}">下载：${escHtml(fmtSpeed(item.speed_mbs))}</span>
                  ${sentPart}
                </div>
              </div>
              <button type="button" class="${btnCls}" data-apply-ip="${escHtml(item.ip)}" data-apply-family="${escHtml(state.candidateFamily)}" ${state.applyingHosts ? 'disabled' : ''}>
                ${escHtml(btnLbl)}
              </button>
            </div>
          `
        })
        .join('')
    }

    const hist = s.history || []
    historyCountEl.textContent = `${hist.length} 条记录`
    if (hist.length === 0) {
      historyBodyEl.innerHTML = '<div class="neo-empty">暂无测速历史记录</div>'
    } else {
      const rows = hist
        .map(run => {
          const stCls = run.status === 'success' ? 'neo-badge-ok' : run.status === 'cancelled' ? 'neo-badge-warn' : 'neo-badge-err'
          const stTxt = run.status === 'success' ? '成功' : run.status === 'cancelled' ? '已取消' : '失败'
          const hostsBadge = run.hosts_applied ? '<span class="neo-badge neo-badge-ok">已写 Hosts</span>' : ''
          const metaParts = []
          if (run.best_ipv4) metaParts.push(`<span class="neo-mono">v4: ${escHtml(run.best_ipv4)}</span>`)
          if (run.best_ipv6) metaParts.push(`<span class="neo-mono">v6: ${escHtml(run.best_ipv6)}</span>`)
          if (Number(run.best_latency_ms) > 0) metaParts.push(`<span>${escHtml(fmtLatency(run.best_latency_ms))}</span>`)
          if (Number(run.best_speed_mbs) > 0) metaParts.push(`<span>${escHtml(fmtSpeed(run.best_speed_mbs))}</span>`)
          if (Number(run.duration_ms) > 0) metaParts.push(`<span>耗时 ${escHtml((Number(run.duration_ms) / 1000).toFixed(1))}s</span>`)
          if (run.error) metaParts.push(`<span style="color:var(--neo-err)">${escHtml(run.error)}</span>`)
          return `
            <div class="neo-row">
              <div class="neo-row-main">
                <div class="neo-row-top">
                  <span class="neo-mono neo-tabular">${escHtml(fmtTime(run.finished_at || run.started_at))}</span>
                  <span class="neo-badge">${escHtml(triggerLabel(run.trigger))}</span>
                  <span class="neo-badge neo-badge-accent">${escHtml(modeLabel(run.ip_mode))}</span>
                  <span class="neo-badge ${stCls}">${escHtml(stTxt)}</span>
                  ${hostsBadge}
                </div>
                <div class="neo-row-meta">${metaParts.join('')}</div>
              </div>
            </div>
          `
        })
        .join('')
      historyBodyEl.innerHTML = `<div class="neo-well">${rows}</div>`
    }

    const b = s.binary || {}
    const p = s.proxy || {}
    const shaBadge = b.sha256_verified ? ' <span class="neo-badge neo-badge-ok">SHA-256</span>' : ''
    const pathLine = b.binary_path
      ? `<div class="neo-kv-line"><span class="neo-kv-key">程序路径</span><span class="neo-kv-val neo-mono">${escHtml(b.binary_path)}</span></div>`
      : ''
    const binErrLine = b.error
      ? `<div class="neo-kv-line"><span class="neo-kv-key">最近 CFST 错误</span><span class="neo-kv-val" style="color:var(--neo-err)">${escHtml(b.error)}</span></div>`
      : ''
    envWellEl.innerHTML = `
      <div class="neo-kv-line">
        <span class="neo-kv-key">CFST 二进制</span>
        <span class="neo-kv-val neo-mono">${escHtml(b.installed ? `${b.name || 'cfst'} ${b.version || ''}` : '未安装')}${shaBadge}</span>
      </div>
      ${pathLine}
      ${binErrLine}
      <div class="neo-kv-line">
        <span class="neo-kv-key">IP 数据集</span>
        <span class="neo-kv-val neo-tabular">IPv4 ${escHtml(b.ip_v4_lines ?? 0)} 段 · IPv6 ${escHtml(b.ip_v6_lines ?? 0)} 段</span>
      </div>
      <div class="neo-kv-line">
        <span class="neo-kv-key">Neo 全局代理 / API</span>
        <span class="neo-kv-val">${escHtml(p.neo_host_proxy_enabled ? '已启用' : '未启用')} · ${escHtml(p.api_route_summary || '直连')}</span>
      </div>
      <div class="neo-kv-line">
        <span class="neo-kv-key">二进制下载路由</span>
        <span class="neo-kv-val neo-mono">${escHtml(p.download_route_summary || '直连 GitHub')}</span>
      </div>
      <div class="neo-kv-line">
        <span class="neo-kv-key">测速隔离策略</span>
        <span class="neo-kv-val">强制清除代理环境变量，直连测速</span>
      </div>
    `

    const logs = s.logs || []
    if (logs.length === 0) {
      logWellEl.innerHTML = '<div class="neo-empty">暂无日志</div>'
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
      if (isTaskRunning()) {
        logWellEl.scrollTop = logWellEl.scrollHeight
      }
    }
  }

  function renderSitesAndHosts() {
    const h = state.statusData.hosts || {}
    const sd = state.sitesData
    const allSites = sd.sites || []
    const sel = new Set(state.draftSiteIds)
    const parsedExtra = parseExtraDomains()
    const resolved = computeResolvedDomains()
    const validCount = allSites.filter(s => s.host_valid).length
    const invalidCount = allSites.length - validCount
    const hasCF = allSites.some(s => s.cf_detected === true)

    tabSitesCountEl.textContent = String(resolved.length)

    const isDockerInternal = Boolean(h.in_docker && !h.external_hosts_mounted)
    const targetPrefix = isDockerInternal ? 'Docker 容器内部 Hosts 文件' : '目标 Hosts 文件'
    let diagTone = 'info'
    let diagHtml = ''
    if (!h.writable) {
      diagTone = 'err'
      diagHtml = `
        <div class="neo-banner-row">
          <div class="neo-banner-main">
            ${targetPrefix} <span class="neo-mono">${escHtml(h.path || '/etc/hosts')}</span> 当前不可写（${escHtml(h.error || '权限不足或容器只读挂载')}）。请检查容器挂载权限，或点击右侧复制 Hosts / Docker extra_hosts 片段。
          </div>
          <button type="button" class="neo-btn neo-btn-sm neo-btn-tonal" data-diag-act="fallback">复制 Hosts / Docker 指引</button>
        </div>
      `
    } else if (state.sitesDirty) {
      diagTone = 'warn'
      diagHtml = '当前有未保存的站点/域名绑定变更，请点击下方「保存站点绑定」、「仅重放当前最优 IP 到 Hosts」或「立即测速并更新 Hosts」。'
    } else if (!h.in_sync) {
      diagTone = 'warn'
      diagHtml = `${targetPrefix} <span class="neo-mono">${escHtml(h.path || '/etc/hosts')}</span> 与当前优选 IP 或勾选站点存在差异，建议点击「仅重放当前最优 IP 到 Hosts」立即同步。`
    } else if (h.managed_active) {
      diagTone = 'ok'
      const ts = h.last_applied_at ? ` · 上次写入 ${escHtml(fmtTime(h.last_applied_at))}` : ''
      const restartHint = isDockerInternal ? '（容器重启后启动自动回写）' : ''
      diagHtml = `${targetPrefix} <span class="neo-mono">${escHtml(h.path || '/etc/hosts')}</span> 可写且已同步${restartHint} · 当前托管 ${escHtml(h.mapped_domain_count ?? 0)} 个域名${ts}。`
    } else {
      diagTone = 'info'
      diagHtml = `${targetPrefix} <span class="neo-mono">${escHtml(h.path || '/etc/hosts')}</span> 可写 · 尚未写入托管区块。勾选需要加速的站点即可一键生成映射。`
    }

    const diagBlocks = [`<div class="neo-inline-note" data-tone="${diagTone}">${diagHtml}</div>`]
    if (h.writable && isDockerInternal) {
      const noteText = h.scope_note || '当前运行于 Docker 容器内且未挂载外部宿主机 hosts：优选 IP 优先写入容器内部 /etc/hosts 立即对 MoviePilot 生效（容器重启后插件启动将自动回写）；如需同步至宿主机或其他容器，请挂载宿主机 hosts 或使用 Docker extra_hosts。'
      diagBlocks.push(`
        <div class="neo-inline-note" data-tone="info">
          <div class="neo-banner-row">
            <div class="neo-banner-main">${escHtml(noteText)}</div>
            <button type="button" class="neo-btn neo-btn-sm" data-diag-act="docker-guide">Docker extra_hosts 指引</button>
          </div>
        </div>
      `)
    } else if (h.writable && h.in_docker && h.external_hosts_mounted && h.scope_note) {
      diagBlocks.push(`<div class="neo-inline-note" data-tone="ok">${escHtml(h.scope_note)}</div>`)
    }
    hostsDiagEl.innerHTML = `<div class="neo-stack" style="gap:8px">${diagBlocks.join('')}</div>`

    const notices = []
    if (sd.site_source_ok === false) {
      notices.push(`
        <div class="neo-inline-note" data-tone="warn">
          <div class="neo-banner-row">
            <div class="neo-banner-main">读取 Neo 站点管理列表失败：${escHtml(sd.site_source_error || '请检查 site:read 权限')}（您仍可使用下方「额外自定义域名」）</div>
            <button type="button" class="neo-btn neo-btn-sm" data-notice-act="retry-sites">重试</button>
          </div>
        </div>
      `)
    }
    if (Array.isArray(sd.orphaned_site_ids) && sd.orphaned_site_ids.length > 0) {
      notices.push(`<div class="neo-inline-note" data-tone="warn">检测到 ${escHtml(sd.orphaned_site_ids.length)} 个已从 Neo 站点管理移除的历史绑定站点，重新保存绑定后将自动清理。</div>`)
    }
    sitesNoticesEl.innerHTML = notices.join('')

    btnProbeSites.disabled = state.probingSites || state.loadingSites
    btnProbeSites.textContent = state.probingSites ? '探测中...' : '检测 CF 站点'
    btnRefreshSites.disabled = state.loadingSites
    btnSelCF.disabled = !hasCF
    btnSelCF.title = hasCF ? '快速选中所有检测为 Cloudflare CDN 的站点' : '请先点击「检测 CF 站点」'

    siteSelSummaryEl.textContent = `已选 ${state.draftSiteIds.length} / ${validCount} 有效站点${invalidCount > 0 ? ` · ${invalidCount} 不可绑定` : ''}`
    extraCountEl.textContent = `${parsedExtra.valid.length} 个域名`

    const extraNotes = []
    if (parsedExtra.invalid.length > 0) {
      extraNotes.push(`<div class="neo-inline-note" data-tone="warn">以下条目格式无效或为 IP 地址，保存时将被跳过：<span class="neo-mono">${escHtml(parsedExtra.invalid.join(', '))}</span></div>`)
    }
    if (parsedExtra.duplicates.length > 0) {
      extraNotes.push(`<div class="neo-help">已自动去重（上方已勾选站点包含）：<span class="neo-mono">${escHtml(parsedExtra.duplicates.join(', '))}</span></div>`)
    }
    extraValidationEl.innerHTML = extraNotes.join('')

    const kw = state.siteSearch.trim().toLowerCase()
    const filtered = allSites.filter(site => {
      if (kw) {
        const hay = `${site.name || ''} ${site.domain || ''} ${site.host || ''}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      if (state.siteFilter === 'selected') return sel.has(Number(site.id))
      if (state.siteFilter === 'enabled') return Boolean(site.enabled)
      if (state.siteFilter === 'cf') return site.cf_detected === true
      if (state.siteFilter === 'mapped') return site.hosts_status === 'synced' || site.hosts_status === 'stale'
      if (state.siteFilter === 'invalid') return !site.host_valid
      return true
    })

    if (state.loadingSites && allSites.length === 0) {
      sitesWellEl.innerHTML = '<div class="neo-empty">正在从 Neo 站点管理读取站点列表...</div>'
    } else if (filtered.length === 0) {
      sitesWellEl.innerHTML = '<div class="neo-empty">暂无匹配的站点记录；可在 Neo「站点管理」添加站点，或在下方添加额外自定义域名</div>'
    } else {
      sitesWellEl.innerHTML = filtered
        .map(site => {
          const id = Number(site.id)
          const checked = sel.has(id)
          const st = hostsStatusInfo(site.hosts_status)
          const pubBadge = site.public ? '<span class="neo-badge">公开</span>' : ''
          const rssBadge = site.rss ? '<span class="neo-badge">RSS</span>' : ''
          const cfBadge = site.cf_detected === true
            ? '<span class="neo-badge neo-badge-accent">Cloudflare</span>'
            : site.cf_detected === false
              ? '<span class="neo-badge">非 CF</span>'
              : ''
          const v4Meta = site.applied_ipv4 ? `<span class="neo-mono">v4: ${escHtml(site.applied_ipv4)}</span>` : ''
          const v6Meta = site.applied_ipv6 ? `<span class="neo-mono">v6: ${escHtml(site.applied_ipv6)}</span>` : ''
          const invalidMeta = !site.host_valid
            ? `<span style="color:var(--neo-err)">${escHtml(site.invalid_reason || '域名无效或为 IP 地址，无法写入 Hosts')}</span>`
            : ''
          return `
            <label class="neo-row ${site.host_valid ? 'neo-row-clickable' : 'neo-row-disabled'}">
              <div class="neo-site-left">
                <input type="checkbox" class="neo-check" data-site-id="${escHtml(id)}" ${checked ? 'checked' : ''} ${site.host_valid ? '' : 'disabled'} />
                <div class="neo-row-main">
                  <div class="neo-row-top">
                    <span class="neo-row-name">${escHtml(site.name || `站点 #${id}`)}</span>
                    <span class="neo-badge ${site.enabled ? 'neo-badge-ok' : ''}">${site.enabled ? '启用' : '停用'}</span>
                    ${pubBadge}${rssBadge}${cfBadge}
                    <span class="neo-badge ${st.cls}">${escHtml(st.text)}</span>
                  </div>
                  <div class="neo-row-meta">
                    <span class="neo-mono">${escHtml(site.host || site.domain || '未填写域名')}</span>
                    ${v4Meta}${v6Meta}${invalidMeta}
                  </div>
                </div>
              </div>
            </label>
          `
        })
        .join('')
    }

    dirtyBadgeEl.style.display = state.sitesDirty ? '' : 'none'
    hostsPreviewEl.textContent = computeLiveHostsPreview()

    const running = isTaskRunning()
    btnRunUpdateHosts.disabled = running || state.triggeringRun || state.savingBindings
    btnRunUpdateHosts.textContent = running ? '任务运行中...' : '立即测速并更新 Hosts'
    btnReplayHosts.disabled = state.applyingHosts || state.savingBindings || !hasActiveIPForMode() || resolved.length === 0
    btnReplayHosts.textContent = state.applyingHosts || state.savingBindings ? '写入中...' : '仅重放当前最优 IP 到 Hosts'
    btnSaveBindings.disabled = state.savingBindings
    btnSaveBindings.textContent = state.savingBindings ? '保存中...' : '保存站点绑定'
    btnRestoreHosts.disabled = state.restoringHosts || !h.has_backup
    btnClearHosts.disabled = state.clearingHosts || !h.managed_active
  }

  function renderConfigDynamic() {
    const p = state.statusData.proxy || {}
    const ghSrc = sourceLabel(p.github_proxy_source)
    const phSrc = sourceLabel(p.proxy_host_source)
    cfgProxyDiagEl.innerHTML = `
      <div class="neo-kv-line">
        <span class="neo-kv-key">Neo 全局代理 (metadata:read)</span>
        <span class="neo-kv-val"><span class="neo-badge ${p.neo_host_proxy_enabled ? 'neo-badge-ok' : ''}">${p.neo_host_proxy_enabled ? '已开启' : '未开启'}</span></span>
      </div>
      <div class="neo-kv-line">
        <span class="neo-kv-key">GitHub Releases API 路由</span>
        <span class="neo-kv-val">${escHtml(p.api_route_summary || '直连 GitHub API')}</span>
      </div>
      <div class="neo-kv-line">
        <span class="neo-kv-key">CFST 二进制下载路由</span>
        <span class="neo-kv-val neo-mono">${escHtml(p.download_route_summary || '直连 GitHub')}</span>
      </div>
      <div class="neo-kv-line">
        <span class="neo-kv-key">生效 github_proxy</span>
        <span class="neo-kv-val neo-mono">${escHtml(p.effective_github_proxy || '未配置')}${ghSrc ? ` <span class="neo-badge">${escHtml(ghSrc)}</span>` : ''}</span>
      </div>
      <div class="neo-kv-line">
        <span class="neo-kv-key">生效 proxy_host（已脱敏）</span>
        <span class="neo-kv-val neo-mono">${escHtml(p.effective_proxy_host_masked || '未配置')}${phSrc ? ` <span class="neo-badge">${escHtml(phSrc)}</span>` : ''}</span>
      </div>
      <div class="neo-kv-line">
        <span class="neo-kv-key">默认策略</span>
        <span class="neo-kv-val">优先使用系统环境变量，可选填写下方下载加速兜底；测速子进程始终强制直连</span>
      </div>
    `

    updateDlFallbackBadge()
    if (!state.dlFallbackAutoOpened && (hasDlFallbackConfigured() || state.statusData.binary?.error)) {
      cfgDlFallbackDetailsEl.open = true
      state.dlFallbackAutoOpened = true
    }

    const running = isTaskRunning()
    btnSaveCfg.disabled = state.savingConfig
    btnSaveCfg.textContent = state.savingConfig ? '保存中...' : '保存配置'
    btnSaveRun.disabled = state.savingConfig || running
    btnSaveRun.textContent = state.savingConfig ? '保存中...' : '保存并立即测速'

    if (!state.configFeedback) {
      cfgFeedbackEl.innerHTML = ''
    } else {
      cfgFeedbackEl.innerHTML = `<div class="neo-inline-note" data-tone="${state.configFeedback.ok ? 'ok' : 'err'}">${escHtml(state.configFeedback.text)}</div>`
    }
  }

  function syncFormInputsFromState() {
    const f = state.form
    cfgEnabledEl.checked = Boolean(f.enabled)
    cfgAutoHostsEl.checked = Boolean(f.auto_update_hosts)
    cfgCronEl.value = f.cron
    cfgNotifyEl.checked = Boolean(f.notify)
    cfgIpModeEl.value = f.ip_mode
    cfgTestUrlEl.value = f.test_url
    cfgThreadsEl.value = String(f.test_threads)
    cfgPingTimesEl.value = String(f.ping_times)
    cfgPortEl.value = String(f.test_port)
    cfgMaxLatEl.value = String(f.max_latency_ms)
    cfgMaxLossEl.value = String(f.max_loss_rate)
    cfgMinSpeedEl.value = String(f.min_speed_mbs)
    cfgDlCountEl.value = String(f.download_count)
    cfgDlTimeEl.value = String(f.download_time)
    cfgTimeoutEl.value = String(f.timeout_seconds)
    cfgDisableDlEl.checked = Boolean(f.disable_download)
    cfgHttpingEl.checked = Boolean(f.httping)
    cfgAllipEl.checked = Boolean(f.all_ip)
    cfgColoEl.value = f.cf_colo
    cfgExtraArgsEl.value = f.additional_args
    cfgHostsPathEl.value = f.hosts_path
    cfgDlGhProxyEl.value = f.download_github_proxy
    cfgDlProxyHostEl.value = f.download_proxy_host
  }

  function hasDlFallbackConfigured() {
    return Boolean(String(state.form.download_github_proxy || '').trim() || String(state.form.download_proxy_host || '').trim())
  }

  function updateDlFallbackBadge() {
    const hasDlFallback = hasDlFallbackConfigured()
    cfgDlFallbackBadgeEl.textContent = hasDlFallback ? '已配置兜底' : '默认留空'
    cfgDlFallbackBadgeEl.className = hasDlFallback ? 'neo-badge neo-badge-info' : 'neo-badge'
  }

  function renderModals() {
    if (state.confirmModal === 'clear') {
      const p = state.statusData.hosts?.path || '/etc/hosts'
      modalHostEl.innerHTML = `
        <div class="neo-modal-mask" data-modal-backdrop="confirm">
          <div class="neo-modal neo-modal-sm">
            <div class="neo-modal-head">
              <h3 class="neo-modal-title">确认清理托管 Hosts 条目</h3>
              <button type="button" class="neo-btn neo-btn-sm" data-modal-close="confirm">取消</button>
            </div>
            <p class="neo-sec-desc">此操作仅移除 <span class="neo-mono">${escHtml(p)}</span> 中位于 <span class="neo-mono">CloudflareSpeedTest START/END</span> 标记区间内的映射条目，不会改动文件内其他内容。</p>
            <div class="neo-actions" style="justify-content:flex-end">
              <button type="button" class="neo-btn" data-modal-close="confirm">取消</button>
              <button type="button" class="neo-btn neo-btn-danger-soft" data-modal-act="do-clear" ${state.clearingHosts ? 'disabled' : ''}>${state.clearingHosts ? '清理中...' : '确认清理'}</button>
            </div>
          </div>
        </div>
      `
      return
    }
    if (state.confirmModal === 'restore') {
      const p = state.statusData.hosts?.path || '/etc/hosts'
      modalHostEl.innerHTML = `
        <div class="neo-modal-mask" data-modal-backdrop="confirm">
          <div class="neo-modal neo-modal-sm">
            <div class="neo-modal-head">
              <h3 class="neo-modal-title">确认从备份恢复 Hosts</h3>
              <button type="button" class="neo-btn neo-btn-sm" data-modal-close="confirm">取消</button>
            </div>
            <p class="neo-sec-desc">将使用插件上次写入前自动生成的 <span class="neo-mono">.bak</span> 备份覆盖恢复 <span class="neo-mono">${escHtml(p)}</span>，确定继续？</p>
            <div class="neo-actions" style="justify-content:flex-end">
              <button type="button" class="neo-btn" data-modal-close="confirm">取消</button>
              <button type="button" class="neo-btn neo-btn-primary" data-modal-act="do-restore" ${state.restoringHosts ? 'disabled' : ''}>${state.restoringHosts ? '恢复中...' : '确认恢复备份'}</button>
            </div>
          </div>
        </div>
      `
      return
    }
    if (state.fallbackModal) {
      const fm = state.fallbackModal
      const errBlock = fm.errorText ? `<div class="neo-inline-note" data-tone="warn">${escHtml(fm.errorText)}</div>` : ''
      const dockerYaml = formatDockerYaml(fm.dockerLines)
      modalHostEl.innerHTML = `
        <div class="neo-modal-mask" data-modal-backdrop="fallback">
          <div class="neo-modal">
            <div class="neo-modal-head">
              <h3 class="neo-modal-title">${escHtml(fm.title)}</h3>
              <button type="button" class="neo-btn neo-btn-sm" data-modal-close="fallback">关闭</button>
            </div>
            ${errBlock}
            <div class="neo-sec-head">
              <strong class="neo-mono">/etc/hosts 托管区块</strong>
              <button type="button" class="neo-btn neo-btn-sm neo-btn-primary" data-modal-act="copy-hosts-modal">复制 Hosts 片段</button>
            </div>
            <pre class="neo-pre">${escHtml(fm.hostsBlock)}</pre>
            <div class="neo-sec-head">
              <strong class="neo-mono">Docker Compose extra_hosts 格式</strong>
              <button type="button" class="neo-btn neo-btn-sm neo-btn-tonal" data-modal-act="copy-docker-modal">复制 Docker YAML</button>
            </div>
            <pre class="neo-pre">${escHtml(dockerYaml)}</pre>
          </div>
        </div>
      `
      return
    }
    modalHostEl.innerHTML = ''
  }

  function renderAllDynamic() {
    renderHeaderAndKPI()
    renderOverview()
    renderSitesAndHosts()
    renderConfigDynamic()
  }

  function switchTab(next) {
    state.activeTab = next
    for (const btn of tabBtns) btn.classList.toggle('is-active', btn.dataset.tab === next)
    for (const [k, el] of Object.entries(panels)) {
      if (el) el.style.display = k === next ? '' : 'none'
    }
  }

  async function loadStatus(silent = false) {
    if (!silent) {
      state.loadingStatus = true
      renderHeaderAndKPI()
    }
    try {
      const res = await bridge.fetchJSON('/status')
      if (res?.data) {
        const prevRunning = wasTaskRunning
        state.statusData = res.data
        const nowRunning = Boolean(res.data.task?.running)
        wasTaskRunning = nowRunning
        syncPolling(nowRunning)

        if (res.data.ip_mode === 'ipv6' && (!res.data.results_v4 || res.data.results_v4.length === 0)) {
          state.candidateFamily = 'ipv6'
        }
        if (prevRunning && !nowRunning) {
          if (res.data.task?.last_error) bridge.toast('error', res.data.task.last_error)
          else if (res.data.task?.kind === 'binary_update') bridge.toast('success', `CFST 核心已就绪：${res.data.binary?.version || '已安装'}`)
          else if (res.data.last_run?.status === 'success') bridge.toast('success', `优选完成：${res.data.active?.primary_ip || '已更新'}`)
          else bridge.toast('info', '后台任务已结束')
          void loadSites(false)
        }
      }
    } catch (err) {
      if (!silent) bridge.toast('error', err?.message || '获取状态失败')
    } finally {
      if (!silent) state.loadingStatus = false
      renderAllDynamic()
    }
  }

  async function loadSites(forceRefresh = false) {
    state.loadingSites = true
    renderSitesAndHosts()
    try {
      const res = await bridge.fetchJSON(forceRefresh ? '/sites?refresh=1' : '/sites')
      if (res?.data) {
        state.sitesData = res.data
        if (!state.sitesDirty || forceRefresh) {
          state.draftSiteIds = (res.data.sites || []).filter(s => s.selected && s.host_valid).map(s => Number(s.id))
          const extras = Array.isArray(res.data.extra_domains) ? res.data.extra_domains : []
          state.draftExtraText = extras.join('\n')
          extraTextareaEl.value = state.draftExtraText
          state.sitesDirty = false
          if (extras.length > 0 || res.data.site_source_ok === false || (res.data.sites || []).length === 0) {
            extraDetailsEl.open = true
          }
        }
      }
    } catch (err) {
      bridge.toast('error', err?.message || '加载站点列表失败')
    } finally {
      state.loadingSites = false
      renderSitesAndHosts()
      renderHeaderAndKPI()
    }
  }

  async function loadConfig() {
    try {
      const res = await bridge.fetchJSON('/config')
      const c = res?.data
      if (!c) return
      state.form = {
        enabled: Boolean(c.enabled),
        cron: String(c.cron || '0 4 * * *'),
        notify: c.notify !== undefined ? Boolean(c.notify) : true,
        auto_update_hosts: c.auto_update_hosts !== undefined ? Boolean(c.auto_update_hosts) : true,
        hosts_path: String(c.hosts_path || ''),
        ip_mode: c.ip_mode === 'ipv6' || c.ip_mode === 'dual' ? c.ip_mode : 'ipv4',
        disable_download: Boolean(c.disable_download),
        test_threads: Number(c.test_threads ?? 200),
        ping_times: Number(c.ping_times ?? 4),
        download_count: Number(c.download_count ?? 5),
        download_time: Number(c.download_time ?? 10),
        test_port: Number(c.test_port ?? 443),
        test_url: String(c.test_url || ''),
        httping: Boolean(c.httping),
        cf_colo: String(c.cf_colo || ''),
        max_latency_ms: Number(c.max_latency_ms ?? 300),
        max_loss_rate: Number(c.max_loss_rate ?? 0.25),
        min_speed_mbs: Number(c.min_speed_mbs ?? 0),
        all_ip: Boolean(c.all_ip),
        timeout_seconds: Number(c.timeout_seconds ?? 180),
        additional_args: String(c.additional_args || ''),
        download_github_proxy: String(c.download_github_proxy || ''),
        download_proxy_host: String(c.download_proxy_host || ''),
      }
      syncFormInputsFromState()
      renderConfigDynamic()
    } catch {
      // Silent before initial config initialization
    }
  }

  async function probeSites() {
    state.probingSites = true
    renderSitesAndHosts()
    try {
      const res = await bridge.fetchJSON('/sites/probe', { method: 'POST', body: { site_ids: [] } })
      if (!res?.success) {
        bridge.toast('error', res?.message || '检测 CF 站点失败')
        return
      }
      bridge.toast('success', res.message || `已探测 ${res.data?.probed ?? 0} 个站点，发现 ${res.data?.cloudflare_count ?? 0} 个 Cloudflare 站点`)
      await loadSites(false)
    } catch (err) {
      bridge.toast('error', err?.message || '检测 CF 站点失败')
    } finally {
      state.probingSites = false
      renderSitesAndHosts()
    }
  }

  async function saveBindings(applyNow) {
    state.savingBindings = true
    renderSitesAndHosts()
    try {
      const res = await bridge.fetchJSON('/sites/bindings', {
        method: 'POST',
        body: {
          selected_site_ids: state.draftSiteIds,
          extra_domains: parseExtraDomains().valid,
          apply_now: Boolean(applyNow),
        },
      })
      if (!res?.success) {
        bridge.toast('error', res?.message || '保存绑定失败')
        if (applyNow && shouldOpenHostsFallback(res?.data?.hosts)) {
          openHostsFallbackModal('Hosts 写入受限 · 请手动复制', res?.message || '写入 Hosts 失败', res.data.hosts)
        }
        return false
      }
      const skipped = Array.isArray(res.data?.invalid_extra_domains) ? res.data.invalid_extra_domains : []
      if (skipped.length > 0) bridge.toast('warning', `已保存绑定，已跳过无效域名：${skipped.join(', ')}`)
      else bridge.toast('success', res.message || (applyNow ? '已保存绑定并更新 Hosts' : '站点绑定已保存'))
      state.sitesDirty = false
      await Promise.all([loadStatus(true), loadSites(false)])
      return true
    } catch (err) {
      bridge.toast('error', err?.message || '保存绑定失败')
      if (applyNow && shouldOpenHostsFallback(err?.payload?.data?.hosts)) {
        openHostsFallbackModal('Hosts 写入受限 · 请手动复制', err.message, err.payload.data.hosts)
      }
      return false
    } finally {
      state.savingBindings = false
      renderSitesAndHosts()
    }
  }

  async function applyHosts(payload = {}) {
    state.applyingHosts = true
    renderOverview()
    renderSitesAndHosts()
    try {
      const res = await bridge.fetchJSON('/hosts/apply', { method: 'POST', body: payload })
      if (!res?.success) {
        bridge.toast('error', res?.message || '写入 Hosts 失败')
        if (shouldOpenHostsFallback(res?.data?.hosts)) {
          openHostsFallbackModal('Hosts 写入受限 · 手动复制与 Docker 指引', res?.message || '无法写入目标 Hosts 文件', res.data.hosts)
        }
        return
      }
      bridge.toast('success', res.message || 'Hosts 托管区块已更新')
      await Promise.all([loadStatus(true), loadSites(false)])
    } catch (err) {
      bridge.toast('error', err?.message || '写入 Hosts 失败')
      if (shouldOpenHostsFallback(err?.payload?.data?.hosts)) {
        openHostsFallbackModal('Hosts 写入受限 · 手动复制与 Docker 指引', err.message, err.payload.data.hosts)
      }
    } finally {
      state.applyingHosts = false
      renderOverview()
      renderSitesAndHosts()
    }
  }

  async function runSpeedtest(applyHostsAfter, saveDirtyFirst = false) {
    if (saveDirtyFirst && state.sitesDirty) {
      const ok = await saveBindings(false)
      if (!ok) return
    }
    state.triggeringRun = true
    renderHeaderAndKPI()
    renderSitesAndHosts()
    try {
      const body = { async: true }
      if (applyHostsAfter !== undefined) body.apply_hosts = Boolean(applyHostsAfter)
      const res = await bridge.fetchJSON('/speedtest/run', { method: 'POST', body })
      if (!res?.success) {
        bridge.toast('error', res?.message || '启动测速失败')
        return
      }
      state.dismissedTaskError = ''
      bridge.toast('info', res.message || 'CloudflareST 测速任务已启动')
      if (res.data?.started || res.data?.running) {
        wasTaskRunning = true
        syncPolling(true)
      }
      await loadStatus(true)
    } catch (err) {
      bridge.toast(err?.status === 409 ? 'warning' : 'error', err?.message || '启动测速失败')
      if (err?.status === 409) {
        wasTaskRunning = true
        syncPolling(true)
        await loadStatus(true)
      }
    } finally {
      state.triggeringRun = false
      renderHeaderAndKPI()
      renderSitesAndHosts()
    }
  }

  async function cancelTask() {
    state.cancellingRun = true
    renderHeaderAndKPI()
    try {
      const res = await bridge.fetchJSON('/speedtest/cancel', { method: 'POST', body: {} })
      bridge.toast(res?.success ? 'info' : 'error', res?.message || '已发送取消信号')
      await loadStatus(true)
    } catch (err) {
      bridge.toast('error', err?.message || '取消任务失败')
    } finally {
      state.cancellingRun = false
      renderHeaderAndKPI()
    }
  }

  async function updateBinary() {
    state.updatingBinary = true
    renderHeaderAndKPI()
    try {
      const res = await bridge.fetchJSON('/binary/update', {
        method: 'POST',
        body: { action: 'install', async: true },
      })
      if (!res?.success) {
        bridge.toast('error', res?.message || 'CFST 下载更新失败')
        return
      }
      if (res.data?.started) {
        bridge.toast('info', res.message || 'CFST 下载任务已启动')
        wasTaskRunning = true
        syncPolling(true)
      } else {
        bridge.toast('success', res.message || 'CFST 核心已就绪')
      }
      await loadStatus(true)
    } catch (err) {
      bridge.toast(err?.status === 409 ? 'warning' : 'error', err?.message || 'CFST 更新请求失败')
      if (err?.status === 409) {
        wasTaskRunning = true
        syncPolling(true)
        await loadStatus(true)
      }
    } finally {
      state.updatingBinary = false
      renderHeaderAndKPI()
    }
  }

  async function doClearHosts() {
    state.clearingHosts = true
    renderModals()
    try {
      const res = await bridge.fetchJSON('/hosts/clear', { method: 'POST', body: {} })
      if (!res?.success) {
        bridge.toast('error', res?.message || '清理 Hosts 失败')
        return
      }
      state.confirmModal = null
      bridge.toast('success', res.message || '已清理 CloudflareSpeedTest 托管条目')
      await Promise.all([loadStatus(true), loadSites(false)])
    } catch (err) {
      bridge.toast('error', err?.message || '清理 Hosts 失败')
    } finally {
      state.clearingHosts = false
      renderModals()
      renderSitesAndHosts()
    }
  }

  async function doRestoreHosts() {
    state.restoringHosts = true
    renderModals()
    try {
      const res = await bridge.fetchJSON('/hosts/restore', { method: 'POST', body: {} })
      if (!res?.success) {
        bridge.toast('error', res?.message || '恢复备份失败')
        return
      }
      state.confirmModal = null
      bridge.toast('success', res.message || '已从备份恢复 Hosts 文件')
      await Promise.all([loadStatus(true), loadSites(false)])
    } catch (err) {
      bridge.toast('error', err?.message || '恢复备份失败')
    } finally {
      state.restoringHosts = false
      renderModals()
      renderSitesAndHosts()
    }
  }

  async function saveConfig(runAfter) {
    state.savingConfig = true
    state.configFeedback = null
    renderConfigDynamic()
    try {
      const payload = {
        enabled: state.form.enabled,
        cron: String(state.form.cron || '').trim() || '0 4 * * *',
        notify: state.form.notify,
        auto_update_hosts: state.form.auto_update_hosts,
        hosts_path: String(state.form.hosts_path || '').trim(),
        ip_mode: state.form.ip_mode,
        disable_download: state.form.disable_download,
        test_threads: Number(state.form.test_threads),
        ping_times: Number(state.form.ping_times),
        download_count: Number(state.form.download_count),
        download_time: Number(state.form.download_time),
        test_port: Number(state.form.test_port),
        test_url: String(state.form.test_url || '').trim(),
        httping: state.form.httping,
        cf_colo: String(state.form.cf_colo || '').trim(),
        max_latency_ms: Number(state.form.max_latency_ms),
        max_loss_rate: Number(state.form.max_loss_rate),
        min_speed_mbs: Number(state.form.min_speed_mbs),
        all_ip: state.form.all_ip,
        timeout_seconds: Number(state.form.timeout_seconds),
        additional_args: String(state.form.additional_args || '').trim(),
        download_github_proxy: String(state.form.download_github_proxy || '').trim(),
        download_proxy_host: String(state.form.download_proxy_host || '').trim(),
      }

      const res = await bridge.fetchJSON('/config', { method: 'POST', body: payload })
      if (!res?.success) {
        state.configFeedback = { ok: false, text: res?.message || '保存配置失败' }
        bridge.toast('error', res?.message || '保存配置失败')
        return
      }
      state.configFeedback = { ok: true, text: res.message || '配置已保存并热生效' }
      bridge.toast('success', res.message || '配置已保存')
      await Promise.all([loadConfig(), loadStatus(true)])
      if (runAfter) {
        switchTab('overview')
        await runSpeedtest(state.form.auto_update_hosts)
      }
    } catch (err) {
      state.configFeedback = { ok: false, text: err?.message || '保存配置失败' }
      bridge.toast('error', err?.message || '保存配置失败')
    } finally {
      state.savingConfig = false
      renderConfigDynamic()
    }
  }

  async function copyOrFallback(label, text) {
    const ok = await copyText(text)
    if (ok) bridge.toast('success', `已复制${label}`)
    else openHostsFallbackModal(`复制${label}`, '当前沙箱禁止自动剪贴板写入，请在下方代码框中手动全选复制。')
  }

  // Event Bindings (all cleaned up via AbortController signal)
  for (const btn of tabBtns) {
    btn.addEventListener('click', () => switchTab(btn.dataset.tab || 'overview'), { signal })
  }
  for (const btn of familyBtns) {
    btn.addEventListener(
      'click',
      () => {
        state.candidateFamily = btn.dataset.family === 'ipv6' ? 'ipv6' : 'ipv4'
        renderOverview()
      },
      { signal },
    )
  }

  btnRunTop.addEventListener('click', () => void runSpeedtest(state.form.auto_update_hosts), { signal })
  btnBinTop.addEventListener('click', () => void updateBinary(), { signal })
  btnCfgTop.addEventListener('click', () => switchTab('config'), { signal })
  btnReplayTop.addEventListener('click', () => void applyHosts({}), { signal })
  btnRefreshStatus.addEventListener('click', () => void loadStatus(), { signal })
  btnRefreshLog.addEventListener('click', () => void loadStatus(), { signal })

  topBannersEl.addEventListener(
    'click',
    ev => {
      const btn = ev.target instanceof Element ? ev.target.closest('[data-banner-act]') : null
      if (!btn) return
      const act = btn.getAttribute('data-banner-act')
      if (act === 'cancel') void cancelTask()
      else if (act === 'download') void updateBinary()
      else if (act === 'config-proxy') {
        cfgDlFallbackDetailsEl.open = true
        switchTab('config')
      } else if (act === 'dismiss-err') {
        state.dismissedTaskError = state.statusData.task?.last_error || ''
        renderHeaderAndKPI()
      }
    },
    { signal },
  )

  candidatesWellEl.addEventListener(
    'click',
    ev => {
      const btn = ev.target instanceof Element ? ev.target.closest('[data-apply-ip]') : null
      if (!btn) return
      const ip = btn.getAttribute('data-apply-ip') || ''
      const fam = btn.getAttribute('data-apply-family') || 'ipv4'
      if (ip) void applyHosts(fam === 'ipv6' ? { ipv6: ip } : { ipv4: ip })
    },
    { signal },
  )

  hostsDiagEl.addEventListener(
    'click',
    ev => {
      const btn = ev.target instanceof Element ? ev.target.closest('[data-diag-act]') : null
      if (!btn) return
      const act = btn.getAttribute('data-diag-act')
      if (act === 'fallback') openHostsFallbackModal('Hosts 只读环境 · 手动配置指引', state.statusData.hosts?.error || '')
      else if (act === 'docker-guide') openHostsFallbackModal('Docker 外部 Hosts / extra_hosts 参考', state.statusData.hosts?.scope_note || '')
    },
    { signal },
  )

  sitesNoticesEl.addEventListener(
    'click',
    ev => {
      const btn = ev.target instanceof Element ? ev.target.closest('[data-notice-act="retry-sites"]') : null
      if (btn) void loadSites(true)
    },
    { signal },
  )

  btnProbeSites.addEventListener('click', () => void probeSites(), { signal })
  btnRefreshSites.addEventListener('click', () => void loadSites(true), { signal })
  siteSearchEl.addEventListener(
    'input',
    () => {
      state.siteSearch = siteSearchEl.value
      renderSitesAndHosts()
    },
    { signal },
  )
  siteFilterEl.addEventListener(
    'change',
    () => {
      state.siteFilter = siteFilterEl.value
      renderSitesAndHosts()
    },
    { signal },
  )
  btnSelAll.addEventListener(
    'click',
    () => {
      state.draftSiteIds = (state.sitesData.sites || []).filter(s => s.host_valid).map(s => Number(s.id))
      state.sitesDirty = true
      renderSitesAndHosts()
    },
    { signal },
  )
  btnSelEnabled.addEventListener(
    'click',
    () => {
      state.draftSiteIds = (state.sitesData.sites || []).filter(s => s.host_valid && s.enabled).map(s => Number(s.id))
      state.sitesDirty = true
      renderSitesAndHosts()
    },
    { signal },
  )
  btnSelCF.addEventListener(
    'click',
    () => {
      state.draftSiteIds = (state.sitesData.sites || []).filter(s => s.host_valid && s.cf_detected === true).map(s => Number(s.id))
      state.sitesDirty = true
      renderSitesAndHosts()
    },
    { signal },
  )
  btnSelClear.addEventListener(
    'click',
    () => {
      state.draftSiteIds = []
      state.sitesDirty = true
      renderSitesAndHosts()
    },
    { signal },
  )

  sitesWellEl.addEventListener(
    'change',
    ev => {
      const el = ev.target
      if (!(el instanceof HTMLInputElement) || !el.hasAttribute('data-site-id')) return
      const id = Number(el.getAttribute('data-site-id'))
      const set = new Set(state.draftSiteIds)
      if (el.checked) set.add(id)
      else set.delete(id)
      state.draftSiteIds = Array.from(set)
      state.sitesDirty = true
      renderSitesAndHosts()
    },
    { signal },
  )

  extraTextareaEl.addEventListener(
    'input',
    () => {
      state.draftExtraText = extraTextareaEl.value
      state.sitesDirty = true
      renderSitesAndHosts()
    },
    { signal },
  )

  btnCopyHosts.addEventListener('click', () => void copyOrFallback('托管 Hosts 片段', computeLiveHostsPreview()), { signal })
  btnDockerHosts.addEventListener('click', () => openHostsFallbackModal('Hosts 片段与 Docker extra_hosts', ''), { signal })
  btnRunUpdateHosts.addEventListener('click', () => void runSpeedtest(true, true), { signal })
  btnReplayHosts.addEventListener(
    'click',
    () => {
      if (state.sitesDirty) void saveBindings(true)
      else void applyHosts({})
    },
    { signal },
  )
  btnSaveBindings.addEventListener('click', () => void saveBindings(false), { signal })
  btnRestoreHosts.addEventListener(
    'click',
    () => {
      state.confirmModal = 'restore'
      renderModals()
    },
    { signal },
  )
  btnClearHosts.addEventListener(
    'click',
    () => {
      state.confirmModal = 'clear'
      renderModals()
    },
    { signal },
  )

  // Config input bindings
  cfgEnabledEl.addEventListener('change', () => { state.form.enabled = cfgEnabledEl.checked }, { signal })
  cfgAutoHostsEl.addEventListener('change', () => { state.form.auto_update_hosts = cfgAutoHostsEl.checked }, { signal })
  cfgCronEl.addEventListener('input', () => { state.form.cron = cfgCronEl.value }, { signal })
  cfgNotifyEl.addEventListener('change', () => { state.form.notify = cfgNotifyEl.checked }, { signal })
  cfgIpModeEl.addEventListener('change', () => { state.form.ip_mode = cfgIpModeEl.value }, { signal })
  cfgTestUrlEl.addEventListener('input', () => { state.form.test_url = cfgTestUrlEl.value }, { signal })
  cfgThreadsEl.addEventListener('input', () => { state.form.test_threads = Number(cfgThreadsEl.value) }, { signal })
  cfgPingTimesEl.addEventListener('input', () => { state.form.ping_times = Number(cfgPingTimesEl.value) }, { signal })
  cfgPortEl.addEventListener('input', () => { state.form.test_port = Number(cfgPortEl.value) }, { signal })
  cfgMaxLatEl.addEventListener('input', () => { state.form.max_latency_ms = Number(cfgMaxLatEl.value) }, { signal })
  cfgMaxLossEl.addEventListener('input', () => { state.form.max_loss_rate = Number(cfgMaxLossEl.value) }, { signal })
  cfgMinSpeedEl.addEventListener('input', () => { state.form.min_speed_mbs = Number(cfgMinSpeedEl.value) }, { signal })
  cfgDlCountEl.addEventListener('input', () => { state.form.download_count = Number(cfgDlCountEl.value) }, { signal })
  cfgDlTimeEl.addEventListener('input', () => { state.form.download_time = Number(cfgDlTimeEl.value) }, { signal })
  cfgTimeoutEl.addEventListener('input', () => { state.form.timeout_seconds = Number(cfgTimeoutEl.value) }, { signal })
  cfgDisableDlEl.addEventListener('change', () => { state.form.disable_download = cfgDisableDlEl.checked }, { signal })
  cfgHttpingEl.addEventListener('change', () => { state.form.httping = cfgHttpingEl.checked }, { signal })
  cfgAllipEl.addEventListener('change', () => { state.form.all_ip = cfgAllipEl.checked }, { signal })
  cfgColoEl.addEventListener('input', () => { state.form.cf_colo = cfgColoEl.value }, { signal })
  cfgExtraArgsEl.addEventListener('input', () => { state.form.additional_args = cfgExtraArgsEl.value }, { signal })
  cfgHostsPathEl.addEventListener('input', () => { state.form.hosts_path = cfgHostsPathEl.value }, { signal })
  cfgDlGhProxyEl.addEventListener('input', () => { state.form.download_github_proxy = cfgDlGhProxyEl.value; updateDlFallbackBadge() }, { signal })
  cfgDlProxyHostEl.addEventListener('input', () => { state.form.download_proxy_host = cfgDlProxyHostEl.value; updateDlFallbackBadge() }, { signal })

  btnResetParams.addEventListener(
    'click',
    () => {
      Object.assign(state.form, {
        ip_mode: 'ipv4',
        disable_download: false,
        test_threads: 200,
        ping_times: 4,
        download_count: 5,
        download_time: 10,
        test_port: 443,
        test_url: '',
        httping: false,
        cf_colo: '',
        max_latency_ms: 300,
        max_loss_rate: 0.25,
        min_speed_mbs: 0,
        all_ip: false,
        timeout_seconds: 180,
        additional_args: '',
      })
      state.configFeedback = { ok: true, text: '已恢复默认测速参数（点击「保存配置」后生效）' }
      syncFormInputsFromState()
      renderConfigDynamic()
    },
    { signal },
  )
  btnSaveCfg.addEventListener('click', () => void saveConfig(false), { signal })
  btnSaveRun.addEventListener('click', () => void saveConfig(true), { signal })

  modalHostEl.addEventListener(
    'click',
    async ev => {
      const target = ev.target
      if (!(target instanceof Element)) return
      const backdrop = target.getAttribute('data-modal-backdrop')
      const closeName = target.closest('[data-modal-close]')?.getAttribute('data-modal-close')
      if (backdrop === 'confirm' || closeName === 'confirm') {
        state.confirmModal = null
        renderModals()
        return
      }
      if (backdrop === 'fallback' || closeName === 'fallback') {
        state.fallbackModal = null
        renderModals()
        return
      }
      const act = target.closest('[data-modal-act]')?.getAttribute('data-modal-act')
      if (act === 'do-clear') void doClearHosts()
      else if (act === 'do-restore') void doRestoreHosts()
      else if (act === 'copy-hosts-modal' && state.fallbackModal) {
        const ok = await copyText(state.fallbackModal.hostsBlock)
        bridge.toast(ok ? 'success' : 'info', ok ? '已复制 Hosts 区块' : '当前沙箱受限，请在代码框中手动全选复制')
      } else if (act === 'copy-docker-modal' && state.fallbackModal) {
        const ok = await copyText(formatDockerYaml(state.fallbackModal.dockerLines))
        bridge.toast(ok ? 'success' : 'info', ok ? '已复制 Docker extra_hosts' : '当前沙箱受限，请在代码框中手动全选复制')
      }
    },
    { signal },
  )

  window.addEventListener(
    'keydown',
    ev => {
      if (ev.key !== 'Escape') return
      if (state.confirmModal || state.fallbackModal) {
        state.confirmModal = null
        state.fallbackModal = null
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
  void Promise.all([loadStatus(), loadSites(), loadConfig()])

  return () => {
    stopPolling()
    unsubTheme()
    ac.abort()
    container.innerHTML = ''
  }
}

export function mount(container, ctx) {
  const bridge = createShadowBridge(ctx)
  return renderWorkbench(container, bridge)
}
