<template>
  <div class="mp-jackett-page">
    <div class="pg-header">
      <div class="pg-title-block">
        <div class="pg-title-row">
          <span class="pg-title">Jackett 索引器 · 详情工作台</span>
          <v-chip size="small" variant="tonal" color="primary">v3.1.0</v-chip>
        </div>
        <div class="pg-host-text">
          服务地址：{{ status.host || '尚未配置服务器地址' }}
        </div>
      </div>
      <div class="pg-actions">
        <v-btn
          variant="tonal"
          color="primary"
          size="small"
          prepend-icon="mdi-sync"
          :loading="syncingIndexers"
          :disabled="syncingIndexers || syncingSites"
          @click="syncIndexers"
        >
          立即同步索引器
        </v-btn>
        <v-btn
          variant="flat"
          color="primary"
          size="small"
          prepend-icon="mdi-database-plus-outline"
          :loading="syncingSites"
          :disabled="syncingSites || syncingIndexers || status.indexers.length === 0"
          @click="syncAllSites"
        >
          一键同步到站点管理
        </v-btn>
      </div>
    </div>

    <v-alert
      v-if="feedback"
      :type="feedback.type"
      variant="tonal"
      density="compact"
      closable
      class="pg-alert"
      @click:close="feedback = null"
    >
      {{ feedback.text }}
    </v-alert>

    <div class="pg-kpi-grid">
      <v-card variant="tonal" class="pg-kpi-card">
        <div class="pg-kpi-label">服务状态</div>
        <div class="pg-kpi-value">{{ serviceStatusLabel }}</div>
        <div class="pg-kpi-sub">{{ serviceLatencyLabel }}</div>
      </v-card>

      <v-card variant="tonal" class="pg-kpi-card">
        <div class="pg-kpi-label">站点管理</div>
        <div class="pg-kpi-value">{{ status.synced_sites }}/{{ status.total_indexers }}</div>
        <div class="pg-kpi-sub">已同步至系统站点</div>
      </v-card>

      <v-card variant="tonal" class="pg-kpi-card">
        <div class="pg-kpi-label">分类覆盖</div>
        <div class="pg-kpi-value">
          电影 {{ status.category_counts.movie }} / 剧集 {{ status.category_counts.tv }} / 音乐 {{ status.category_counts.music }}
        </div>
        <div class="pg-kpi-sub">
          音乐 3000 {{ status.music_enable ? '已随系统开启' : '随系统关闭' }}
        </div>
      </v-card>

      <v-card variant="tonal" class="pg-kpi-card">
        <div class="pg-kpi-label">上次同步</div>
        <div class="pg-kpi-value pg-kpi-time">{{ status.last_update || '尚未同步' }}</div>
        <div class="pg-kpi-sub">周期：{{ status.cron || '0 0 */12 * *' }}</div>
      </v-card>
    </div>

    <v-tabs v-model="activeTab" color="primary" class="pg-tabs">
      <v-tab value="matrix">索引器矩阵</v-tab>
      <v-tab value="sandbox">实时试搜沙盒</v-tab>
    </v-tabs>

    <div v-show="activeTab === 'matrix'" class="pg-panel">
      <div class="pg-filter-bar">
        <v-text-field
          v-model="searchFilter"
          placeholder="筛选名称、虚拟域名或 ID..."
          prepend-inner-icon="mdi-magnify"
          variant="outlined"
          density="compact"
          hide-details
          clearable
          class="pg-filter-input"
        />
        <v-select
          v-model="privacyFilter"
          :items="privacyOptions"
          item-title="title"
          item-value="value"
          label="隐私级别"
          variant="outlined"
          density="compact"
          hide-details
          class="pg-filter-select"
        />
        <v-select
          v-model="categoryFilter"
          :items="categoryOptions"
          item-title="title"
          item-value="value"
          label="分类"
          variant="outlined"
          density="compact"
          hide-details
          class="pg-filter-select"
        />
      </div>

      <v-card variant="outlined" class="pg-table-card">
        <div v-if="loadingStatus" class="pg-empty">
          <v-progress-circular indeterminate size="24" color="primary" />
          <span>正在加载索引器矩阵...</span>
        </div>
        <div v-else-if="filteredIndexers.length === 0" class="pg-empty">
          <span>暂无匹配的索引器记录</span>
        </div>
        <div v-else class="pg-table-wrap">
          <table class="pg-table">
            <thead>
              <tr>
                <th>索引器名称</th>
                <th>隐私</th>
                <th>虚拟域名</th>
                <th>分类覆盖</th>
                <th>站点管理</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="item in filteredIndexers" :key="item.indexer_id">
                <td class="pg-cell-name">{{ item.name }}</td>
                <td>
                  <v-chip
                    size="x-small"
                    variant="tonal"
                    :color="isSemiPrivate(item.privacy) ? 'teal' : 'indigo'"
                  >
                    {{ isSemiPrivate(item.privacy) ? '半私有' : '私有' }}
                  </v-chip>
                </td>
                <td class="pg-cell-domain">{{ item.domain }}</td>
                <td>
                  <div class="pg-cat-chips">
                    <v-chip
                      v-for="cat in item.categories"
                      :key="cat"
                      size="x-small"
                      variant="outlined"
                    >
                      {{ categoryLabel(cat) }}
                    </v-chip>
                  </div>
                </td>
                <td>
                  <v-chip
                    size="x-small"
                    variant="tonal"
                    :color="item.synced ? 'success' : 'warning'"
                  >
                    {{ item.synced ? '已同步' : '未添加' }}
                  </v-chip>
                </td>
                <td>
                  <div class="pg-row-actions">
                    <v-btn
                      size="x-small"
                      variant="tonal"
                      color="primary"
                      :disabled="item.synced || rowBusyId === item.indexer_id"
                      :loading="rowBusyId === item.indexer_id"
                      @click="addSingleSite(item)"
                    >
                      {{ item.synced ? '已接入' : '添加到站点' }}
                    </v-btn>
                    <v-btn
                      size="x-small"
                      variant="outlined"
                      :disabled="copyBusyId === item.indexer_id"
                      :loading="copyBusyId === item.indexer_id"
                      @click="copyRssUrl(item)"
                    >
                      复制 RSS
                    </v-btn>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </v-card>
    </div>

    <div v-show="activeTab === 'sandbox'" class="pg-panel">
      <div class="pg-sandbox-bar">
        <v-text-field
          v-model="trialKeyword"
          placeholder="输入英文关键词或 IMDb ID (如 The Matrix / tt0133093)"
          variant="outlined"
          density="compact"
          hide-details
          class="pg-sandbox-kw"
          @keyup.enter="runTrialSearch"
        />
        <v-select
          v-model="trialMtype"
          :items="trialMtypeOptions"
          item-title="title"
          item-value="value"
          label="媒体类型"
          variant="outlined"
          density="compact"
          hide-details
          class="pg-sandbox-select"
        />
        <v-select
          v-model="trialIndexerId"
          :items="indexerDropdownOptions"
          item-title="title"
          item-value="value"
          label="目标索引器"
          variant="outlined"
          density="compact"
          hide-details
          class="pg-sandbox-select"
        />
        <v-btn
          color="primary"
          variant="flat"
          prepend-icon="mdi-magnify"
          :loading="searching"
          :disabled="searching || !trialKeyword.trim()"
          @click="runTrialSearch"
        >
          实时试搜
        </v-btn>
      </div>

      <v-alert
        v-if="trialError"
        type="warning"
        variant="tonal"
        density="compact"
        class="pg-alert"
      >
        {{ trialError }}
      </v-alert>

      <div v-if="searching" class="pg-empty">
        <v-progress-circular indeterminate size="24" color="primary" />
        <span>正在向 Jackett 发起试搜...</span>
      </div>
      <div v-else-if="trialSearched && trialResults.length === 0 && !trialError" class="pg-empty">
        <span>未检索到匹配的种子结果</span>
      </div>
      <div v-else class="pg-results-list">
        <v-card
          v-for="(hit, idx) in trialResults"
          :key="`${hit.enclosure}-${idx}`"
          variant="outlined"
          class="pg-result-card"
        >
          <div class="pg-result-top">
            <a
              v-if="isHttpUrl(hit.page_url)"
              :href="hit.page_url"
              target="_blank"
              rel="noopener noreferrer"
              class="pg-result-title"
            >
              {{ hit.title }}
            </a>
            <span v-else class="pg-result-title">{{ hit.title }}</span>

            <div class="pg-result-tags">
              <v-chip
                v-if="hit.downloadvolumefactor === 0"
                size="x-small"
                color="success"
                variant="tonal"
              >
                免费
              </v-chip>
              <v-chip
                v-else-if="hit.downloadvolumefactor === 0.5"
                size="x-small"
                color="info"
                variant="tonal"
              >
                50%
              </v-chip>
              <v-chip
                v-if="hit.uploadvolumefactor === 2"
                size="x-small"
                color="warning"
                variant="tonal"
              >
                2xUp
              </v-chip>
              <v-chip v-if="hit.category" size="x-small" variant="outlined">
                {{ categoryLabel(hit.category) }}
              </v-chip>
            </div>
          </div>

          <div class="pg-result-meta">
            <span>大小：{{ formatSize(hit.size) }}</span>
            <span>做种：{{ hit.seeders }}</span>
            <span>下载：{{ hit.peers }}</span>
            <span v-if="hit.grabs > 0">完成：{{ hit.grabs }}</span>
            <span>站点：{{ hit.site_name || '-' }}</span>
            <span v-if="hit.pubdate">发布：{{ hit.pubdate }}</span>
          </div>
        </v-card>
      </div>
    </div>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue';

