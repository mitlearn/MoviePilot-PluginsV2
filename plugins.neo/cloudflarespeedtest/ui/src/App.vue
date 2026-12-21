<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import type { BridgeError, PluginBridge, ThemeMode } from './bridge'

const props = defineProps<{ bridge: PluginBridge }>()

const POLL_INTERVAL_MS = 2000
const MARKER_START = '# >>> MoviePilot-Neo CloudflareSpeedTest START >>>'
const MARKER_END = '# <<< MoviePilot-Neo CloudflareSpeedTest END <<<'

const theme = ref<ThemeMode>(props.bridge.getTheme())
const activeTab = ref<'overview' | 'sites' | 'config'>('overview')
const candidateFamily = ref<'ipv4' | 'ipv6'>('ipv4')

const loadingStatus = ref(false)
const loadingSites = ref(false)
const triggeringRun = ref(false)
const cancellingRun = ref(false)
const updatingBinary = ref(false)
const probingSites = ref(false)
const savingBindings = ref(false)
const applyingHosts = ref(false)
const clearingHosts = ref(false)
const restoringHosts = ref(false)
const savingConfig = ref(false)

const statusData = ref<any>({
  plugin_id: 'CloudflareSpeedTest',
  plugin_name: 'Cloudflare IP优选',
  version: '1.0.0',
  api_version: 1,
  render_mode: 'hybrid',
  enabled: false,
  cron: '0 4 * * *',
  ip_mode: 'ipv4',
  task: {
    running: false,
    kind: '',
    run_id: '',
    phase: 'idle',
    phase_label: '空闲',
    started_at: '',
    elapsed_sec: 0,
    ip_mode: 'ipv4',
    last_error: '',
  },
  binary: {
    name: 'cfst',
    installed: false,
    version: '',
    latest_version: '',
    update_available: false,
    binary_path: '',
    data_dir: '',
    os_arch: 'linux/amd64',
    asset_name: '',
    sha256_verified: false,
    ip_v4_lines: 0,
    ip_v6_lines: 0,
    error: '',
  },
  proxy: {
    mode: 'auto',
    neo_host_proxy_enabled: false,
    effective_github_proxy: '',
    github_proxy_source: '',
    effective_proxy_host_masked: '',
    proxy_host_source: '',
    api_route_summary: '直连 GitHub API',
    download_route_summary: '直连 GitHub',
  },
  active: {
    primary_ip: '',
    ipv4: '',
    ipv6: '',
    ipv4_metrics: null,
    ipv6_metrics: null,
  },
  targets: {
    selected_site_count: 0,
    extra_domain_count: 0,
    resolved_domains: [],
    orphaned_site_ids: [],
    orphaned_domains: [],
  },
  hosts: {
    path: '/etc/hosts',
    writable: true,
    error: '',
    in_docker: false,
    external_hosts_mounted: false,
    scope_note: '',
    managed_active: false,
    in_sync: true,
    mapped_domain_count: 0,
    target_domain_count: 0,
    managed_block_preview: '',
    current_managed_block: '',
    docker_extra_hosts: [],
    entries: [],
    last_applied_at: '',
    has_backup: false,
  },
  last_run: null,
  results_v4: [],
  results_v6: [],
  history: [],
  logs: [],
})

const sitesData = ref<any>({
  site_source_ok: true,
  site_source_error: '',
  total: 0,
  enabled_count: 0,
  selected_count: 0,
  orphaned_site_ids: [],
  orphaned_domains: [],
  extra_domains: [],
  sites: [],
})

const siteSearch = ref('')
const siteFilter = ref<'all' | 'selected' | 'enabled' | 'cf' | 'mapped' | 'invalid'>('all')
const draftSiteIds = ref<number[]>([])
const draftExtraText = ref('')
const sitesDirty = ref(false)
const extraOpen = ref(false)
const dlFallbackOpen = ref(false)
const dismissedTaskError = ref('')

const configForm = reactive({
  enabled: false,
  cron: '0 4 * * *',
  notify: true,
  auto_update_hosts: true,
  hosts_path: '',
  ip_mode: 'ipv4' as 'ipv4' | 'ipv6' | 'dual',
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
})

const configFeedback = ref<{ ok: boolean; text: string } | null>(null)

const confirmModal = ref<'clear' | 'restore' | null>(null)
const fallbackModal = ref<{ title: string; errorText: string; hostsBlock: string; dockerLines: string[] } | null>(null)
const logWellRef = ref<HTMLElement | null>(null)

let unsubTheme: (() => void) | null = null
let pollTimer: number | null = null
let wasTaskRunning = false

const isTaskRunning = computed(() => Boolean(statusData.value.task?.running))

const statusPill = computed(() => {
  const s = statusData.value
  if (s.task?.running) {
    const label = s.task.kind === 'binary_update' ? '更新 CFST 中' : '测速中'
    const phase = s.task.phase_label || s.task.phase
    return {
      cls: 'neo-pill-accent',
      text: phase && phase !== 'idle' ? `${label} · ${phase}` : label,
      pulse: true,
    }
  }
  if (!s.binary?.installed) return { cls: 'neo-pill-warn', text: 'CFST 未安装', pulse: false }
  if (!s.enabled) return { cls: 'neo-pill-warn', text: '定时已停用', pulse: false }
  if (s.last_run?.status === 'failed' || s.task?.last_error) return { cls: 'neo-pill-err', text: '最近异常', pulse: false }
  return { cls: 'neo-pill-ok', text: '运行就绪', pulse: false }
})

const binaryPill = computed(() => {
  const b = statusData.value.binary || {}
  if (statusData.value.task?.running && statusData.value.task?.kind === 'binary_update') {
    return { cls: 'neo-pill-accent', text: 'CFST 下载中...' }
  }
  if (!b.installed) {
    return { cls: 'neo-pill-warn', text: `cfst 未安装 · ${b.os_arch || 'linux/amd64'}` }
  }
  if (b.update_available && b.latest_version) {
    return { cls: 'neo-pill-accent', text: `${b.name || 'cfst'} ${b.version} → ${b.latest_version}` }
  }
  return { cls: 'neo-pill-ok', text: `${b.name || 'cfst'} ${b.version || '已安装'} · ${b.os_arch || ''}` }
})

const proxyPill = computed(() => {
  const p = statusData.value.proxy || {}
  const summary = p.download_route_summary || (p.neo_host_proxy_enabled ? 'Neo 代理' : '直连 GitHub')
  const hasDownloadProxy = Boolean(p.effective_github_proxy || p.effective_proxy_host_masked)
  const title = `API: ${p.api_route_summary || '直连'} | 下载: ${summary}`
  if (hasDownloadProxy) return { cls: 'neo-pill-info', text: `下载：${summary}`, title }
  if (p.neo_host_proxy_enabled) return { cls: 'neo-pill-warn', text: 'API 经 Neo · 下载直连', title }
  return { cls: '', text: '代理：直连 GitHub', title }
})

const hasDownloadFallback = computed(() =>
  Boolean(configForm.download_github_proxy.trim() || configForm.download_proxy_host.trim()),
)

const isDockerInternalHosts = computed(() =>
  Boolean(statusData.value.hosts?.in_docker && !statusData.value.hosts?.external_hosts_mounted),
)

const primaryMetrics = computed(() => {
  const a = statusData.value.active || {}
  if (statusData.value.ip_mode === 'ipv6') {
    return a.ipv6_metrics || a.ipv4_metrics || null
  }
  return a.ipv4_metrics || a.ipv6_metrics || null
})

const totalCandidates = computed(() => (statusData.value.results_v4?.length || 0) + (statusData.value.results_v6?.length || 0))

const activeCandidates = computed(() =>
  candidateFamily.value === 'ipv6' ? statusData.value.results_v6 || [] : statusData.value.results_v4 || [],
)

const hasAnyCFDetected = computed(() => (sitesData.value.sites || []).some((s: any) => s.cf_detected === true))

const validSiteCount = computed(() => (sitesData.value.sites || []).filter((s: any) => s.host_valid).length)
const invalidSiteCount = computed(() => (sitesData.value.sites || []).filter((s: any) => !s.host_valid).length)

const selectedSiteIdSet = computed(() => new Set<number>(draftSiteIds.value))

