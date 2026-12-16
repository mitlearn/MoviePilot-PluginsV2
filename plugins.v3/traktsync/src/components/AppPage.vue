<script setup>
import { computed, onMounted, ref, watch } from 'vue'

const props = defineProps({
  api: {
    type: Object,
    default: () => ({}),
  },
  pluginId: {
    type: String,
    default: 'TraktSync',
  },
  navKey: {
    type: String,
    default: 'main',
  },
})

const unwrapResponse = (res) => {
  if (!res || typeof res !== 'object') {
    return { success: false, data: null, message: '服务无响应' }
  }
  if ('success' in res && ('data' in res || 'message' in res)) {
    return res
  }
  if (res.data && typeof res.data === 'object' && 'success' in res.data) {
    return res.data
  }
  return { success: true, data: res.data ?? res, message: '' }
}

const loading = ref(false)
const syncingScope = ref('')
const bannerMessage = ref('')
const bannerType = ref('info')

const status = ref({
  auth_mode: 'public',
  authenticated: false,
  auth_status: 'unconfigured',
  trakt_username: '',
  last_sync_time: '',
  stats: { total: 0, movies: 0, shows: 0, seasons: 0, watchlist: 0, custom_lists: 0 },
})

const items = ref([])
const sources = ref([])
const total = ref(0)
const totalPages = ref(1)
const page = ref(1)
const pageSize = ref(20)

const keyword = ref('')
const sourceFilter = ref('all')
const typeFilter = ref('all')
const actionFilter = ref('all')
const viewMode = ref('grid')

const deleteDialog = ref(false)
const deleteTarget = ref(null)
const deleteSubscribe = ref(false)
const deleting = ref(false)

const sourceOptions = computed(() => {
  const opts = [
    { title: '全部来源', value: 'all' },
    { title: 'Watchlist', value: 'watchlist' },
    { title: '全部自定义列表', value: 'custom' },
  ]
  for (const s of sources.value) {
    opts.push({ title: s, value: s })
  }
  return opts
})

const typeOptions = [
  { title: '全部类型', value: 'all' },
  { title: '电影', value: 'movie' },
  { title: '整剧', value: 'show' },
  { title: '单季', value: 'season' },
]

const actionOptions = [
  { title: '全部状态', value: 'all' },
  { title: '已订阅 (激活)', value: 'subscribe' },
  { title: '已添加 (暂停)', value: 'add' },
  { title: '媒体库已存在', value: 'exist' },
]

const authLabel = computed(() => {
  if (!status.value.authenticated) return '未完成配置'
  if (status.value.auth_mode === 'public') {
    return `公开模式 · @${status.value.trakt_username}`
  }
  return 'OAuth Device 已授权'
})

const actionMeta = (action) => {
  if (action === 'subscribe') return { label: '已订阅', color: 'primary' }
  if (action === 'add') return { label: '已添加 (暂停)', color: 'warning' }
  if (action === 'exist') return { label: '媒体库已存在', color: 'success' }
  return { label: action || '未知', color: 'default' }
}

const fetchStatus = async () => {
  if (!props.api?.get) return
  try {
    const raw = await props.api.get(`plugin/${props.pluginId}/status`)
    const res = unwrapResponse(raw)
    if (res.success && res.data) {
      status.value = res.data
    }
  } catch (_) {}
}

const fetchHistory = async () => {
  if (!props.api?.get) return
  loading.value = true
  try {
    const params = {
      page: page.value,
      page_size: pageSize.value,
    }
    if (keyword.value.trim()) params.keyword = keyword.value.trim()
    if (sourceFilter.value !== 'all') params.source = sourceFilter.value
    if (typeFilter.value !== 'all') params.media_type = typeFilter.value
    if (actionFilter.value !== 'all') params.action = actionFilter.value

    const raw = await props.api.get(`plugin/${props.pluginId}/history`, { params })
    const res = unwrapResponse(raw)
    if (res.success && res.data) {
      items.value = res.data.items || []
      total.value = res.data.total || 0
      totalPages.value = res.data.total_pages || 1
      sources.value = res.data.sources || []
      if (res.data.stats) {
        status.value.stats = res.data.stats
      }
    }
  } catch (err) {
    bannerType.value = 'error'
    bannerMessage.value = err?.message || '加载同步历史失败'
  } finally {
    loading.value = false
  }
}

