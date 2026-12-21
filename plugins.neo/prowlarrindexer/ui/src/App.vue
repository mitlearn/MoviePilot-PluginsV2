<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import type { IndexerBridge, ThemeMode } from './bridge'

const props = defineProps<{ bridge: IndexerBridge }>()

const theme = ref<ThemeMode>(props.bridge.getTheme())
const activeTab = ref<'bridge' | 'sandbox' | 'config'>('bridge')
const loadingStatus = ref(false)
const syncing = ref(false)
const exporting = ref(false)
const testing = ref(false)
const saving = ref(false)
const searching = ref(false)

const statusData = ref<any>({
  plugin_id: 'ProwlarrIndexer',
  plugin_name: 'Prowlarr索引器',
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
})

const filterQuery = ref('')
const filterPrivacy = ref('all')
const filterCategory = ref('all')

const trialKeyword = ref('')
const trialMtype = ref('')
const trialIndexer = ref('')
const trialSearched = ref(false)
const trialError = ref('')
const trialMeta = ref<{ effective_keyword?: string; neolex_hint?: string }>({})
const trialItems = ref<any[]>([])

const form = reactive({
  enabled: false,
  music_enabled: false,
  host: '',
  api_key: '',
  cron: '0 */12 * * *',
  proxy: false,
})
const hasSavedKey = ref(false)
const maskedKeyHint = ref('')
const testFeedback = ref<{ ok: boolean; text: string } | null>(null)

const exportModalOpen = ref(false)
const exportData = ref<any>(null)
const rssModalOpen = ref(false)
const rssModalInfo = ref<{ name: string; rss_url: string } | null>(null)

let unsubTheme: (() => void) | null = null

const statusPill = computed(() => {
  if (!statusData.value.enabled) return { cls: 'neo-pill-warn', text: '业务已停用' }
  if (statusData.value.online === false) return { cls: 'neo-pill-err', text: '连接异常' }
  return { cls: 'neo-pill-ok', text: '进程运行中' }
})