const props = defineProps({
  api: {
    type: Object,
    required: true,
  },
  pluginId: {
    type: String,
    default: 'JackettIndexer',
  },
});

const status = ref({
  enabled: false,
  host: '',
  has_api_key: false,
  proxy: false,
  cron: '0 0 */12 * *',
  online: null,
  latency_ms: null,
  last_update: null,
  music_enable: false,
  total_indexers: 0,
  synced_sites: 0,
  category_counts: { movie: 0, tv: 0, music: 0 },
  indexers: [],
});

const loadingStatus = ref(false);
const syncingIndexers = ref(false);
const syncingSites = ref(false);
const rowBusyId = ref('');
const copyBusyId = ref('');
const feedback = ref(null);

const activeTab = ref('matrix');
const searchFilter = ref('');
const privacyFilter = ref('all');
const categoryFilter = ref('all');

const trialKeyword = ref('');
const trialMtype = ref('');
const trialIndexerId = ref('');
const searching = ref(false);
const trialSearched = ref(false);
const trialError = ref('');
const trialResults = ref([]);

const privacyOptions = [
  { title: '全部类型', value: 'all' },
  { title: '私有 (Private)', value: 'private' },
  { title: '半私有 (Semi-Public)', value: 'semi' },
];

function isSemiPrivate(privacy) {
  return ['semi-public', 'semiprivate'].includes((privacy || '').toLowerCase());
}