const filteredSites = computed(() => {
  const kw = siteSearch.value.trim().toLowerCase()
  const sel = selectedSiteIdSet.value
  return (sitesData.value.sites || []).filter((site: any) => {
    if (kw) {
      const hay = `${site.name || ''} ${site.domain || ''} ${site.host || ''}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    switch (siteFilter.value) {
      case 'selected':
        return sel.has(Number(site.id))
      case 'enabled':
        return Boolean(site.enabled)
      case 'cf':
        return site.cf_detected === true
      case 'mapped':
        return site.hosts_status === 'synced' || site.hosts_status === 'stale'
      case 'invalid':
        return !site.host_valid
      default:
        return true
    }
  })
})

function isIPAddress(host: string): boolean {
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(host)) return true
  if (host.includes(':')) return true
  return false
}

function extractCanonicalHost(raw: string): string {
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

const parsedExtraDomains = computed(() => {
  const siteHosts = new Set<string>()
  const sel = selectedSiteIdSet.value
  for (const s of sitesData.value.sites || []) {
    if (s.host_valid && sel.has(Number(s.id)) && s.host) {
      siteHosts.add(String(s.host).toLowerCase())
    }
  }
  const valid: string[] = []
  const invalid: string[] = []
  const duplicates: string[] = []
  const seen = new Set<string>()
  for (const rawLine of draftExtraText.value.split(/\r?\n/)) {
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
})

const draftResolvedDomains = computed(() => {
  const out: string[] = []
  const seen = new Set<string>()
  const sel = selectedSiteIdSet.value
  for (const s of sitesData.value.sites || []) {
    if (s.host_valid && sel.has(Number(s.id)) && s.host) {
      const h = String(s.host).toLowerCase()
      if (!seen.has(h)) {
        seen.add(h)
        out.push(h)
      }
    }
  }
  for (const d of parsedExtraDomains.value.valid) {
    if (!seen.has(d)) {
      seen.add(d)
      out.push(d)
    }
  }
  return out
})

const liveHostsPreview = computed(() => {
  if (!sitesDirty.value && statusData.value.hosts?.managed_block_preview) {
    return String(statusData.value.hosts.managed_block_preview)
  }
  const domains = draftResolvedDomains.value
  const mode = statusData.value.ip_mode || configForm.ip_mode || 'ipv4'
  const ipv4 = String(statusData.value.active?.ipv4 || '').trim()
  const ipv6 = String(statusData.value.active?.ipv6 || '').trim()
  const lines = [
    MARKER_START,
    `# Updated: ${sitesDirty.value ? '预览（未保存变更）' : '实时预览'} | Mode: ${mode} | Domains: ${domains.length}`,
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
})

const liveDockerExtraHosts = computed<string[]>(() => {
  if (!sitesDirty.value && Array.isArray(statusData.value.hosts?.docker_extra_hosts) && statusData.value.hosts.docker_extra_hosts.length > 0) {
    return statusData.value.hosts.docker_extra_hosts
  }
  const domains = draftResolvedDomains.value
  const mode = statusData.value.ip_mode || configForm.ip_mode || 'ipv4'
  const ipv4 = String(statusData.value.active?.ipv4 || '').trim()
  const ipv6 = String(statusData.value.active?.ipv6 || '').trim()
  const lines: string[] = []
  for (const dom of domains) {
    if ((mode === 'ipv4' || mode === 'dual') && ipv4) lines.push(`${dom}:${ipv4}`)
    if ((mode === 'ipv6' || mode === 'dual') && ipv6) lines.push(`${dom}:${ipv6}`)
  }
  return lines
})

const hasActiveIPForMode = computed(() => {
  const mode = statusData.value.ip_mode || configForm.ip_mode || 'ipv4'
  const v4 = Boolean(statusData.value.active?.ipv4)
  const v6 = Boolean(statusData.value.active?.ipv6)
  if (mode === 'ipv6') return v6
  if (mode === 'dual') return v4 || v6
  return v4
})

function fmtTime(raw?: string): string {
  if (!raw) return ''
  const s = String(raw).trim()
  if (s.includes('T')) {
    const d = new Date(s)
    if (!Number.isNaN(d.getTime())) {
      const pad = (n: number) => String(n).padStart(2, '0')
      return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
    }
  }
  return s
}

function fmtLatency(ms?: number | null): string {
  const n = Number(ms)
  if (!Number.isFinite(n) || n <= 0) return '--'
  return `${n.toFixed(1)} ms`
}

function fmtSpeed(mbs?: number | null): string {
  const n = Number(mbs)
  if (!Number.isFinite(n) || n <= 0) return '仅测延迟 (-dd)'
  return `${n.toFixed(2)} MB/s`
}

function fmtLoss(rate?: number | null): string {
  const n = Number(rate)
  if (!Number.isFinite(n) || n < 0) return '0.0%'
  const pct = n <= 1 ? n * 100 : n
  return `${pct.toFixed(1)}%`
}

function modeLabel(mode?: string): string {
  if (mode === 'ipv6') return 'IPv6'
  if (mode === 'dual') return '双栈'
  return 'IPv4'
}

function triggerLabel(t?: string): string {
  if (t === 'cron') return '定时'
  if (t === 'workflow') return '工作流'
  return '手动'
}

function sourceLabel(src?: string): string {
  if (src === 'env') return '系统环境'
  if (src === 'plugin_fallback') return '插件兜底'
  if (src === 'neo_host' || src === 'neo') return 'Neo 全局'
  return ''
}

function shouldOpenHostsFallback(hostsObj: any): boolean {
  return Boolean(hostsObj && (hostsObj.writable === false || hostsObj.managed_block_preview))
}

function hostsStatusLabel(st?: string): { text: string; cls: string } {
  switch (st) {
    case 'synced':
      return { text: 'Hosts 已同步', cls: 'neo-badge-ok' }
    case 'stale':
      return { text: 'IP 过期', cls: 'neo-badge-warn' }
    case 'invalid':
      return { text: '不可绑定', cls: 'neo-badge-err' }
    default:
      return { text: '未映射', cls: '' }
  }
}

async function copyText(text: string): Promise<boolean> {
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

function stopPolling() {
  if (pollTimer !== null) {
    window.clearInterval(pollTimer)
    pollTimer = null
  }
}

function syncPolling(running: boolean) {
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

function openHostsFallbackModal(title: string, errorText: string, hostsObj?: any) {
  const block = String(hostsObj?.managed_block_preview || liveHostsPreview.value || '')
  const docker = Array.isArray(hostsObj?.docker_extra_hosts) && hostsObj.docker_extra_hosts.length > 0
    ? hostsObj.docker_extra_hosts
    : liveDockerExtraHosts.value
  fallbackModal.value = {
    title,
    errorText,
    hostsBlock: block,
    dockerLines: docker,
  }
}

async function loadStatus(silent = false) {
  if (!silent) loadingStatus.value = true
  try {
    const res = await props.bridge.fetchJSON('/status')
    if (res?.data) {
      const prevRunning = wasTaskRunning
      statusData.value = res.data
      const nowRunning = Boolean(res.data.task?.running)
      wasTaskRunning = nowRunning
      syncPolling(nowRunning)

      if (res.data.ip_mode === 'ipv6' && (!res.data.results_v4 || res.data.results_v4.length === 0)) {
        candidateFamily.value = 'ipv6'
      }

      if (prevRunning && !nowRunning) {
        if (res.data.task?.last_error) {
          props.bridge.toast('error', res.data.task.last_error)
        } else if (res.data.task?.kind === 'binary_update') {
          props.bridge.toast('success', `CFST 核心已就绪：${res.data.binary?.version || '已安装'}`)
        } else if (res.data.last_run?.status === 'success') {
          props.bridge.toast('success', `优选完成：${res.data.active?.primary_ip || '已更新'}`)
        } else {
          props.bridge.toast('info', '后台任务已结束')
        }
        void loadSites(false)
      }

      if (nowRunning) {
        await nextTick()
        if (logWellRef.value) {
          logWellRef.value.scrollTop = logWellRef.value.scrollHeight
        }
      }
    }
  } catch (err: any) {
    if (!silent) props.bridge.toast('error', err?.message || '获取状态失败')
  } finally {
    if (!silent) loadingStatus.value = false
  }
}

async function loadSites(forceRefresh = false) {
  loadingSites.value = true
  try {
    const url = forceRefresh ? '/sites?refresh=1' : '/sites'
    const res = await props.bridge.fetchJSON(url)
    if (res?.data) {
      sitesData.value = res.data
      if (!sitesDirty.value || forceRefresh) {
        const selected = (res.data.sites || [])
          .filter((s: any) => s.selected && s.host_valid)
          .map((s: any) => Number(s.id))
        draftSiteIds.value = selected
        const extras = Array.isArray(res.data.extra_domains) ? res.data.extra_domains : []
        draftExtraText.value = extras.join('\n')
        sitesDirty.value = false
        if (extras.length > 0 || res.data.site_source_ok === false || (res.data.sites || []).length === 0) {
          extraOpen.value = true
        }
      }
    }
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '加载站点列表失败')
  } finally {
    loadingSites.value = false
  }
}

async function loadConfig() {
  try {
    const res = await props.bridge.fetchJSON('/config')
    const c = res?.data
    if (!c) return
    configForm.enabled = Boolean(c.enabled)
    configForm.cron = String(c.cron || '0 4 * * *')
    configForm.notify = c.notify !== undefined ? Boolean(c.notify) : true
    configForm.auto_update_hosts = c.auto_update_hosts !== undefined ? Boolean(c.auto_update_hosts) : true
    configForm.hosts_path = String(c.hosts_path || '')
    configForm.ip_mode = (c.ip_mode === 'ipv6' || c.ip_mode === 'dual' ? c.ip_mode : 'ipv4')
    configForm.disable_download = Boolean(c.disable_download)
    configForm.test_threads = Number(c.test_threads ?? 200)
    configForm.ping_times = Number(c.ping_times ?? 4)
    configForm.download_count = Number(c.download_count ?? 5)
    configForm.download_time = Number(c.download_time ?? 10)
    configForm.test_port = Number(c.test_port ?? 443)
    configForm.test_url = String(c.test_url || '')
    configForm.httping = Boolean(c.httping)
    configForm.cf_colo = String(c.cf_colo || '')
    configForm.max_latency_ms = Number(c.max_latency_ms ?? 300)
    configForm.max_loss_rate = Number(c.max_loss_rate ?? 0.25)
    configForm.min_speed_mbs = Number(c.min_speed_mbs ?? 0)
    configForm.all_ip = Boolean(c.all_ip)
    configForm.timeout_seconds = Number(c.timeout_seconds ?? 180)
    configForm.additional_args = String(c.additional_args || '')
    configForm.download_github_proxy = String(c.download_github_proxy || '')
    configForm.download_proxy_host = String(c.download_proxy_host || '')
    if (configForm.download_github_proxy || configForm.download_proxy_host || statusData.value.binary?.error) {
      dlFallbackOpen.value = true
    }
  } catch {
    // Silent before initial config initialization
  }
}

function toggleSiteId(id: number, checked: boolean) {
  const set = new Set(draftSiteIds.value)
  if (checked) set.add(id)
  else set.delete(id)
  draftSiteIds.value = Array.from(set)
  sitesDirty.value = true
}

function selectAllValid() {
  draftSiteIds.value = (sitesData.value.sites || []).filter((s: any) => s.host_valid).map((s: any) => Number(s.id))
  sitesDirty.value = true
}

function selectEnabledValid() {
  draftSiteIds.value = (sitesData.value.sites || []).filter((s: any) => s.host_valid && s.enabled).map((s: any) => Number(s.id))
  sitesDirty.value = true
}

function selectCFDetected() {
  draftSiteIds.value = (sitesData.value.sites || [])
    .filter((s: any) => s.host_valid && s.cf_detected === true)
    .map((s: any) => Number(s.id))
  sitesDirty.value = true
}

function clearSiteSelection() {
  draftSiteIds.value = []
  sitesDirty.value = true
}

async function probeSites() {
  probingSites.value = true
  try {
    const res = await props.bridge.fetchJSON('/sites/probe', { method: 'POST', body: { site_ids: [] } })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || '检测 CF 站点失败')
      return
    }
    const cfCount = Number(res.data?.cloudflare_count ?? 0)
    const probed = Number(res.data?.probed ?? 0)
    props.bridge.toast('success', res.message || `已探测 ${probed} 个站点，发现 ${cfCount} 个 Cloudflare 站点`)
    await loadSites(false)
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '检测 CF 站点失败')
  } finally {
    probingSites.value = false
  }
}

async function saveBindings(applyNow: boolean): Promise<boolean> {
  savingBindings.value = true
  try {
    const res = await props.bridge.fetchJSON('/sites/bindings', {
      method: 'POST',
      body: {
        selected_site_ids: draftSiteIds.value,
        extra_domains: parsedExtraDomains.value.valid,
        apply_now: applyNow,
      },
    })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || '保存绑定失败')
      if (applyNow && shouldOpenHostsFallback(res?.data?.hosts)) {
        openHostsFallbackModal('Hosts 写入受限 · 请手动复制', res?.message || '写入 Hosts 失败', res.data.hosts)
      }
      return false
    }
    const skipped = Array.isArray(res.data?.invalid_extra_domains) ? res.data.invalid_extra_domains : []
    if (skipped.length > 0) {
      props.bridge.toast('warning', `已保存绑定，已跳过无效域名：${skipped.join(', ')}`)
    } else {
      props.bridge.toast('success', res.message || (applyNow ? '已保存绑定并更新 Hosts' : '站点绑定已保存'))
    }
    sitesDirty.value = false
    await Promise.all([loadStatus(true), loadSites(false)])
    return true
  } catch (err: any) {
    const bErr = err as BridgeError
    props.bridge.toast('error', bErr?.message || '保存绑定失败')
    if (applyNow && shouldOpenHostsFallback(bErr?.payload?.data?.hosts)) {
      openHostsFallbackModal('Hosts 写入受限 · 请手动复制', bErr.message, bErr.payload.data.hosts)
    }
    return false
  } finally {
    savingBindings.value = false
  }
}