const filteredIndexers = computed(() => {
  const kw = filterQuery.value.trim().toLowerCase()
  return (statusData.value.indexers || []).filter((item: any) => {
    if (kw) {
      const hay = `${item.name} ${item.domain} ${item.indexer_id}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    if (filterPrivacy.value !== 'all' && String(item.privacy || '').toLowerCase() !== filterPrivacy.value) {
      return false
    }
    if (filterCategory.value !== 'all' && !(item.categories || []).includes(filterCategory.value)) {
      return false
    }
    return true
  })
})

function categoryLabel(cat: string): string {
  if (cat === 'movie') return '电影'
  if (cat === 'tv') return '剧集'
  if (cat === 'music') return '音乐'
  return cat
}

function formatSize(bytes: number): string {
  const n = Number(bytes || 0)
  if (n <= 0) return '0 MB'
  if (n >= 1024 ** 3) return `${(n / 1024 ** 3).toFixed(2)} GB`
  return `${(n / 1024 ** 2).toFixed(1)} MB`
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

async function loadStatus() {
  loadingStatus.value = true
  try {
    const res = await props.bridge.fetchJSON('/status')
    if (res?.data) {
      statusData.value = res.data
    }
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '获取状态失败')
  } finally {
    loadingStatus.value = false
  }
}

async function loadConfig() {
  try {
    const res = await props.bridge.fetchJSON('/config')
    const cfg = res?.data
    if (cfg) {
      form.enabled = Boolean(cfg.enabled)
      form.music_enabled = Boolean(cfg.music_enabled)
      form.host = String(cfg.host || '')
      form.api_key = ''
      form.cron = String(cfg.cron || '0 */12 * * *')
      form.proxy = Boolean(cfg.proxy)
      hasSavedKey.value = Boolean(cfg.has_api_key)
      maskedKeyHint.value = String(cfg.api_key_masked || '')
    }
  } catch {
    // Keep silent if config isn't initialized yet
  }
}

async function syncIndexers() {
  syncing.value = true
  try {
    const res = await props.bridge.fetchJSON('/sync', { method: 'POST', body: {} })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || '同步失败')
    } else {
      props.bridge.toast('success', res.message || '索引器同步完成')
    }
    await loadStatus()
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '同步请求失败')
  } finally {
    syncing.value = false
  }
}

async function openExportModal() {
  exporting.value = true
  try {
    const res = await props.bridge.fetchJSON('/export-overlay')
    if (!res?.success || !res?.data) {
      props.bridge.toast('error', res?.message || '导出失败')
      return
    }
    exportData.value = res.data
    exportModalOpen.value = true
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '导出失败')
  } finally {
    exporting.value = false
  }
}

async function handleCopyRSS(item: any) {
  try {
    const res = await props.bridge.fetchJSON(`/rss-url?indexer_id=${encodeURIComponent(item.indexer_id)}`)
    if (!res?.success || !res?.data?.rss_url) {
      props.bridge.toast('error', res?.message || '获取 RSS 地址失败')
      return
    }
    const ok = await copyText(res.data.rss_url)
    if (ok) {
      props.bridge.toast('success', `已复制 ${item.name} 的 Torznab RSS 地址`)
    } else {
      rssModalInfo.value = { name: item.name, rss_url: res.data.rss_url }
      rssModalOpen.value = true
    }
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '获取 RSS 地址失败')
  }
}

async function runTrialSearch() {
  const kw = trialKeyword.value.trim()
  if (!kw) return
  searching.value = true
  trialSearched.value = true
  trialError.value = ''
  trialItems.value = []
  try {
    const res = await props.bridge.fetchJSON('/trial-search', {
      method: 'POST',
      body: {
        keyword: kw,
        mtype: trialMtype.value,
        indexer_id: trialIndexer.value,
        page: 0,
      },
    })
    if (!res?.success) {
      trialError.value = res?.message || '试搜失败'
      return
    }
    trialMeta.value = {
      effective_keyword: res.data?.effective_keyword,
      neolex_hint: res.data?.neolex_hint,
    }
    trialItems.value = res.data?.items || []
    await loadStatus()
  } catch (err: any) {
    trialError.value = err?.message || '试搜请求异常'
  } finally {
    searching.value = false
  }
}

async function testConnection() {
  testing.value = true
  testFeedback.value = null
  try {
    const res = await props.bridge.fetchJSON('/test', {
      method: 'POST',
      body: {
        host: form.host.trim(),
        api_key: form.api_key.trim() || undefined,
        proxy: form.proxy,
      },
    })
    testFeedback.value = { ok: Boolean(res?.success), text: res?.message || '测试完成' }
    await loadStatus()
  } catch (err: any) {
    testFeedback.value = { ok: false, text: err?.message || '连接测试失败' }
  } finally {
    testing.value = false
  }
}

async function saveConfig(syncNow: boolean) {
  saving.value = true
  try {
    const res = await props.bridge.fetchJSON('/config', {
      method: 'POST',
      body: {
        enabled: form.enabled,
        music_enabled: form.music_enabled,
        host: form.host.trim(),
        api_key: form.api_key.trim(),
        cron: form.cron.trim() || '0 */12 * * *',
        proxy: form.proxy,
        sync_now: syncNow,
      },
    })
    if (!res?.success) {
      props.bridge.toast('error', res?.message || '保存配置失败')
      return
    }
    props.bridge.toast('success', res.message || '配置已保存')
    form.api_key = ''
    await Promise.all([loadConfig(), loadStatus()])
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '保存配置失败')
  } finally {
    saving.value = false
  }
}

function downloadFile(filename: string, content: string) {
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

async function copyFileContent(label: string, content: string) {
  const ok = await copyText(content)
  if (ok) props.bridge.toast('success', `已复制 ${label}`)
  else props.bridge.toast('info', '当前沙箱受限，请在下方代码框中手动全选复制')
}

onMounted(() => {
  unsubTheme = props.bridge.onThemeChange(next => {
    theme.value = next
  })
  void Promise.all([loadStatus(), loadConfig()])
})

onBeforeUnmount(() => {
  unsubTheme?.()
})
</script>

<template>
  <div class="neo-wb" :data-theme="theme">
    <!-- Top Bar -->
    <header class="neo-topbar">
      <div class="neo-title-wrap">
        <div class="neo-title-row">
          <h2 class="neo-title">Prowlarr 索引器</h2>
          <span class="neo-pill neo-mono">api_version: 1 · hybrid</span>
          <span class="neo-pill" :class="statusPill.cls">
            <span class="neo-dot" />
            <span>{{ statusPill.text }}</span>
          </span>
        </div>
        <p class="neo-sub">
          服务地址：<span class="neo-mono">{{ statusData.host || '未配置' }}</span>
          <span v-if="statusData.last_update"> · 上次同步 {{ statusData.last_update }}</span>
        </p>
      </div>
      <div class="neo-actions">
        <button type="button" class="neo-btn" :disabled="syncing || loadingStatus" @click="syncIndexers">
          {{ syncing ? '同步中...' : '同步索引器' }}
        </button>
        <button type="button" class="neo-btn neo-btn-primary" :disabled="exporting" @click="openExportModal">
          {{ exporting ? '生成中...' : '导出 neo.sites.json / RSS' }}
        </button>
      </div>
    </header>

    <!-- 4 KPI Cards -->
    <section class="neo-kpi-grid">
      <div class="neo-kpi-card">
        <div class="neo-kpi-head">
          <span>可用索引器</span>
          <span class="neo-pill neo-pill-ok"><span class="neo-dot" /></span>
        </div>
        <div class="neo-kpi-val">{{ statusData.total_indexers ?? 0 }}</div>
        <div class="neo-kpi-hint neo-tabular">
          {{ statusData.private_count ?? 0 }} 私有 / {{ statusData.semiprivate_count ?? 0 }} 半私有 ·
          {{ statusData.synced_sites ?? 0 }} 已接入 Neo
        </div>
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
    </section>

    <!-- Segmented Tabs -->
    <nav class="neo-tab-groove" aria-label="Prowlarr 工作台页签">
      <button
        type="button"
        class="neo-tab-btn"
        :class="{ 'is-active': activeTab === 'bridge' }"
        @click="activeTab = 'bridge'"
      >
        <span>索引器与 RSS 桥</span>
        <span class="neo-tab-count">{{ statusData.total_indexers ?? 0 }}</span>
      </button>
      <button
        type="button"
        class="neo-tab-btn"
        :class="{ 'is-active': activeTab === 'sandbox' }"
        @click="activeTab = 'sandbox'"
      >
        <span>实时试搜沙盒 (NeoLex v2)</span>
      </button>
      <button
        type="button"
        class="neo-tab-btn"
        :class="{ 'is-active': activeTab === 'config' }"
        @click="activeTab = 'config'"
      >
        <span>基础配置</span>
      </button>
    </nav>

    <!-- Tab 1: 60/40 Indexers + Live Log -->
    <section v-show="activeTab === 'bridge'" class="neo-split">
      <div class="neo-surface">
        <div class="neo-sec-head">
          <div>
            <h3 class="neo-sec-title">Torznab 索引器列表</h3>
            <p class="neo-sec-desc">仅保留 private / semiPrivate，自动过滤 public 与纯 XXX (6000)</p>
          </div>
          <button type="button" class="neo-btn neo-btn-sm" :disabled="loadingStatus" @click="loadStatus">
            刷新
          </button>
        </div>

        <div class="neo-filter-row">
          <input
            v-model="filterQuery"
            type="text"
            class="neo-input neo-grow"
            placeholder="筛选名称、虚拟域名或 ID..."
          />
          <select v-model="filterPrivacy" class="neo-select">
            <option value="all">全部隐私</option>
            <option value="private">私有 (Private)</option>
            <option value="semiprivate">半私有 (SemiPrivate)</option>
          </select>
          <select v-model="filterCategory" class="neo-select">
            <option value="all">全部分类</option>
            <option value="movie">电影 (2000)</option>
            <option value="tv">剧集 (5000)</option>
            <option v-if="statusData.music_enabled" value="music">音乐 (3000)</option>
          </select>
        </div>

        <div class="neo-well">
          <div v-if="filteredIndexers.length === 0" class="neo-empty">
            暂无匹配的索引器记录，请检查配置或点击右上角「同步索引器」
          </div>
          <div v-for="item in filteredIndexers" :key="item.indexer_id" class="neo-idx-row">
            <div class="neo-idx-main">
              <div class="neo-idx-top">
                <span class="neo-idx-name">{{ item.name }}</span>
                <span class="neo-badge" :class="item.privacy === 'private' ? 'neo-badge-accent' : 'neo-badge-info'">
                  {{ item.privacy === 'private' ? '私有' : '半私有' }}
                </span>
                <span class="neo-badge" :class="item.synced ? 'neo-badge-ok' : ''">
                  {{ item.synced ? '已接入 Neo' : '未添加' }}
                </span>
              </div>
              <div class="neo-idx-meta">
                <span class="neo-mono">{{ item.domain }}</span>
                <span v-for="cat in item.categories" :key="cat" class="neo-badge">
                  {{ categoryLabel(cat) }}
                </span>
              </div>
            </div>
            <button type="button" class="neo-btn neo-btn-sm neo-btn-tonal" @click="handleCopyRSS(item)">
              复制 RSS
            </button>
          </div>
        </div>
      </div>

      <div class="neo-surface">
        <div class="neo-sec-head">
          <div>
            <h3 class="neo-sec-title neo-mono">实时日志 · plugin:ProwlarrIndexer</h3>
            <p class="neo-sec-desc">环形缓冲最近 80 条 · 凭据已强制脱敏</p>
          </div>
          <button type="button" class="neo-btn neo-btn-sm" @click="loadStatus">刷新日志</button>
        </div>
        <div class="neo-log-well">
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

    <!-- Tab 2: Trial Search Sandbox + NeoLex v2 -->
    <section v-show="activeTab === 'sandbox'" class="neo-surface">
      <div class="neo-sec-head">
        <div>
          <h3 class="neo-sec-title">实时试搜沙盒 (NeoLex v2 识别增强)</h3>
          <p class="neo-sec-desc">支持英文关键词、IMDb ID (tt...) 或中文影片名自动提取英文标题</p>
        </div>
      </div>

      <div class="neo-filter-row">
        <input
          v-model="trialKeyword"
          type="text"
          class="neo-input neo-grow"
          placeholder="输入关键词或 IMDb ID (如 The Matrix / tt0133093 / 星际穿越)"
          @keyup.enter="runTrialSearch"
        />
        <select v-model="trialMtype" class="neo-select">
          <option value="">全部类型</option>
          <option value="movie">电影</option>
          <option value="tv">剧集</option>
          <option v-if="statusData.music_enabled" value="music">音乐</option>
        </select>
        <select v-model="trialIndexer" class="neo-select">
          <option value="">全部索引器</option>
          <option v-for="idx in statusData.indexers" :key="idx.indexer_id" :value="idx.indexer_id">
            {{ idx.name }}
          </option>
        </select>
        <button
          type="button"
          class="neo-btn neo-btn-primary"
          :disabled="searching || !trialKeyword.trim()"
          @click="runTrialSearch"
        >
          {{ searching ? '试搜中...' : '实时试搜' }}
        </button>
      </div>

      <div v-if="trialMeta.neolex_hint" class="neo-inline-note" data-tone="info">
        {{ trialMeta.neolex_hint }}
      </div>
      <div v-if="trialError" class="neo-inline-note" data-tone="err">
        {{ trialError }}
      </div>

      <div v-if="searching" class="neo-empty">正在请求 Prowlarr 并调用宿主 NeoLex v2 解析...</div>
      <div v-else-if="trialSearched && trialItems.length === 0 && !trialError" class="neo-empty">
        未检索到匹配结果
      </div>
      <div v-else-if="trialItems.length > 0" class="neo-well">
        <div v-for="(hit, idx) in trialItems" :key="idx" class="neo-hit-row">
          <div class="neo-hit-top">
            <a
              v-if="hit.page_url && (hit.page_url.startsWith('http://') || hit.page_url.startsWith('https://'))"
              :href="hit.page_url"
              target="_blank"
              rel="noopener noreferrer"
              class="neo-hit-title"
            >
              {{ hit.title }}
            </a>
            <span v-else class="neo-hit-title">{{ hit.title }}</span>
            <div class="neo-actions">
              <span v-if="hit.downloadvolumefactor === 0" class="neo-badge neo-badge-ok">免费</span>
              <span v-else-if="hit.downloadvolumefactor === 0.5" class="neo-badge neo-badge-info">50%</span>
              <span v-if="hit.uploadvolumefactor === 2" class="neo-badge neo-badge-warn">2xUp</span>
              <span v-if="hit.category" class="neo-badge">{{ categoryLabel(hit.category) }}</span>
            </div>
          </div>

          <div class="neo-hit-meta">
            <span>大小：{{ formatSize(hit.size) }}</span>
            <span>做种：{{ hit.seeders }}</span>
            <span>下载：{{ hit.peers }}</span>
            <span v-if="hit.grabs > 0">完成：{{ hit.grabs }}</span>
            <span>站点：{{ hit.site_name || '-' }}</span>
            <span v-if="hit.pubdate">发布：{{ hit.pubdate }}</span>
          </div>

          <div v-if="hit.neolex" class="neo-neolex-strip">
            <span class="neo-badge neo-badge-accent">NeoLex v2</span>
            <span v-if="hit.neolex.title">{{ hit.neolex.title }}</span>
            <span v-if="hit.neolex.year" class="neo-tabular">({{ hit.neolex.year }})</span>
            <span v-if="hit.neolex.type" class="neo-badge">{{ hit.neolex.type }}</span>
            <span v-if="hit.neolex.resolution" class="neo-badge">{{ hit.neolex.resolution }}</span>
            <span v-if="hit.neolex.video_codec" class="neo-badge">{{ hit.neolex.video_codec }}</span>
            <span v-if="hit.neolex.release_group" class="neo-badge neo-mono">{{ hit.neolex.release_group }}</span>
            <span v-if="hit.neolex.tmdb_id" class="neo-badge neo-mono">TMDB:{{ hit.neolex.tmdb_id }}</span>
          </div>
        </div>
      </div>
    </section>

    <!-- Tab 3: Config -->
    <section v-show="activeTab === 'config'" class="neo-surface">
      <div class="neo-sec-head">
        <div>
          <h3 class="neo-sec-title">Prowlarr 服务与过滤配置</h3>
          <p class="neo-sec-desc">插件直连局域网 Prowlarr 实例，API Key 仅用于服务端鉴权且永不写入日志</p>
        </div>
      </div>

      <div class="neo-form-grid">
        <label class="neo-switch-card">
          <div>
            <div class="neo-label">启用插件</div>
            <div class="neo-help">开启定时同步、MCP 工具与工作流节点</div>
          </div>
          <input v-model="form.enabled" type="checkbox" class="neo-switch" />
        </label>

        <label class="neo-switch-card">
          <div>
            <div class="neo-label">启用音乐分类 (3000–3999)</div>
            <div class="neo-help">默认关闭；开启后保留纯音乐站点与 3000 分类</div>
          </div>
          <input v-model="form.music_enabled" type="checkbox" class="neo-switch" />
        </label>

        <div class="neo-field-group">
          <label class="neo-label">服务器地址</label>
          <input
            v-model="form.host"
            type="text"
            class="neo-input neo-mono"
            placeholder="http://192.168.1.10:9696"
          />
          <span class="neo-help">须以 http:// 或 https:// 开头</span>
        </div>

        <div class="neo-field-group">
          <label class="neo-label">API 密钥</label>
          <input
            v-model="form.api_key"
            type="text"
            class="neo-input neo-mono neo-privacy"
            :placeholder="hasSavedKey ? `已保存 (${maskedKeyHint}) · 留空保持不变` : '输入 Prowlarr API Key'"
          />
          <span class="neo-help">在 Prowlarr Settings → General → Security 查看</span>
        </div>

        <div class="neo-field-group">
          <label class="neo-label">定时同步周期 (5 段 Cron)</label>
          <input v-model="form.cron" type="text" class="neo-input neo-mono" placeholder="0 */12 * * *" />
        </div>

        <label class="neo-switch-card">
          <div>
            <div class="neo-label">使用环境代理</div>
            <div class="neo-help">默认直连局域网，勾选后读取环境变量 HTTP_PROXY</div>
          </div>
          <input v-model="form.proxy" type="checkbox" class="neo-switch" />
        </label>
      </div>

      <div v-if="testFeedback" class="neo-inline-note" :data-tone="testFeedback.ok ? 'ok' : 'err'">
        {{ testFeedback.text }}
      </div>

      <div class="neo-actions">
        <button type="button" class="neo-btn" :disabled="testing" @click="testConnection">
          {{ testing ? '测试中...' : '测试连接' }}
        </button>
        <button type="button" class="neo-btn neo-btn-tonal" :disabled="saving" @click="saveConfig(false)">
          保存配置
        </button>
        <button type="button" class="neo-btn neo-btn-primary" :disabled="saving" @click="saveConfig(true)">
          {{ saving ? '保存中...' : '保存并立即同步' }}
        </button>
      </div>
    </section>

    <!-- Export Overlay Modal (keep inside .neo-wb in Shadow DOM so ui/dist/style.css applies) -->
    <Teleport :to="bridge.portalRoot" :disabled="bridge.mode === 'shadow'">
      <div v-if="exportModalOpen && exportData" class="neo-modal-mask" @click.self="exportModalOpen = false">
        <div class="neo-modal">
          <div class="neo-modal-head">
            <h3 class="neo-modal-title">导出 Neo 热更新站点包 (neo.sites.json)</h3>
            <button type="button" class="neo-btn neo-btn-sm" @click="exportModalOpen = false">关闭</button>
          </div>
          <div class="neo-inline-note" data-tone="info">
            <div v-for="(step, i) in exportData.instructions" :key="i">{{ step }}</div>
          </div>
          <div class="neo-actions">
            <span class="neo-badge neo-badge-accent neo-mono">SHA-256: {{ exportData.sha256 }}</span>
            <span class="neo-badge">共 {{ exportData.site_count }} 站 · 已接入 {{ exportData.synced_count }}</span>
          </div>

          <div class="neo-sec-head">
            <strong class="neo-mono">neo.sites.json</strong>
            <div class="neo-actions">
              <button
                type="button"
                class="neo-btn neo-btn-sm"
                @click="copyFileContent('neo.sites.json', exportData.neo_sites_json)"
              >
                复制内容
              </button>
              <button
                type="button"
                class="neo-btn neo-btn-sm neo-btn-primary"
                @click="downloadFile('neo.sites.json', exportData.neo_sites_json)"
              >
                下载 neo.sites.json
              </button>
            </div>
          </div>
          <pre class="neo-pre">{{ exportData.neo_sites_json }}</pre>

          <div class="neo-sec-head">
            <strong class="neo-mono">manifest.json</strong>
            <div class="neo-actions">
              <button
                type="button"
                class="neo-btn neo-btn-sm"
                @click="copyFileContent('manifest.json', exportData.manifest_json)"
              >
                复制内容
              </button>
              <button
                type="button"
                class="neo-btn neo-btn-sm neo-btn-primary"
                @click="downloadFile('manifest.json', exportData.manifest_json)"
              >
                下载 manifest.json
              </button>
            </div>
          </div>
          <pre class="neo-pre">{{ exportData.manifest_json }}</pre>
        </div>
      </div>

      <div v-if="rssModalOpen && rssModalInfo" class="neo-modal-mask" @click.self="rssModalOpen = false">
        <div class="neo-modal">
          <div class="neo-modal-head">
            <h3 class="neo-modal-title">{{ rssModalInfo.name }} · Torznab RSS 地址</h3>
            <button type="button" class="neo-btn neo-btn-sm" @click="rssModalOpen = false">关闭</button>
          </div>
          <p class="neo-sec-desc">请复制下方包含认证凭据的完整 RSS URL，切勿公开分享：</p>
          <pre class="neo-pre">{{ rssModalInfo.rss_url }}</pre>
        </div>
      </div>
    </Teleport>
  </div>
</template>