const categoryOptions = computed(() => {
  const opts = [
    { title: '全部分类', value: 'all' },
    { title: '电影', value: 'movie' },
    { title: '剧集', value: 'tv' },
  ];
  if (status.value.music_enable) {
    opts.push({ title: '音乐', value: 'music' });
  }
  return opts;
});

const trialMtypeOptions = computed(() => {
  const opts = [
    { title: '全部类型', value: '' },
    { title: '电影', value: 'movie' },
    { title: '剧集', value: 'tv' },
  ];
  if (status.value.music_enable) {
    opts.push({ title: '音乐', value: 'music' });
  }
  return opts;
});

const indexerDropdownOptions = computed(() => {
  const items = [{ title: '全部索引器', value: '' }];
  for (const idx of status.value.indexers) {
    items.push({ title: `${idx.name} (${idx.indexer_id})`, value: idx.indexer_id });
  }
  return items;
});

const serviceStatusLabel = computed(() => {
  if (!status.value.enabled) return '已停用';
  if (status.value.online === false) return '连接异常';
  return '运行中';
});

const serviceLatencyLabel = computed(() => {
  if (!status.value.enabled) return '插件当前未启用';
  if (status.value.latency_ms != null) return `延迟 ${status.value.latency_ms}ms`;
  return status.value.online === true ? '服务在线' : '状态待检测';
});

const filteredIndexers = computed(() => {
  const kw = (searchFilter.value || '').trim().toLowerCase();
  const priv = privacyFilter.value;
  const cat = categoryFilter.value;
  return status.value.indexers.filter((item) => {
    if (kw) {
      const hay = `${item.name} ${item.domain} ${item.indexer_id}`.toLowerCase();
      if (!hay.includes(kw)) return false;
    }
    if (priv === 'private' && isSemiPrivate(item.privacy)) {
      return false;
    }
    if (priv === 'semi' && !isSemiPrivate(item.privacy)) {
      return false;
    }
    if (cat !== 'all' && !(item.categories || []).includes(cat)) {
      return false;
    }
    return true;
  });
});