async function applyHosts(payload: { ipv4?: string; ipv6?: string } = {}) {
  applyingHosts.value = true
  try {
    const res = await props.bridge.fetchJSON('/hosts/apply', { method: 'POST', body: payload })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || '写入 Hosts 失败')
      if (shouldOpenHostsFallback(res?.data?.hosts)) {
        openHostsFallbackModal('Hosts 写入受限 · 手动复制与 Docker 指引', res?.message || '无法写入目标 Hosts 文件', res.data.hosts)
      }
      return
    }
    props.bridge.toast('success', res.message || 'Hosts 托管区块已更新')
    await Promise.all([loadStatus(true), loadSites(false)])
  } catch (err: any) {
    const bErr = err as BridgeError
    props.bridge.toast('error', bErr?.message || '写入 Hosts 失败')
    if (shouldOpenHostsFallback(bErr?.payload?.data?.hosts)) {
      openHostsFallbackModal('Hosts 写入受限 · 手动复制与 Docker 指引', bErr.message, bErr.payload.data.hosts)
    }
  } finally {
    applyingHosts.value = false
  }
}

async function replayCurrentIPToHosts() {
  if (sitesDirty.value) {
    await saveBindings(true)
    return
  }
  await applyHosts({})
}

async function runSpeedtest(applyHostsAfter?: boolean, saveDirtyFirst = false) {
  if (saveDirtyFirst && sitesDirty.value) {
    const ok = await saveBindings(false)
    if (!ok) return
  }
  triggeringRun.value = true
  try {
    const body: Record<string, unknown> = { async: true }
    if (applyHostsAfter !== undefined) body.apply_hosts = applyHostsAfter
    const res = await props.bridge.fetchJSON('/speedtest/run', { method: 'POST', body })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || '启动测速失败')
      return
    }
    dismissedTaskError.value = ''
    props.bridge.toast('info', res.message || 'CloudflareST 测速任务已启动')
    if (res.data?.started || res.data?.running) {
      wasTaskRunning = true
      syncPolling(true)
    }
    await loadStatus(true)
  } catch (err: any) {
    const bErr = err as BridgeError
    props.bridge.toast(bErr?.status === 409 ? 'warning' : 'error', bErr?.message || '启动测速失败')
    if (bErr?.status === 409) {
      wasTaskRunning = true
      syncPolling(true)
      await loadStatus(true)
    }
  } finally {
    triggeringRun.value = false
  }
}

async function cancelTask() {
  cancellingRun.value = true
  try {
    const res = await props.bridge.fetchJSON('/speedtest/cancel', { method: 'POST', body: {} })
    props.bridge.toast(res?.success ? 'info' : 'error', res?.message || '已发送取消信号')
    await loadStatus(true)
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '取消任务失败')
  } finally {
    cancellingRun.value = false
  }
}

async function updateBinary() {
  updatingBinary.value = true
  try {
    const res = await props.bridge.fetchJSON('/binary/update', {
      method: 'POST',
      body: { action: 'install', async: true },
    })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || 'CFST 下载更新失败')
      return
    }
    if (res.data?.started) {
      props.bridge.toast('info', res.message || 'CFST 下载任务已启动')
      wasTaskRunning = true
      syncPolling(true)
    } else {
      props.bridge.toast('success', res.message || 'CFST 核心已就绪')
    }
    await loadStatus(true)
  } catch (err: any) {
    const bErr = err as BridgeError
    props.bridge.toast(bErr?.status === 409 ? 'warning' : 'error', bErr?.message || 'CFST 更新请求失败')
    if (bErr?.status === 409) {
      wasTaskRunning = true
      syncPolling(true)
      await loadStatus(true)
    }
  } finally {
    updatingBinary.value = false
  }
}

async function confirmClearHosts() {
  clearingHosts.value = true
  try {
    const res = await props.bridge.fetchJSON('/hosts/clear', { method: 'POST', body: {} })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || '清理 Hosts 失败')
      return
    }
    confirmModal.value = null
    props.bridge.toast('success', res.message || '已清理 CloudflareSpeedTest 托管条目')
    await Promise.all([loadStatus(true), loadSites(false)])
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '清理 Hosts 失败')
  } finally {
    clearingHosts.value = false
  }
}

async function confirmRestoreHosts() {
  restoringHosts.value = true
  try {
    const res = await props.bridge.fetchJSON('/hosts/restore', { method: 'POST', body: {} })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || '恢复备份失败')
      return
    }
    confirmModal.value = null
    props.bridge.toast('success', res.message || '已从备份恢复 Hosts 文件')
    await Promise.all([loadStatus(true), loadSites(false)])
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '恢复备份失败')
  } finally {
    restoringHosts.value = false
  }
}

function resetDefaultCFSTParams() {
  configForm.ip_mode = 'ipv4'
  configForm.disable_download = false
  configForm.test_threads = 200
  configForm.ping_times = 4
  configForm.download_count = 5
  configForm.download_time = 10
  configForm.test_port = 443
  configForm.test_url = ''
  configForm.httping = false
  configForm.cf_colo = ''
  configForm.max_latency_ms = 300
  configForm.max_loss_rate = 0.25
  configForm.min_speed_mbs = 0
  configForm.all_ip = false
  configForm.timeout_seconds = 180
  configForm.additional_args = ''
  configFeedback.value = { ok: true, text: '已恢复默认测速参数（点击「保存配置」后生效）' }
}

async function saveConfig(runAfter: boolean) {
  savingConfig.value = true
  configFeedback.value = null
  try {
    const payload: Record<string, unknown> = {
      enabled: configForm.enabled,
      cron: configForm.cron.trim() || '0 4 * * *',
      notify: configForm.notify,
      auto_update_hosts: configForm.auto_update_hosts,
      hosts_path: configForm.hosts_path.trim(),
      ip_mode: configForm.ip_mode,
      disable_download: configForm.disable_download,
      test_threads: Number(configForm.test_threads),
      ping_times: Number(configForm.ping_times),
      download_count: Number(configForm.download_count),
      download_time: Number(configForm.download_time),
      test_port: Number(configForm.test_port),
      test_url: configForm.test_url.trim(),
      httping: configForm.httping,
      cf_colo: configForm.cf_colo.trim(),
      max_latency_ms: Number(configForm.max_latency_ms),
      max_loss_rate: Number(configForm.max_loss_rate),
      min_speed_mbs: Number(configForm.min_speed_mbs),
      all_ip: configForm.all_ip,
      timeout_seconds: Number(configForm.timeout_seconds),
      additional_args: configForm.additional_args.trim(),
      download_github_proxy: configForm.download_github_proxy.trim(),
      download_proxy_host: configForm.download_proxy_host.trim(),
    }

    const res = await props.bridge.fetchJSON('/config', { method: 'POST', body: payload })
    if (!res?.success) {
      configFeedback.value = { ok: false, text: res?.message || '保存配置失败' }
      props.bridge.toast('error', res?.message || '保存配置失败')
      return
    }
    configFeedback.value = { ok: true, text: res.message || '配置已保存并热生效' }
    props.bridge.toast('success', res.message || '配置已保存')
    await Promise.all([loadConfig(), loadStatus(true)])
    if (runAfter) {
      activeTab.value = 'overview'
      await runSpeedtest(configForm.auto_update_hosts)
    }
  } catch (err: any) {
    configFeedback.value = { ok: false, text: err?.message || '保存配置失败' }
    props.bridge.toast('error', err?.message || '保存配置失败')
  } finally {
    savingConfig.value = false
  }
}