const refreshAll = async () => {
  await Promise.all([fetchStatus(), fetchHistory()])
}

const handleSync = async (scope) => {
  if (!props.api?.post || syncingScope.value) return
  syncingScope.value = scope
  bannerMessage.value = ''
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/sync`, { scope })
    const res = unwrapResponse(raw)
    if (res.success && res.data) {
      const d = res.data
      bannerType.value = d.errors > 0 ? 'warning' : 'success'
      bannerMessage.value = `${scope === 'watchlist' ? 'Watchlist' : '自定义列表'}同步完成：新增电影 ${d.movies_added} 部，新增剧集 ${d.shows_added} 部，已存在 ${d.movies_exists + d.shows_exists} 部${d.errors ? `，错误 ${d.errors} 个` : ''}`
      await refreshAll()
    } else {
      bannerType.value = 'error'
      bannerMessage.value = res.message || '触发同步失败'
    }
  } catch (err) {
    bannerType.value = 'error'
    bannerMessage.value = err?.message || '触发同步异常'
  } finally {
    syncingScope.value = ''
  }
}

const openDeleteDialog = (item) => {
  deleteTarget.value = item
  deleteSubscribe.value = false
  deleteDialog.value = true
}

const confirmDelete = async () => {
  if (!deleteTarget.value || !props.api?.post) return
  deleting.value = true
  try {
    const target = deleteTarget.value
    const raw = await props.api.post(`plugin/${props.pluginId}/history/delete`, {
      media_source: target.media_source || 'tmdb',
      media_id: String(target.media_id || target.tmdbid || ''),
      season: target.season ?? null,
      delete_subscribe: deleteSubscribe.value,
    })
    const res = unwrapResponse(raw)
    if (res.success) {
      bannerType.value = 'success'
      bannerMessage.value = res.message || '删除成功'
      deleteDialog.value = false
      await refreshAll()
    } else {
      bannerType.value = 'error'
      bannerMessage.value = res.message || '删除失败'
    }
  } catch (err) {
    bannerType.value = 'error'
    bannerMessage.value = err?.message || '删除异常'
  } finally {
    deleting.value = false
  }
}

watch([sourceFilter, typeFilter, actionFilter], () => {
  page.value = 1
  fetchHistory()
})

watch(page, () => {
  fetchHistory()
})

onMounted(() => {
  refreshAll()
})
</script>

<template>
  <div class="mp-trakt-page">
    <!-- 顶部栏 -->
    <div class="mp-trakt-page__header">
      <div class="mp-trakt-page__brand">
        <v-icon icon="mdi-movie-check-outline" color="primary" size="28" />
        <div>
          <div class="mp-trakt-page__title">Trakt想看 · 同步中心</div>
          <div class="mp-trakt-page__subtitle">统一管理 Watchlist 与自定义列表同步记录及订阅联动</div>
        </div>
      </div>
      <div class="mp-trakt-page__header-actions">
        <v-btn variant="outlined" size="small" prepend-icon="mdi-refresh" :loading="loading" @click="refreshAll">
          刷新
        </v-btn>
        <v-btn
          color="primary"
          variant="tonal"
          size="small"
          prepend-icon="mdi-bookmark-check-outline"
          :loading="syncingScope === 'watchlist'"
          :disabled="!!syncingScope"
          @click="handleSync('watchlist')"
        >
          同步 Watchlist
        </v-btn>
        <v-btn
          color="secondary"
          variant="flat"
          size="small"
          prepend-icon="mdi-playlist-play"
          :loading="syncingScope === 'custom_lists'"
          :disabled="!!syncingScope"
          @click="handleSync('custom_lists')"
        >
          同步自定义列表
        </v-btn>
      </div>
    </div>

    <v-alert
      v-if="bannerMessage"
      :type="bannerType"
      variant="tonal"
      density="compact"
      closable
      @click:close="bannerMessage = ''"
    >
      {{ bannerMessage }}
    </v-alert>

    <!-- 4 张 KPI 卡片 -->
    <div class="mp-trakt-page__kpi-grid">
      <v-card variant="tonal" class="mp-trakt-page__kpi-card">
        <v-card-text class="mp-trakt-page__kpi-inner">
          <v-icon icon="mdi-shield-account-outline" size="28" :color="status.authenticated ? 'success' : 'warning'" />
          <div>
            <div class="mp-trakt-page__kpi-label">认证状态</div>
            <div class="mp-trakt-page__kpi-val">{{ authLabel }}</div>
          </div>
        </v-card-text>
      </v-card>

      <v-card variant="tonal" class="mp-trakt-page__kpi-card">
        <v-card-text class="mp-trakt-page__kpi-inner">
          <v-icon icon="mdi-database-check-outline" size="28" color="primary" />
          <div>
            <div class="mp-trakt-page__kpi-label">累计同步记录</div>
            <div class="mp-trakt-page__kpi-val">{{ status.stats?.total || 0 }}</div>
          </div>
        </v-card-text>
      </v-card>

      <v-card variant="tonal" class="mp-trakt-page__kpi-card">
        <v-card-text class="mp-trakt-page__kpi-inner">
          <v-icon icon="mdi-filmstrip-box-multiple" size="28" color="info" />
          <div>
            <div class="mp-trakt-page__kpi-label">电影 / 整剧 / 单季</div>
            <div class="mp-trakt-page__kpi-val">
              {{ status.stats?.movies || 0 }} / {{ status.stats?.shows || 0 }} / {{ status.stats?.seasons || 0 }}
            </div>
          </div>
        </v-card-text>
      </v-card>

      <v-card variant="tonal" class="mp-trakt-page__kpi-card">
        <v-card-text class="mp-trakt-page__kpi-inner">
          <v-icon icon="mdi-clock-check-outline" size="28" color="secondary" />
          <div>
            <div class="mp-trakt-page__kpi-label">上次同步</div>
            <div class="mp-trakt-page__kpi-val mp-trakt-page__kpi-val--sm">{{ status.last_sync_time || '未同步' }}</div>
          </div>
        </v-card-text>
      </v-card>
    </div>

    <!-- 筛选工具栏 -->
    <div class="mp-trakt-page__toolbar">
      <v-text-field
        v-model="keyword"
        placeholder="搜索片名、ID 或年份…"
        prepend-inner-icon="mdi-magnify"
        variant="outlined"
        density="compact"
        hide-details
        clearable
        class="mp-trakt-page__search"
        @keyup.enter="page = 1; fetchHistory()"
        @click:clear="keyword = ''; page = 1; fetchHistory()"
      />
      <v-select
        v-model="sourceFilter"
        :items="sourceOptions"
        item-title="title"
        item-value="value"
        variant="outlined"
        density="compact"
        hide-details
        class="mp-trakt-page__filter"
      />
      <v-select
        v-model="typeFilter"
        :items="typeOptions"
        item-title="title"
        item-value="value"
        variant="outlined"
        density="compact"
        hide-details
        class="mp-trakt-page__filter"
      />
      <v-select
        v-model="actionFilter"
        :items="actionOptions"
        item-title="title"
        item-value="value"
        variant="outlined"
        density="compact"
        hide-details
        class="mp-trakt-page__filter"
      />
      <v-btn-toggle v-model="viewMode" mandatory density="compact" variant="outlined" color="primary">
        <v-btn value="grid" size="small" prepend-icon="mdi-view-grid-outline">海报网格</v-btn>
        <v-btn value="table" size="small" prepend-icon="mdi-table">紧凑表格</v-btn>
      </v-btn-toggle>
    </div>

    <!-- 空态 -->
    <div v-if="!loading && !items.length" class="mp-trakt-page__empty">
      暂无符合条件的同步记录
    </div>

    <!-- 海报网格视图 -->
    <div v-else-if="viewMode === 'grid'" class="mp-trakt-page__poster-grid">
      <v-card v-for="item in items" :key="`${item.media_source}-${item.media_id}-${item.season ?? 'all'}`" variant="outlined" class="mp-trakt-page__poster-card">
        <div class="mp-trakt-page__poster-row">
          <div class="mp-trakt-page__poster-thumb">
            <img v-if="item.poster" :src="item.poster" :alt="item.title" loading="lazy" />
            <div v-else class="mp-trakt-page__poster-placeholder">
              <v-icon icon="mdi-movie-open-outline" size="28" />
            </div>
          </div>
          <div class="mp-trakt-page__poster-body">
            <div class="mp-trakt-page__card-head">
              <a
                v-if="item.tmdb_url"
                :href="item.tmdb_url"
                target="_blank"
                rel="noopener noreferrer"
                class="mp-trakt-page__item-link"
              >
                {{ item.title }}
              </a>
              <span v-else class="mp-trakt-page__item-title">{{ item.title }}</span>
              <v-btn
                icon="mdi-delete-outline"
                size="x-small"
                variant="text"
                color="error"
                @click="openDeleteDialog(item)"
              />
            </div>

            <div class="mp-trakt-page__badges">
              <v-chip size="x-small" :color="actionMeta(item.action).color" variant="tonal">
                {{ actionMeta(item.action).label }}
              </v-chip>
              <v-chip v-if="item.season !== null && item.season !== undefined" size="x-small" color="info" variant="tonal">
                S{{ item.season }} · 单季
              </v-chip>
              <v-chip v-else size="x-small" variant="tonal">
                {{ item.type === '电影' ? '电影' : '整剧' }}
              </v-chip>
              <v-chip size="x-small" variant="outlined">
                {{ item.source === 'watchlist' ? 'Watchlist' : item.source }}
              </v-chip>
            </div>

            <div class="mp-trakt-page__meta">
              <span>{{ (item.media_source || 'tmdb').toUpperCase() }}: {{ item.media_id }}</span>
              <span>{{ item.time }}</span>
            </div>
          </div>
        </div>
      </v-card>
    </div>

    <!-- 紧凑表格视图 -->
    <v-card v-else variant="outlined" class="mp-trakt-page__table-wrap">
      <table class="mp-trakt-page__table">
        <thead>
          <tr>
            <th>片名</th>
            <th>类型 / 季别</th>
            <th>来源</th>
            <th>状态</th>
            <th>媒体 ID</th>
            <th>同步时间</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="item in items" :key="`${item.media_source}-${item.media_id}-${item.season ?? 'all'}`">
            <td>
              <a v-if="item.tmdb_url" :href="item.tmdb_url" target="_blank" rel="noopener noreferrer" class="mp-trakt-page__item-link">
                {{ item.title }}
              </a>
              <span v-else>{{ item.title }}</span>
            </td>
            <td>
              <v-chip v-if="item.season !== null && item.season !== undefined" size="x-small" color="info" variant="tonal">
                第 {{ item.season }} 季
              </v-chip>
              <span v-else>{{ item.type === '电影' ? '电影' : '整剧' }}</span>
            </td>
            <td>{{ item.source === 'watchlist' ? 'Watchlist' : item.source }}</td>
            <td>
              <v-chip size="x-small" :color="actionMeta(item.action).color" variant="tonal">
                {{ actionMeta(item.action).label }}
              </v-chip>
            </td>
            <td>{{ (item.media_source || 'tmdb').toUpperCase() }}:{{ item.media_id }}</td>
            <td>{{ item.time }}</td>
            <td>
              <v-btn icon="mdi-delete-outline" size="x-small" variant="text" color="error" @click="openDeleteDialog(item)" />
            </td>
          </tr>
        </tbody>
      </table>
    </v-card>

    <!-- 分页 -->
    <div v-if="total > 0" class="mp-trakt-page__pagination">
      <span class="mp-trakt-page__page-info">共 {{ total }} 条记录</span>
      <v-pagination v-model="page" :length="totalPages" density="compact" total-visible="7" />
    </div>

    <!-- 删除确认对话框 -->
    <v-dialog v-model="deleteDialog" max-width="480">
      <v-card class="mp-trakt-page__dialog">
        <v-card-title>删除同步记录</v-card-title>
        <v-card-text>
          <div class="mp-trakt-page__dialog-target">
            确定删除 <strong>{{ deleteTarget?.title }}</strong> 的同步记录吗？
          </div>
          <div class="mp-trakt-page__delete-options">
            <div
              class="mp-trakt-page__delete-opt"
              :class="{ 'mp-trakt-page__delete-opt--active': !deleteSubscribe }"
              @click="deleteSubscribe = false"
            >
              <v-icon :icon="!deleteSubscribe ? 'mdi-radiobox-marked' : 'mdi-radiobox-blank'" color="primary" size="18" />
              <span>仅移除同步记录（保留订阅，下次重新检测）</span>
            </div>
            <div
              class="mp-trakt-page__delete-opt"
              :class="{ 'mp-trakt-page__delete-opt--active': deleteSubscribe }"
              @click="deleteSubscribe = true"
            >
              <v-icon :icon="deleteSubscribe ? 'mdi-radiobox-marked' : 'mdi-radiobox-blank'" color="error" size="18" />
              <span>同时删除对应订阅（仅删当前季，不误删其他季）</span>
            </div>
          </div>
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="deleteDialog = false">取消</v-btn>
          <v-btn :color="deleteSubscribe ? 'error' : 'primary'" variant="flat" :loading="deleting" @click="confirmDelete">
            确认删除
          </v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>
  </div>
</template>

<style>
.mp-trakt-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
  padding: 8px 4px;
}

.mp-trakt-page__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.mp-trakt-page__brand {
  display: flex;
  align-items: center;
  gap: 10px;
}

.mp-trakt-page__title {
  font-size: 1.15rem;
  font-weight: 700;
}

.mp-trakt-page__subtitle {
  font-size: 0.82rem;
  opacity: 0.72;
}

.mp-trakt-page__header-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.mp-trakt-page__kpi-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 12px;
}

@media (max-width: 960px) {
  .mp-trakt-page__kpi-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 560px) {
  .mp-trakt-page__kpi-grid {
    grid-template-columns: 1fr;
  }
}

.mp-trakt-page__kpi-card {
  border-radius: 10px;
}

.mp-trakt-page__kpi-inner {
  display: flex;
  align-items: center;
  gap: 12px;
}

.mp-trakt-page__kpi-label {
  font-size: 0.78rem;
  opacity: 0.72;
}

.mp-trakt-page__kpi-val {
  font-size: 1.08rem;
  font-weight: 700;
}

.mp-trakt-page__kpi-val--sm {
  font-size: 0.9rem;
}

.mp-trakt-page__toolbar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.mp-trakt-page__search {
  flex: 1 1 220px;
}

.mp-trakt-page__filter {
  flex: 0 1 160px;
  min-width: 140px;
}

.mp-trakt-page__empty {
  text-align: center;
  padding: 40px 12px;
  opacity: 0.65;
}

.mp-trakt-page__poster-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(310px, 1fr));
  gap: 12px;
}

.mp-trakt-page__poster-card {
  border-radius: 10px;
  overflow: hidden;
}

.mp-trakt-page__poster-row {
  display: flex;
  gap: 12px;
  padding: 10px;
}

.mp-trakt-page__poster-thumb {
  width: 72px;
  height: 108px;
  border-radius: 6px;
  overflow: hidden;
  flex-shrink: 0;
  background: rgba(128, 128, 128, 0.14);
}

.mp-trakt-page__poster-thumb img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}

.mp-trakt-page__poster-placeholder {
  width: 100%;
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  opacity: 0.5;
}

.mp-trakt-page__poster-body {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  gap: 6px;
}

.mp-trakt-page__card-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 6px;
}

.mp-trakt-page__item-link {
  color: inherit;
  font-weight: 600;
  text-decoration: none;
}

.mp-trakt-page__item-link:hover {
  text-decoration: underline;
}

.mp-trakt-page__item-title {
  font-weight: 600;
}

.mp-trakt-page__badges {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
}

.mp-trakt-page__meta {
  display: flex;
  justify-content: space-between;
  font-size: 0.76rem;
  opacity: 0.72;
  gap: 8px;
}

.mp-trakt-page__table-wrap {
  border-radius: 10px;
  overflow-x: auto;
}

.mp-trakt-page__table {
  width: 100%;
  border-collapse: collapse;
  font-size: 0.86rem;
}

.mp-trakt-page__table th,
.mp-trakt-page__table td {
  text-align: left;
  padding: 10px 12px;
  border-bottom: 1px solid rgba(128, 128, 128, 0.18);
}

.mp-trakt-page__pagination {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.mp-trakt-page__page-info {
  font-size: 0.82rem;
  opacity: 0.72;
}

.mp-trakt-page__dialog {
  border-radius: 12px;
}

.mp-trakt-page__dialog-target {
  margin-bottom: 12px;
}

.mp-trakt-page__delete-options {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.mp-trakt-page__delete-opt {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px solid rgba(128, 128, 128, 0.28);
  cursor: pointer;
  font-size: 0.86rem;
}

.mp-trakt-page__delete-opt--active {
  border-color: rgb(var(--v-theme-primary, 25, 118, 210));
  background: rgba(25, 118, 210, 0.06);
}
</style>