function unwrapResponse(res) {
  if (!res || typeof res !== 'object') {
    return { success: false, message: '服务无响应', data: null };
  }
  if ('success' in res && ('data' in res || 'message' in res)) {
    return res;
  }
  if (res.data && typeof res.data === 'object' && 'success' in res.data) {
    return res.data;
  }
  return { success: true, message: '', data: res.data ?? res };
}

function categoryLabel(cat) {
  if (cat === 'movie') return '电影';
  if (cat === 'tv') return '剧集';
  if (cat === 'music') return '音乐';
  return cat;
}

function formatSize(bytes) {
  const size = Number(bytes || 0);
  if (size <= 0) return '0 MB';
  if (size >= 1024 ** 3) return `${(size / 1024 ** 3).toFixed(2)} GB`;
  return `${(size / 1024 ** 2).toFixed(1)} MB`;
}

function isHttpUrl(url) {
  return typeof url === 'string' && (url.startsWith('http://') || url.startsWith('https://'));
}

async function copyText(text) {
  if (navigator?.clipboard?.writeText) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const el = document.createElement('textarea');
  el.value = text;
  el.setAttribute('readonly', '');
  el.style.position = 'fixed';
  el.style.opacity = '0';
  document.body.appendChild(el);
  el.select();
  document.execCommand('copy');
  document.body.removeChild(el);
}

async function fetchStatus() {
  loadingStatus.value = true;
  try {
    const raw = await props.api.get(`plugin/${props.pluginId}/status`);
    const resp = unwrapResponse(raw);
    if (resp.success && resp.data) {
      status.value = resp.data;
    }
  } catch (err) {
    feedback.value = { type: 'error', text: err?.message || '获取插件状态失败' };
  } finally {
    loadingStatus.value = false;
  }
}

async function syncIndexers() {
  syncingIndexers.value = true;
  feedback.value = null;
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/sync_indexers`, {});
    const resp = unwrapResponse(raw);
    feedback.value = {
      type: resp.success ? 'success' : 'error',
      text: resp.message || (resp.success ? '索引器同步完成' : '索引器同步失败'),
    };
    await fetchStatus();
  } catch (err) {
    feedback.value = { type: 'error', text: err?.message || '索引器同步请求失败' };
  } finally {
    syncingIndexers.value = false;
  }
}

async function syncAllSites() {
  syncingSites.value = true;
  feedback.value = null;
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/sync_sites`, {});
    const resp = unwrapResponse(raw);
    feedback.value = {
      type: resp.success ? 'success' : 'error',
      text: resp.message || (resp.success ? '站点同步完成' : '站点同步失败'),
    };
    await fetchStatus();
  } catch (err) {
    feedback.value = { type: 'error', text: err?.message || '站点同步请求失败' };
  } finally {
    syncingSites.value = false;
  }
}

async function addSingleSite(item) {
  rowBusyId.value = item.indexer_id;
  feedback.value = null;
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/sync_sites`, {
      indexer_ids: [item.indexer_id],
    });
    const resp = unwrapResponse(raw);
    feedback.value = {
      type: resp.success ? 'success' : 'error',
      text: resp.message || `已同步 ${item.name}`,
    };
    await fetchStatus();
  } catch (err) {
    feedback.value = { type: 'error', text: err?.message || '添加站点失败' };
  } finally {
    rowBusyId.value = '';
  }
}

async function copyRssUrl(item) {
  copyBusyId.value = item.indexer_id;
  feedback.value = null;
  try {
    const raw = await props.api.get(`plugin/${props.pluginId}/rss_url`, {
      params: { indexer_id: item.indexer_id },
    });
    const resp = unwrapResponse(raw);
    if (!resp.success || !resp.data?.rss_url) {
      feedback.value = { type: 'error', text: resp.message || '获取 RSS 地址失败' };
      return;
    }
    await copyText(resp.data.rss_url);
    feedback.value = { type: 'success', text: `已复制 ${item.name} 的 RSS 订阅地址到剪贴板` };
  } catch (err) {
    feedback.value = { type: 'error', text: err?.message || '复制 RSS 地址失败' };
  } finally {
    copyBusyId.value = '';
  }
}

async function runTrialSearch() {
  const kw = (trialKeyword.value || '').trim();
  if (!kw) return;
  searching.value = true;
  trialSearched.value = true;
  trialError.value = '';
  trialResults.value = [];
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/trial_search`, {
      keyword: kw,
      indexer_id: trialIndexerId.value || null,
      mtype: trialMtype.value || null,
      page: 0,
    });
    const resp = unwrapResponse(raw);
    if (!resp.success) {
      trialError.value = resp.message || '试搜失败';
      return;
    }
    trialResults.value = resp.data?.items || [];
  } catch (err) {
    trialError.value = err?.message || '试搜请求异常';
  } finally {
    searching.value = false;
  }
}