async function handleCopySnippet(label: string, text: string) {
  const ok = await copyText(text)
  if (ok) {
    props.bridge.toast('success', `已复制${label}`)
  } else {
    openHostsFallbackModal(`复制${label}`, '当前沙箱禁止自动剪贴板写入，请在下方代码框中手动全选复制。')
  }
}

function formatDockerYaml(lines: string[]): string {
  if (!lines || lines.length === 0) {
    return '# 尚无可用优选 IP 与绑定域名'
  }
  return ['extra_hosts:', ...lines.map(l => `  - "${l}"`)].join('\n')
}

watch(
  () => statusData.value.task?.last_error,
  next => {
    if (!next) dismissedTaskError.value = ''
  },
)

onMounted(() => {
  unsubTheme = props.bridge.onThemeChange(next => {
    theme.value = next
  })
  void Promise.all([loadStatus(), loadSites(), loadConfig()])
})

onBeforeUnmount(() => {
  stopPolling()
  unsubTheme?.()
})
</script>

<template>
  <div class="neo-wb" :data-theme="theme">
    <!-- Top Quiet Workbench Header -->
    <header class="neo-topbar">
      <div class="neo-title-wrap">
        <div class="neo-title-row">
          <h2 class="neo-title">Cloudflare IP优选</h2>
          <span class="neo-pill neo-mono">api_version: 1 · hybrid</span>
          <span class="neo-pill" :class="statusPill.cls">
            <span class="neo-dot" :class="{ 'neo-dot-pulse': statusPill.pulse }" />
            <span>{{ statusPill.text }}</span>
          </span>
          <span class="neo-pill neo-mono" :class="binaryPill.cls">{{ binaryPill.text }}</span>
          <span class="neo-pill" :class="proxyPill.cls" :title="proxyPill.title">
            {{ proxyPill.text }}
          </span>
        </div>
        <p class="neo-sub neo-tabular">
          <template v-if="statusData.active?.primary_ip">
            当前优选 IP：<span class="neo-mono">{{ statusData.active.primary_ip }}</span>
            <template v-if="primaryMetrics">
              （{{ fmtLatency(primaryMetrics.latency_ms) }} · {{ fmtSpeed(primaryMetrics.speed_mbs) }}）
            </template>
            · 托管 {{ statusData.hosts?.mapped_domain_count ?? 0 }} / {{ statusData.hosts?.target_domain_count ?? 0 }} 域名
            <span v-if="statusData.last_run?.finished_at"> · 上次测速 {{ fmtTime(statusData.last_run.finished_at) }}</span>
          </template>
          <template v-else>
            尚未测速 · 请先确认 CFST 二进制已就绪，并在「优选站点 &amp; Hosts 映射」勾选需要加速的站点
          </template>
        </p>
      </div>
      <div class="neo-actions">
        <button
          type="button"
          class="neo-btn neo-btn-primary"
          :disabled="isTaskRunning || triggeringRun"
          @click="runSpeedtest(configForm.auto_update_hosts)"
        >
          {{ isTaskRunning && statusData.task?.kind !== 'binary_update' ? '测速中...' : '立即测速' }}
        </button>
        <button
          type="button"
          class="neo-btn"
          :class="{ 'neo-btn-tonal': !statusData.binary?.installed || statusData.binary?.update_available }"
          :disabled="isTaskRunning || updatingBinary"
          @click="updateBinary()"
        >
          {{ updatingBinary || (isTaskRunning && statusData.task?.kind === 'binary_update') ? '下载中...' : '下载 / 更新 CFST' }}
        </button>
        <button type="button" class="neo-btn" @click="activeTab = 'config'">配置</button>
      </div>
    </header>

    <!-- Live Task Progress Banner -->
    <div v-if="isTaskRunning" class="neo-inline-note" data-tone="info">
      <div class="neo-banner-row">
        <div class="neo-banner-main neo-tabular">
          <span class="neo-dot neo-dot-pulse" />
          <strong>{{ statusData.task?.kind === 'binary_update' ? 'CFST 下载更新中' : 'CloudflareST 测速运行中' }}</strong>
          <span>{{ statusData.task?.phase_label || statusData.task?.phase || '执行中' }}</span>
          <span class="neo-badge neo-badge-accent">{{ modeLabel(statusData.task?.ip_mode || statusData.ip_mode) }}</span>
          <span class="neo-mono">已耗时 {{ statusData.task?.elapsed_sec ?? 0 }}s</span>
        </div>
        <button
          type="button"
          class="neo-btn neo-btn-sm neo-btn-danger-soft"
          :disabled="cancellingRun"
          @click="cancelTask"
        >
          {{ cancellingRun ? '取消中...' : '取消任务' }}
        </button>
      </div>
    </div>

    <!-- Missing CFST Binary Onboarding Banner -->
    <div v-else-if="!statusData.binary?.installed" class="neo-inline-note" data-tone="warn">
      <div class="neo-banner-row">
        <div class="neo-banner-main">
          <span>
            尚未检测到 <span class="neo-mono">cfst</span> 二进制文件（架构 <span class="neo-mono">{{ statusData.binary?.os_arch || 'linux/amd64' }}</span>）。
            下载路径：<strong>{{ statusData.proxy?.download_route_summary || '直连 GitHub' }}</strong>（自动校验 SHA-256）。
            <template v-if="statusData.binary?.data_dir">
              离线环境也可手动放置到 <span class="neo-mono">{{ statusData.binary.data_dir }}</span>。
            </template>
            <template v-if="statusData.binary?.error">
              <span style="color: var(--neo-err)"> 最近错误：{{ statusData.binary.error }}</span>
            </template>
          </span>
        </div>
        <div class="neo-actions">
          <button
            type="button"
            class="neo-btn neo-btn-sm neo-btn-primary"
            :disabled="updatingBinary"
            @click="updateBinary()"
          >
            立即下载 CFST
          </button>
          <button
            type="button"
            class="neo-btn neo-btn-sm"
            @click="dlFallbackOpen = true; activeTab = 'config'"
          >
            配置下载加速
          </button>
        </div>
      </div>
    </div>

    <!-- Last Error Banner -->
    <div
      v-if="!isTaskRunning && statusData.task?.last_error && dismissedTaskError !== statusData.task.last_error"
      class="neo-inline-note"
      data-tone="err"
    >
      <div class="neo-banner-row">
        <div class="neo-banner-main">上次任务异常：{{ statusData.task.last_error }}</div>
        <button
          type="button"
          class="neo-btn neo-btn-sm"
          @click="dismissedTaskError = statusData.task.last_error"
        >
          知道了
        </button>
      </div>
    </div>

    <!-- 4 KPI Cards -->
    <section class="neo-kpi-grid">
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>当前优选 IP</span>
          <span class="neo-pill" :class="statusData.active?.primary_ip ? 'neo-pill-accent' : ''">
            {{ modeLabel(statusData.ip_mode) }}
          </span>
        </div>
        <div class="neo-kpi-val neo-kpi-val-mono">{{ statusData.active?.primary_ip || '未测速' }}</div>
        <div class="neo-kpi-hint neo-tabular">
          <template v-if="statusData.ip_mode === 'dual' && statusData.active?.ipv6">
            IPv6: {{ statusData.active.ipv6 }}
          </template>
          <template v-else-if="statusData.last_run?.finished_at">
            上次 {{ fmtTime(statusData.last_run.finished_at) }}<span v-if="primaryMetrics?.colo"> · {{ primaryMetrics.colo }}</span>
          </template>
          <template v-else>点击右上角「立即测速」获取优选节点</template>
        </div>
      </div>

      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>延迟与下载速度</span>
          <span
            class="neo-pill neo-tabular"
            :class="primaryMetrics ? (primaryMetrics.latency_ms <= 160 ? 'neo-pill-ok' : 'neo-pill-warn') : ''"
          >
            {{ primaryMetrics ? fmtLatency(primaryMetrics.latency_ms) : '--' }}
          </span>
        </div>
        <div class="neo-kpi-val">{{ primaryMetrics ? fmtSpeed(primaryMetrics.speed_mbs) : '--' }}</div>
        <div class="neo-kpi-hint neo-tabular">
          丢包 {{ fmtLoss(primaryMetrics?.loss_rate) }} · IPv4 {{ statusData.results_v4?.length ?? 0 }} / IPv6 {{ statusData.results_v6?.length ?? 0 }} 候选
        </div>
      </div>

      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>托管 Hosts 域名</span>
          <span
            class="neo-pill"
            :class="!statusData.hosts?.writable ? 'neo-pill-err' : statusData.hosts?.in_sync ? 'neo-pill-ok' : 'neo-pill-warn'"
          >
            {{ !statusData.hosts?.writable ? '只读' : statusData.hosts?.in_sync ? '已同步' : '待同步' }}
          </span>
        </div>
        <div class="neo-kpi-val">
          {{ statusData.hosts?.mapped_domain_count ?? 0 }} / {{ statusData.hosts?.target_domain_count ?? 0 }}
        </div>
        <div class="neo-kpi-hint neo-tabular">
          站点 {{ statusData.targets?.selected_site_count ?? 0 }} · 自定义 {{ statusData.targets?.extra_domain_count ?? 0 }} · {{ statusData.hosts?.path || '/etc/hosts' }}
        </div>
      </div>

      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>CFST 与代理继承</span>
          <span class="neo-pill neo-mono" :class="statusData.binary?.sha256_verified ? 'neo-pill-ok' : ''">
            {{ statusData.binary?.os_arch || 'linux/amd64' }}
          </span>
        </div>
        <div class="neo-kpi-val neo-kpi-val-mono">
          {{ statusData.binary?.installed ? (statusData.binary.version || '已安装') : '未安装' }}
        </div>
        <div class="neo-kpi-hint">
          {{ statusData.proxy?.download_route_summary || '直连 GitHub' }} · 测速直连
        </div>
      </div>
    </section>

    <!-- Segmented Tabs -->
    <nav class="neo-tab-groove" aria-label="CloudflareSpeedTest 工作台页签">
      <button
        type="button"
        class="neo-tab-btn"
        :class="{ 'is-active': activeTab === 'overview' }"
        @click="activeTab = 'overview'"
      >
        <span>测速总览 &amp; 优选结果</span>
        <span class="neo-tab-count">{{ totalCandidates }}</span>
      </button>
      <button
        type="button"
        class="neo-tab-btn"
        :class="{ 'is-active': activeTab === 'sites' }"
        @click="activeTab = 'sites'"
      >
        <span>优选站点 &amp; Hosts 映射</span>
        <span class="neo-tab-count">{{ draftResolvedDomains.length }}</span>
      </button>
      <button
        type="button"
        class="neo-tab-btn"
        :class="{ 'is-active': activeTab === 'config' }"
        @click="activeTab = 'config'"
      >
        <span>测速参数 &amp; 调度设置</span>
      </button>
    </nav>

    <!-- Tab 1: Overview & Candidates + Proxy/Logs -->
    <section v-show="activeTab === 'overview'" class="neo-split">
      <div class="neo-stack">
        <div class="neo-surface">
          <div class="neo-sec-head">
            <div>
              <h3 class="neo-sec-title">候选优选 IP 排行</h3>
              <p class="neo-sec-desc">来自最近一次 cfst 测速结果 · 可随时切换任一候选 IP 并写入托管 Hosts</p>
            </div>
            <div class="neo-actions">
              <div class="neo-tab-groove neo-tab-groove-sm" role="tablist" aria-label="IP 协议切换">
                <button
                  type="button"
                  class="neo-tab-btn neo-tab-btn-sm"
                  :class="{ 'is-active': candidateFamily === 'ipv4' }"
                  @click="candidateFamily = 'ipv4'"
                >
                  IPv4 <span class="neo-tab-count">{{ statusData.results_v4?.length ?? 0 }}</span>
                </button>
                <button
                  type="button"
                  class="neo-tab-btn neo-tab-btn-sm"
                  :class="{ 'is-active': candidateFamily === 'ipv6' }"
                  @click="candidateFamily = 'ipv6'"
                >
                  IPv6 <span class="neo-tab-count">{{ statusData.results_v6?.length ?? 0 }}</span>
                </button>
              </div>
              <button
                type="button"
                class="neo-btn neo-btn-sm neo-btn-tonal"
                :disabled="applyingHosts || !hasActiveIPForMode"
                @click="applyHosts({})"
              >
                重放最优 IP
              </button>
              <button type="button" class="neo-btn neo-btn-sm" :disabled="loadingStatus" @click="loadStatus()">
                刷新
              </button>
            </div>
          </div>

          <div class="neo-well">
            <div v-if="activeCandidates.length === 0" class="neo-empty">
              暂无 {{ candidateFamily.toUpperCase() }} 候选测速结果，请点击右上角「立即测速」
            </div>
            <div v-for="(item, idx) in activeCandidates" :key="`${candidateFamily}-${item.ip}`" class="neo-row">
              <div class="neo-row-main">
                <div class="neo-row-top">
                  <span class="neo-rank" :class="{ 'neo-rank-top': (item.rank || idx + 1) === 1 }">
                    #{{ item.rank || idx + 1 }}
                  </span>
                  <span class="neo-row-name neo-mono neo-tabular">{{ item.ip }}</span>
                  <span v-if="item.active" class="neo-badge neo-badge-ok">当前生效</span>
                  <span v-if="item.colo" class="neo-badge neo-badge-info neo-mono">{{ item.colo }}</span>
                </div>
                <div class="neo-row-meta">
                  <span>延迟：{{ fmtLatency(item.latency_ms) }}</span>
                  <span>丢包：{{ fmtLoss(item.loss_rate) }}</span>
                  <span :class="{ 'neo-speed-em': Number(item.speed_mbs) > 0 }">
                    下载：{{ fmtSpeed(item.speed_mbs) }}
                  </span>
                  <span v-if="item.sent > 0">收发：{{ item.received }}/{{ item.sent }}</span>
                </div>
              </div>
              <button
                type="button"
                class="neo-btn neo-btn-sm"
                :class="item.active && statusData.hosts?.in_sync ? '' : 'neo-btn-tonal'"
                :disabled="applyingHosts"
                @click="applyHosts(candidateFamily === 'ipv6' ? { ipv6: item.ip } : { ipv4: item.ip })"
              >
                {{ item.active && statusData.hosts?.in_sync ? '重放 Hosts' : '设为优选并写 Hosts' }}
              </button>
            </div>
          </div>

          <!-- Collapsible Recent Run History -->
          <details class="neo-details">
            <summary class="neo-details-summary">
              <span>最近测速历史</span>
              <span class="neo-badge">{{ statusData.history?.length ?? 0 }} 条记录</span>
            </summary>
            <div class="neo-details-body">
              <div v-if="!statusData.history || statusData.history.length === 0" class="neo-empty">
                暂无测速历史记录
              </div>
              <div v-else class="neo-well">
                <div v-for="run in statusData.history" :key="run.id" class="neo-row">
                  <div class="neo-row-main">
                    <div class="neo-row-top">
                      <span class="neo-mono neo-tabular">{{ fmtTime(run.finished_at || run.started_at) }}</span>
                      <span class="neo-badge">{{ triggerLabel(run.trigger) }}</span>
                      <span class="neo-badge neo-badge-accent">{{ modeLabel(run.ip_mode) }}</span>
                      <span
                        class="neo-badge"
                        :class="run.status === 'success' ? 'neo-badge-ok' : run.status === 'cancelled' ? 'neo-badge-warn' : 'neo-badge-err'"
                      >
                        {{ run.status === 'success' ? '成功' : run.status === 'cancelled' ? '已取消' : '失败' }}
                      </span>
                      <span v-if="run.hosts_applied" class="neo-badge neo-badge-ok">已写 Hosts</span>
                    </div>
                    <div class="neo-row-meta">
                      <span v-if="run.best_ipv4" class="neo-mono">v4: {{ run.best_ipv4 }}</span>
                      <span v-if="run.best_ipv6" class="neo-mono">v6: {{ run.best_ipv6 }}</span>
                      <span v-if="run.best_latency_ms > 0">{{ fmtLatency(run.best_latency_ms) }}</span>
                      <span v-if="run.best_speed_mbs > 0">{{ fmtSpeed(run.best_speed_mbs) }}</span>
                      <span v-if="run.duration_ms > 0">耗时 {{ (run.duration_ms / 1000).toFixed(1) }}s</span>
                      <span v-if="run.error" style="color: var(--neo-err)">{{ run.error }}</span>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </details>
        </div>
      </div>

      <!-- Right Column: Proxy/Binary Env Summary + Live Ring-Buffer Logs -->
      <div class="neo-surface">
        <div class="neo-sec-head">
          <div>
            <h3 class="neo-sec-title">CFST 与 Neo 代理运行环境</h3>
            <p class="neo-sec-desc">下载自动继承代理且密码脱敏 · 测速进程强制直连 Cloudflare</p>
          </div>
        </div>
        <div class="neo-well neo-well-compact">
          <div class="neo-kv-line">
            <span class="neo-kv-key">CFST 二进制</span>
            <span class="neo-kv-val neo-mono">
              {{ statusData.binary?.installed ? `${statusData.binary.name || 'cfst'} ${statusData.binary.version || ''}` : '未安装' }}
              <span v-if="statusData.binary?.sha256_verified" class="neo-badge neo-badge-ok">SHA-256</span>
            </span>
          </div>
          <div v-if="statusData.binary?.binary_path" class="neo-kv-line">
            <span class="neo-kv-key">程序路径</span>
            <span class="neo-kv-val neo-mono">{{ statusData.binary.binary_path }}</span>
          </div>
          <div v-if="statusData.binary?.error" class="neo-kv-line">
            <span class="neo-kv-key">最近 CFST 错误</span>
            <span class="neo-kv-val" style="color: var(--neo-err)">{{ statusData.binary.error }}</span>
          </div>
          <div class="neo-kv-line">
            <span class="neo-kv-key">IP 数据集</span>
            <span class="neo-kv-val neo-tabular">
              IPv4 {{ statusData.binary?.ip_v4_lines ?? 0 }} 段 · IPv6 {{ statusData.binary?.ip_v6_lines ?? 0 }} 段
            </span>
          </div>
          <div class="neo-kv-line">
            <span class="neo-kv-key">Neo 全局代理 / API</span>
            <span class="neo-kv-val">
              {{ statusData.proxy?.neo_host_proxy_enabled ? '已启用' : '未启用' }} · {{ statusData.proxy?.api_route_summary || '直连' }}
            </span>
          </div>
          <div class="neo-kv-line">
            <span class="neo-kv-key">二进制下载路由</span>
            <span class="neo-kv-val neo-mono">{{ statusData.proxy?.download_route_summary || '直连 GitHub' }}</span>
          </div>
          <div class="neo-kv-line">
            <span class="neo-kv-key">测速隔离策略</span>
            <span class="neo-kv-val">强制清除代理环境变量，直连测速</span>
          </div>
        </div>

        <div class="neo-divider" />

        <div class="neo-sec-head">
          <div>
            <h3 class="neo-sec-title neo-mono">实时日志 · plugin:{{ statusData.plugin_id || 'CloudflareSpeedTest' }}</h3>
            <p class="neo-sec-desc">环形缓冲最近日志 · 代理凭据已强制脱敏</p>
          </div>
          <button type="button" class="neo-btn neo-btn-sm" :disabled="loadingStatus" @click="loadStatus()">
            刷新日志
          </button>
        </div>
        <div ref="logWellRef" class="neo-log-well">
          <div v-if="!statusData.logs || statusData.logs.length === 0" class="neo-empty">暂无日志</div>
          <div
            v-for="(log, idx) in statusData.logs"
            :key="idx"
            class="neo-log-line"
            :data-level="log.level"
          >
            <span class="neo-log-ts">{{ log.timestamp }}</span>
            [{{ log.level }}] {{ log.message }}
          </div>
        </div>
      </div>
    </section>

    <!-- Tab 2: Site Selector & Hosts Mapping (Solving Issue #248) -->
    <section v-show="activeTab === 'sites'" class="neo-stack">
      <!-- Hosts Writability & Sync Diagnostic Banner -->
      <div
        class="neo-inline-note"
        :data-tone="!statusData.hosts?.writable ? 'err' : sitesDirty || !statusData.hosts?.in_sync ? 'warn' : statusData.hosts?.managed_active ? 'ok' : 'info'"
      >
        <div class="neo-banner-row">
          <div class="neo-banner-main">
            <template v-if="!statusData.hosts?.writable">
              {{ isDockerInternalHosts ? 'Docker 容器内部 Hosts 文件' : '目标 Hosts 文件' }} <span class="neo-mono">{{ statusData.hosts?.path || '/etc/hosts' }}</span> 当前不可写
              （{{ statusData.hosts?.error || '权限不足或容器只读挂载' }}）。请检查容器挂载权限，或点击右侧复制 Hosts / Docker extra_hosts 片段。
            </template>
            <template v-else-if="sitesDirty">
              当前有未保存的站点/域名绑定变更，请点击下方「保存站点绑定」、「仅重放当前最优 IP 到 Hosts」或「立即测速并更新 Hosts」。
            </template>
            <template v-else-if="!statusData.hosts?.in_sync">
              {{ isDockerInternalHosts ? 'Docker 容器内部 Hosts 文件' : '目标 Hosts 文件' }} <span class="neo-mono">{{ statusData.hosts?.path || '/etc/hosts' }}</span> 与当前优选 IP 或勾选站点存在差异，建议点击「仅重放当前最优 IP 到 Hosts」立即同步。
            </template>
            <template v-else-if="statusData.hosts?.managed_active">
              {{ isDockerInternalHosts ? 'Docker 容器内部 Hosts 文件' : '目标 Hosts 文件' }} <span class="neo-mono">{{ statusData.hosts?.path || '/etc/hosts' }}</span> 可写且已同步{{ isDockerInternalHosts ? '（容器重启后启动自动回写）' : '' }}
              · 当前托管 {{ statusData.hosts?.mapped_domain_count ?? 0 }} 个域名
              <span v-if="statusData.hosts?.last_applied_at"> · 上次写入 {{ fmtTime(statusData.hosts.last_applied_at) }}</span>。
            </template>
            <template v-else>
              {{ isDockerInternalHosts ? 'Docker 容器内部 Hosts 文件' : '目标 Hosts 文件' }} <span class="neo-mono">{{ statusData.hosts?.path || '/etc/hosts' }}</span> 可写 · 尚未写入托管区块。勾选需要加速的站点即可一键生成映射。
            </template>
          </div>
          <button
            v-if="!statusData.hosts?.writable"
            type="button"
            class="neo-btn neo-btn-sm neo-btn-tonal"
            @click="openHostsFallbackModal('Hosts 只读环境 · 手动配置指引', statusData.hosts?.error || '')"
          >
            复制 Hosts / Docker 指引
          </button>
        </div>
      </div>

      <div v-if="statusData.hosts?.writable && isDockerInternalHosts" class="neo-inline-note" data-tone="info">
        <div class="neo-banner-row">
          <div class="neo-banner-main">
            {{ statusData.hosts?.scope_note || '当前运行于 Docker 容器内且未挂载外部宿主机 hosts：优选 IP 优先写入容器内部 /etc/hosts 立即对 MoviePilot 生效（容器重启后插件启动将自动回写）；如需同步至宿主机或其他容器，请挂载宿主机 hosts 或使用 Docker extra_hosts。' }}
          </div>
          <button
            type="button"
            class="neo-btn neo-btn-sm"
            @click="openHostsFallbackModal('Docker 外部 Hosts / extra_hosts 参考', statusData.hosts?.scope_note || '')"
          >
            Docker extra_hosts 指引
          </button>
        </div>
      </div>
      <div
        v-else-if="statusData.hosts?.writable && statusData.hosts?.in_docker && statusData.hosts?.external_hosts_mounted && statusData.hosts?.scope_note"
        class="neo-inline-note"
        data-tone="ok"
      >
        {{ statusData.hosts.scope_note }}
      </div>

      <div v-if="sitesData.site_source_ok === false" class="neo-inline-note" data-tone="warn">
        <div class="neo-banner-row">
          <div class="neo-banner-main">
            读取 Neo 站点管理列表失败：{{ sitesData.site_source_error || '请检查 site:read 权限' }}（您仍可使用下方「额外自定义域名」）
          </div>
          <button type="button" class="neo-btn neo-btn-sm" :disabled="loadingSites" @click="loadSites(true)">重试</button>
        </div>
      </div>

      <div v-if="sitesData.orphaned_site_ids && sitesData.orphaned_site_ids.length > 0" class="neo-inline-note" data-tone="warn">
        检测到 {{ sitesData.orphaned_site_ids.length }} 个已从 Neo 站点管理移除的历史绑定站点，重新保存绑定后将自动清理。
      </div>

      <div class="neo-split">
        <!-- Left: Site Selector + Collapsible Extra Custom Domains -->
        <div class="neo-surface">
          <div class="neo-sec-head">
            <div>
              <h3 class="neo-sec-title">站点优选 Hosts 绑定（Neo 站点管理）</h3>
              <p class="neo-sec-desc">直接勾选目标站点并自动提取域名，彻底告别手动维护 Hosts 文本</p>
            </div>
            <div class="neo-actions">
              <button
                type="button"
                class="neo-btn neo-btn-sm neo-btn-tonal"
                :disabled="probingSites || loadingSites"
                @click="probeSites"
              >
                {{ probingSites ? '探测中...' : '检测 CF 站点' }}
              </button>
              <button
                type="button"
                class="neo-btn neo-btn-sm"
                :disabled="loadingSites"
                @click="loadSites(true)"
              >
                刷新站点
              </button>
            </div>
          </div>

          <div class="neo-filter-row">
            <input
              v-model="siteSearch"
              type="text"
              class="neo-input neo-grow"
              placeholder="筛选站点名称或域名..."
            />
            <select v-model="siteFilter" class="neo-select">
              <option value="all">全部站点 ({{ sitesData.sites?.length ?? 0 }})</option>
              <option value="selected">已勾选 ({{ draftSiteIds.length }})</option>
              <option value="enabled">仅启用站点</option>
              <option value="cf">仅 Cloudflare 站点</option>
              <option value="mapped">已写入 Hosts</option>
              <option value="invalid">不可绑定 ({{ invalidSiteCount }})</option>
            </select>
          </div>

          <div class="neo-sec-head">
            <div class="neo-actions">
              <button type="button" class="neo-btn neo-btn-sm" @click="selectAllValid">全选有效</button>
              <button type="button" class="neo-btn neo-btn-sm" @click="selectEnabledValid">仅选启用</button>
              <button
                type="button"
                class="neo-btn neo-btn-sm neo-btn-tonal"
                :disabled="!hasAnyCFDetected"
                :title="hasAnyCFDetected ? '快速选中所有检测为 Cloudflare CDN 的站点' : '请先点击「检测 CF 站点」'"
                @click="selectCFDetected"
              >
                仅选 CF 站点
              </button>
              <button type="button" class="neo-btn neo-btn-sm" @click="clearSiteSelection">清空</button>
            </div>
            <span class="neo-help neo-tabular">
              已选 {{ draftSiteIds.length }} / {{ validSiteCount }} 有效站点
              <span v-if="invalidSiteCount > 0"> · {{ invalidSiteCount }} 不可绑定</span>
            </span>
          </div>

          <div class="neo-well">
            <div v-if="loadingSites && (!sitesData.sites || sitesData.sites.length === 0)" class="neo-empty">
              正在从 Neo 站点管理读取站点列表...
            </div>
            <div v-else-if="filteredSites.length === 0" class="neo-empty">
              暂无匹配的站点记录；可在 Neo「站点管理」添加站点，或在下方添加额外自定义域名
            </div>
            <label
              v-for="site in filteredSites"
              :key="site.id"
              class="neo-row"
              :class="site.host_valid ? 'neo-row-clickable' : 'neo-row-disabled'"
            >
              <div class="neo-site-left">
                <input
                  type="checkbox"
                  class="neo-check"
                  :checked="selectedSiteIdSet.has(Number(site.id))"
                  :disabled="!site.host_valid"
                  @change="toggleSiteId(Number(site.id), ($event.target as HTMLInputElement).checked)"
                />
                <div class="neo-row-main">
                  <div class="neo-row-top">
                    <span class="neo-row-name">{{ site.name || `站点 #${site.id}` }}</span>
                    <span class="neo-badge" :class="site.enabled ? 'neo-badge-ok' : ''">
                      {{ site.enabled ? '启用' : '停用' }}
                    </span>
                    <span v-if="site.public" class="neo-badge">公开</span>
                    <span v-if="site.rss" class="neo-badge">RSS</span>
                    <span v-if="site.cf_detected === true" class="neo-badge neo-badge-accent" title="已检测到 Cloudflare CDN 响应头">
                      Cloudflare
                    </span>
                    <span v-else-if="site.cf_detected === false" class="neo-badge" title="探测非 Cloudflare CDN">
                      非 CF
                    </span>
                    <span class="neo-badge" :class="hostsStatusLabel(site.hosts_status).cls">
                      {{ hostsStatusLabel(site.hosts_status).text }}
                    </span>
                  </div>
                  <div class="neo-row-meta">
                    <span class="neo-mono">{{ site.host || site.domain || '未填写域名' }}</span>
                    <span v-if="site.applied_ipv4" class="neo-mono">v4: {{ site.applied_ipv4 }}</span>
                    <span v-if="site.applied_ipv6" class="neo-mono">v6: {{ site.applied_ipv6 }}</span>
                    <span v-if="!site.host_valid" style="color: var(--neo-err)">
                      {{ site.invalid_reason || '域名无效或为 IP 地址，无法写入 Hosts' }}
                    </span>
                  </div>
                </div>
              </div>
            </label>
          </div>

          <!-- Optional Collapsible Extra Custom Domains -->
          <details class="neo-details" :open="extraOpen" @toggle="extraOpen = ($event.target as HTMLDetailsElement).open">
            <summary class="neo-details-summary">
              <span>额外自定义域名（可选）</span>
              <span class="neo-badge">{{ parsedExtraDomains.valid.length }} 个域名</span>
            </summary>
            <div class="neo-details-body">
              <p class="neo-sec-desc">用于添加不在 Neo 站点管理中的 Cloudflare 域名（每行一个或逗号分隔，支持 # 注释）</p>
              <textarea
                v-model="draftExtraText"
                class="neo-textarea neo-mono"
                rows="4"
                placeholder="例如：&#10;api.themoviedb.org&#10;image.tmdb.org&#10;# 支持井号注释"
                @input="sitesDirty = true"
              />
              <div v-if="parsedExtraDomains.invalid.length > 0" class="neo-inline-note" data-tone="warn">
                以下条目格式无效或为 IP 地址，保存时将被跳过：<span class="neo-mono">{{ parsedExtraDomains.invalid.join(', ') }}</span>
              </div>
              <div v-if="parsedExtraDomains.duplicates.length > 0" class="neo-help">
                已自动去重（上方已勾选站点包含）：<span class="neo-mono">{{ parsedExtraDomains.duplicates.join(', ') }}</span>
              </div>
            </div>
          </details>
        </div>

        <!-- Right: Live Managed Hosts Block Preview & Actions -->
        <div class="neo-surface">
          <div class="neo-sec-head">
            <div>
              <h3 class="neo-sec-title">Hosts 托管区块预览</h3>
              <p class="neo-sec-desc">仅管理专用标记区间内条目，不改动 Hosts 其余内容</p>
            </div>
            <div class="neo-actions">
              <span v-if="sitesDirty" class="neo-badge neo-badge-warn">未保存变更</span>
              <button
                type="button"
                class="neo-btn neo-btn-sm"
                @click="handleCopySnippet('托管 Hosts 片段', liveHostsPreview)"
              >
                复制片段
              </button>
              <button
                type="button"
                class="neo-btn neo-btn-sm"
                @click="openHostsFallbackModal('Hosts 片段与 Docker extra_hosts', '')"
              >
                Docker 格式
              </button>
            </div>
          </div>

          <pre class="neo-pre">{{ liveHostsPreview }}</pre>

          <div class="neo-hosts-actions">
            <button
              type="button"
              class="neo-btn neo-btn-primary"
              :disabled="isTaskRunning || triggeringRun || savingBindings"
              @click="runSpeedtest(true, true)"
            >
              {{ isTaskRunning ? '任务运行中...' : '立即测速并更新 Hosts' }}
            </button>
            <button
              type="button"
              class="neo-btn neo-btn-tonal"
              :disabled="applyingHosts || savingBindings || !hasActiveIPForMode || draftResolvedDomains.length === 0"
              :title="!hasActiveIPForMode ? '尚无优选 IP，请先执行一次测速' : ''"
              @click="replayCurrentIPToHosts"
            >
              {{ applyingHosts || savingBindings ? '写入中...' : '仅重放当前最优 IP 到 Hosts' }}
            </button>
            <div class="neo-hosts-actions-row">
              <button
                type="button"
                class="neo-btn"
                :disabled="savingBindings"
                @click="saveBindings(false)"
              >
                {{ savingBindings ? '保存中...' : '保存站点绑定' }}
              </button>
              <button
                type="button"
                class="neo-btn"
                :disabled="restoringHosts || !statusData.hosts?.has_backup"
                @click="confirmModal = 'restore'"
              >
                恢复备份
              </button>
              <button
                type="button"
                class="neo-btn neo-btn-danger-soft"
                :disabled="clearingHosts || !statusData.hosts?.managed_active"
                @click="confirmModal = 'clear'"
              >
                清理托管 Hosts 条目
              </button>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Tab 3: Config (Grouped Quiet Workbench Settings) -->
    <section v-show="activeTab === 'config'" class="neo-surface">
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
          <input v-model="configForm.enabled" type="checkbox" class="neo-switch" />
        </label>

        <label class="neo-switch-card">
          <div>
            <div class="neo-label">测速完成后自动写入 Hosts</div>
            <div class="neo-help">自动将最优 IP 写入目标 Hosts 文件的托管区块</div>
          </div>
          <input v-model="configForm.auto_update_hosts" type="checkbox" class="neo-switch" />
        </label>

        <div class="neo-field-group">
          <label class="neo-label">定时测速周期 (5 段 Cron)</label>
          <input v-model="configForm.cron" type="text" class="neo-input neo-mono" placeholder="0 4 * * *" />
          <span class="neo-help">示例：每天 04:00 为 <span class="neo-mono">0 4 * * *</span>，每 12 小时为 <span class="neo-mono">0 */12 * * *</span></span>
        </div>

        <label class="neo-switch-card">
          <div>
            <div class="neo-label">推送结果通知</div>
            <div class="neo-help">测速完成或异常时通过 Neo 通知渠道发送摘要</div>
          </div>
          <input v-model="configForm.notify" type="checkbox" class="neo-switch" />
        </label>

        <div class="neo-field-group neo-span-2">
          <label class="neo-label">目标 Hosts 文件路径（可选）</label>
          <input
            v-model="configForm.hosts_path"
            type="text"
            class="neo-input neo-mono"
            placeholder="留空默认 /etc/hosts（Docker 挂载自定义路径时可填写，如 /config/hosts）"
          />
        </div>
      </div>

      <div class="neo-divider" />

      <div class="neo-sec-head">
        <div>
          <h3 class="neo-sec-title">CloudflareST (cfst) 测速参数</h3>
          <p class="neo-sec-desc">支持 IPv4 / IPv6 / 双栈独立测速；开启仅测延迟 (-dd) 可数秒完成优选</p>
        </div>
      </div>

      <div class="neo-form-grid">
        <div class="neo-field-group">
          <label class="neo-label">IP 协议模式</label>
          <select v-model="configForm.ip_mode" class="neo-select">
            <option value="ipv4">仅 IPv4（推荐）</option>
            <option value="ipv6">仅 IPv6</option>
            <option value="dual">IPv4 + IPv6 双栈（分别独立测速）</option>
          </select>
        </div>

        <div class="neo-field-group">
          <label class="neo-label">下载测速地址 (-url，可选)</label>
          <input
            v-model="configForm.test_url"
            type="text"
            class="neo-input neo-mono"
            placeholder="留空使用 cfst 内置默认测速地址"
          />
        </div>
      </div>

      <div class="neo-form-grid-3">
        <div class="neo-field-group">
          <label class="neo-label">延迟并发数 (-n)</label>
          <input v-model.number="configForm.test_threads" type="number" min="1" max="1000" class="neo-input neo-tabular" />
          <span class="neo-help">1–1000（低配设备建议 100–200）</span>
        </div>
        <div class="neo-field-group">
          <label class="neo-label">延迟测试次数 (-t)</label>
          <input v-model.number="configForm.ping_times" type="number" min="1" max="20" class="neo-input neo-tabular" />
        </div>
        <div class="neo-field-group">
          <label class="neo-label">测速端口 (-tp)</label>
          <input v-model.number="configForm.test_port" type="number" min="1" max="65535" class="neo-input neo-tabular" />
        </div>
        <div class="neo-field-group">
          <label class="neo-label">平均延迟上限 ms (-tl)</label>
          <input v-model.number="configForm.max_latency_ms" type="number" min="10" max="9999" class="neo-input neo-tabular" />
        </div>
        <div class="neo-field-group">
          <label class="neo-label">丢包率上限 (-tlr)</label>
          <input v-model.number="configForm.max_loss_rate" type="number" min="0" max="1" step="0.05" class="neo-input neo-tabular" />
          <span class="neo-help">0.00–1.00（默认 0.25）</span>
        </div>
        <div class="neo-field-group">
          <label class="neo-label">下载速度下限 MB/s (-sl)</label>
          <input v-model.number="configForm.min_speed_mbs" type="number" min="0" max="1000" step="0.5" class="neo-input neo-tabular" />
          <span class="neo-help">0 表示不限速下限</span>
        </div>
        <div class="neo-field-group">
          <label class="neo-label">下载测速 IP 数 (-dn)</label>
          <input v-model.number="configForm.download_count" type="number" min="1" max="50" class="neo-input neo-tabular" />
        </div>
        <div class="neo-field-group">
          <label class="neo-label">单 IP 下载时长秒 (-dt)</label>
          <input v-model.number="configForm.download_time" type="number" min="1" max="60" class="neo-input neo-tabular" />
        </div>
        <div class="neo-field-group">
          <label class="neo-label">单次任务超时（秒）</label>
          <input v-model.number="configForm.timeout_seconds" type="number" min="30" max="900" class="neo-input neo-tabular" />
        </div>
      </div>

      <div class="neo-form-grid">
        <label class="neo-switch-card">
          <div>
            <div class="neo-label">仅测延迟模式 (-dd)</div>
            <div class="neo-help">跳过下载测速，仅按延迟与丢包率快速优选</div>
          </div>
          <input v-model="configForm.disable_download" type="checkbox" class="neo-switch" />
        </label>

        <label class="neo-switch-card">
          <div>
            <div class="neo-label">HTTPing 测速模式 (-httping)</div>
            <div class="neo-help">使用 HTTPing 测延迟，支持配合下方地区码过滤</div>
          </div>
          <input v-model="configForm.httping" type="checkbox" class="neo-switch" />
        </label>

        <label class="neo-switch-card">
          <div>
            <div class="neo-label">测速全部 IP (-allip)</div>
            <div class="neo-help">测试 IP 段内全部地址（耗时明显增加，默认关闭）</div>
          </div>
          <input v-model="configForm.all_ip" type="checkbox" class="neo-switch" />
        </label>

        <div class="neo-field-group">
          <label class="neo-label">匹配指定机房地区码 (-cfcolo)</label>
          <input
            v-model="configForm.cf_colo"
            type="text"
            class="neo-input neo-mono"
            placeholder="例如 HKG,NRT,SIN（需配合 HTTPing 或支持机房返回）"
          />
        </div>

        <div class="neo-field-group neo-span-2">
          <label class="neo-label">额外命令行参数（可选）</label>
          <input
            v-model="configForm.additional_args"
            type="text"
            class="neo-input neo-mono"
            placeholder="例如 -httping-code 200（禁止包含 shell 元字符）"
          />
          <span class="neo-help">由 Go 服务端安全拆分 argv 透传，绝不经过 shell 解析</span>
        </div>
      </div>

      <div class="neo-divider" />

      <div class="neo-well neo-well-compact">
        <div class="neo-kv-line">
          <span class="neo-kv-key">Neo 全局代理 (metadata:read)</span>
          <span class="neo-kv-val">
            <span class="neo-badge" :class="statusData.proxy?.neo_host_proxy_enabled ? 'neo-badge-ok' : ''">
              {{ statusData.proxy?.neo_host_proxy_enabled ? '已开启' : '未开启' }}
            </span>
          </span>
        </div>
        <div class="neo-kv-line">
          <span class="neo-kv-key">GitHub Releases API 路由</span>
          <span class="neo-kv-val">{{ statusData.proxy?.api_route_summary || '直连 GitHub API' }}</span>
        </div>
        <div class="neo-kv-line">
          <span class="neo-kv-key">CFST 二进制下载路由</span>
          <span class="neo-kv-val neo-mono">{{ statusData.proxy?.download_route_summary || '直连 GitHub' }}</span>
        </div>
        <div class="neo-kv-line">
          <span class="neo-kv-key">生效 github_proxy</span>
          <span class="neo-kv-val neo-mono">
            {{ statusData.proxy?.effective_github_proxy || '未配置' }}
            <span v-if="sourceLabel(statusData.proxy?.github_proxy_source)" class="neo-badge">
              {{ sourceLabel(statusData.proxy?.github_proxy_source) }}
            </span>
          </span>
        </div>
        <div class="neo-kv-line">
          <span class="neo-kv-key">生效 proxy_host（已脱敏）</span>
          <span class="neo-kv-val neo-mono">
            {{ statusData.proxy?.effective_proxy_host_masked || '未配置' }}
            <span v-if="sourceLabel(statusData.proxy?.proxy_host_source)" class="neo-badge">
              {{ sourceLabel(statusData.proxy?.proxy_host_source) }}
            </span>
          </span>
        </div>
        <div class="neo-kv-line">
          <span class="neo-kv-key">默认策略</span>
          <span class="neo-kv-val">优先使用系统环境变量，可选填写下方下载加速兜底；测速子进程始终强制直连</span>
        </div>
      </div>

      <details class="neo-details" :open="dlFallbackOpen" @toggle="dlFallbackOpen = ($event.target as HTMLDetailsElement).open">
        <summary class="neo-details-summary">
          <span>CFST 下载加速兜底（可选 · 仅用于下载压缩包）</span>
          <span class="neo-badge" :class="hasDownloadFallback ? 'neo-badge-info' : ''">
            {{ hasDownloadFallback ? '已配置兜底' : '默认留空' }}
          </span>
        </summary>
        <div class="neo-details-body">
          <p class="neo-sec-desc">
            Neo 宿主会隔离插件子进程环境变量且 <span class="neo-mono">/host/v1/net/fetch</span> 仅支持文本 JSON，无法透传二进制压缩包。若直连下载 GitHub 压缩包超时，可在此填写加速前缀或代理地址；留空时保持直连。测速进程始终强制清除代理并直连 Cloudflare。
          </p>
          <div class="neo-form-grid">
            <div class="neo-field-group">
              <label class="neo-label">GitHub 下载加速前缀（可选）</label>
              <input
                v-model="configForm.download_github_proxy"
                type="text"
                class="neo-input neo-mono"
                placeholder="例如 https://gh-proxy.com/"
              />
              <span class="neo-help">仅拼接到 GitHub Release 下载 URL，不向镜像站发送任何 Token</span>
            </div>
            <div class="neo-field-group">
              <label class="neo-label">下载代理地址（可选）</label>
              <input
                v-model="configForm.download_proxy_host"
                type="text"
                class="neo-input neo-mono"
                placeholder="例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:7891"
              />
              <span class="neo-help">支持 http/https/socks5/socks5h；凭据自动脱敏存储，留空保存可清除</span>
            </div>
          </div>
        </div>
      </details>

      <div v-if="configFeedback" class="neo-inline-note" :data-tone="configFeedback.ok ? 'ok' : 'err'">
        {{ configFeedback.text }}
      </div>

      <div class="neo-actions">
        <button type="button" class="neo-btn" @click="resetDefaultCFSTParams">恢复默认参数</button>
        <button type="button" class="neo-btn neo-btn-tonal" :disabled="savingConfig" @click="saveConfig(false)">
          {{ savingConfig ? '保存中...' : '保存配置' }}
        </button>
        <button
          type="button"
          class="neo-btn neo-btn-primary"
          :disabled="savingConfig || isTaskRunning"
          @click="saveConfig(true)"
        >
          {{ savingConfig ? '保存中...' : '保存并立即测速' }}
        </button>
      </div>
    </section>

    <!-- Modals (Keep inside .neo-wb in Shadow DOM so ui/dist/style.css applies) -->
    <Teleport :to="bridge.portalRoot" :disabled="bridge.mode === 'shadow'">
      <div v-if="confirmModal === 'clear'" class="neo-modal-mask" @click.self="confirmModal = null">
        <div class="neo-modal neo-modal-sm">
          <div class="neo-modal-head">
            <h3 class="neo-modal-title">确认清理托管 Hosts 条目</h3>
            <button type="button" class="neo-btn neo-btn-sm" @click="confirmModal = null">取消</button>
          </div>
          <p class="neo-sec-desc">
            此操作仅移除 <span class="neo-mono">{{ statusData.hosts?.path || '/etc/hosts' }}</span> 中位于
            <span class="neo-mono">CloudflareSpeedTest START/END</span> 标记区间内的映射条目，不会改动文件内其他内容。
          </p>
          <div class="neo-actions" style="justify-content: flex-end">
            <button type="button" class="neo-btn" @click="confirmModal = null">取消</button>
            <button
              type="button"
              class="neo-btn neo-btn-danger-soft"
              :disabled="clearingHosts"
              @click="confirmClearHosts"
            >
              {{ clearingHosts ? '清理中...' : '确认清理' }}
            </button>
          </div>
        </div>
      </div>

      <div v-if="confirmModal === 'restore'" class="neo-modal-mask" @click.self="confirmModal = null">
        <div class="neo-modal neo-modal-sm">
          <div class="neo-modal-head">
            <h3 class="neo-modal-title">确认从备份恢复 Hosts</h3>
            <button type="button" class="neo-btn neo-btn-sm" @click="confirmModal = null">取消</button>
          </div>
          <p class="neo-sec-desc">
            将使用插件上次写入前自动生成的 <span class="neo-mono">.bak</span> 备份覆盖恢复
            <span class="neo-mono">{{ statusData.hosts?.path || '/etc/hosts' }}</span>，确定继续？
          </p>
          <div class="neo-actions" style="justify-content: flex-end">
            <button type="button" class="neo-btn" @click="confirmModal = null">取消</button>
            <button
              type="button"
              class="neo-btn neo-btn-primary"
              :disabled="restoringHosts"
              @click="confirmRestoreHosts"
            >
              {{ restoringHosts ? '恢复中...' : '确认恢复备份' }}
            </button>
          </div>
        </div>
      </div>

      <div v-if="fallbackModal" class="neo-modal-mask" @click.self="fallbackModal = null">
        <div class="neo-modal">
          <div class="neo-modal-head">
            <h3 class="neo-modal-title">{{ fallbackModal.title }}</h3>
            <button type="button" class="neo-btn neo-btn-sm" @click="fallbackModal = null">关闭</button>
          </div>
          <div v-if="fallbackModal.errorText" class="neo-inline-note" data-tone="warn">
            {{ fallbackModal.errorText }}
          </div>
          <div class="neo-sec-head">
            <strong class="neo-mono">/etc/hosts 托管区块</strong>
            <button
              type="button"
              class="neo-btn neo-btn-sm neo-btn-primary"
              @click="handleCopySnippet('Hosts 区块', fallbackModal.hostsBlock)"
            >
              复制 Hosts 片段
            </button>
          </div>
          <pre class="neo-pre">{{ fallbackModal.hostsBlock }}</pre>

          <div class="neo-sec-head">
            <strong class="neo-mono">Docker Compose extra_hosts 格式</strong>
            <button
              type="button"
              class="neo-btn neo-btn-sm neo-btn-tonal"
              @click="handleCopySnippet('Docker extra_hosts', formatDockerYaml(fallbackModal.dockerLines))"
            >
              复制 Docker YAML
            </button>
          </div>
          <pre class="neo-pre">{{ formatDockerYaml(fallbackModal.dockerLines) }}</pre>
        </div>
      </div>
    </Teleport>
  </div>
</template>