onMounted(fetchStatus);
</script>

<style>
.mp-jackett-page {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 4px 2px;
}
.mp-jackett-page .pg-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.mp-jackett-page .pg-title-block {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.mp-jackett-page .pg-title-row {
  display: flex;
  align-items: center;
  gap: 8px;
}
.mp-jackett-page .pg-title {
  font-size: 1.08rem;
  font-weight: 600;
}
.mp-jackett-page .pg-host-text {
  font-size: 0.82rem;
  opacity: 0.72;
}
.mp-jackett-page .pg-actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}
.mp-jackett-page .pg-kpi-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 12px;
}
.mp-jackett-page .pg-kpi-card {
  padding: 12px 14px;
  border-radius: 10px;
}
.mp-jackett-page .pg-kpi-label {
  font-size: 0.76rem;
  opacity: 0.7;
}
.mp-jackett-page .pg-kpi-value {
  font-size: 1rem;
  font-weight: 600;
  margin: 4px 0 2px;
}
.mp-jackett-page .pg-kpi-time {
  font-size: 0.9rem;
}
.mp-jackett-page .pg-kpi-sub {
  font-size: 0.74rem;
  opacity: 0.65;
}
.mp-jackett-page .pg-tabs {
  border-bottom: 1px solid rgba(128, 128, 128, 0.2);
}
.mp-jackett-page .pg-panel {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.mp-jackett-page .pg-filter-bar,
.mp-jackett-page .pg-sandbox-bar {
  display: flex;
  gap: 10px;
  flex-wrap: wrap;
  align-items: center;
}
.mp-jackett-page .pg-filter-input,
.mp-jackett-page .pg-sandbox-kw {
  flex: 1 1 240px;
}
.mp-jackett-page .pg-filter-select,
.mp-jackett-page .pg-sandbox-select {
  flex: 0 1 180px;
}
.mp-jackett-page .pg-table-card {
  border-radius: 10px;
  overflow: hidden;
}
.mp-jackett-page .pg-table-wrap {
  overflow-x: auto;
  max-height: 420px;
}
.mp-jackett-page .pg-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 0.84rem;
}
.mp-jackett-page .pg-table th,
.mp-jackett-page .pg-table td {
  padding: 10px 12px;
  text-align: left;
  border-bottom: 1px solid rgba(128, 128, 128, 0.16);
}
.mp-jackett-page .pg-table th {
  font-weight: 600;
  font-size: 0.78rem;
  opacity: 0.78;
}
.mp-jackett-page .pg-cell-name {
  font-weight: 500;
}
.mp-jackett-page .pg-cell-domain {
  font-family: monospace;
  font-size: 0.8rem;
  opacity: 0.85;
}
.mp-jackett-page .pg-cat-chips,
.mp-jackett-page .pg-row-actions,
.mp-jackett-page .pg-result-tags {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  align-items: center;
}
.mp-jackett-page .pg-empty {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  padding: 32px 16px;
  font-size: 0.86rem;
  opacity: 0.72;
}
.mp-jackett-page .pg-results-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
  max-height: 440px;
  overflow-y: auto;
}
.mp-jackett-page .pg-result-card {
  padding: 12px 14px;
  border-radius: 10px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.mp-jackett-page .pg-result-top {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: 10px;
  flex-wrap: wrap;
}
.mp-jackett-page .pg-result-title {
  font-weight: 600;
  font-size: 0.9rem;
  color: inherit;
  text-decoration: none;
  word-break: break-word;
}
.mp-jackett-page .pg-result-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 14px;
  font-size: 0.78rem;
  opacity: 0.78;
}
@media (max-width: 900px) {
  .mp-jackett-page .pg-kpi-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
@media (max-width: 560px) {
  .mp-jackett-page .pg-kpi-grid {
    grid-template-columns: 1fr;
  }
}
</style>
