<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'

const props = defineProps({
  api: {
    type: Object,
    default: () => ({}),
  },
  pluginId: {
    type: String,
    default: 'TraktSync',
  },
  initialConfig: {
    type: Object,
    default: () => ({}),
  },
})

const emit = defineEmits(['save', 'close'])

const syncTypeItems = [
  { title: '全部（电影 + 整剧 + 单季）', value: 'all' },
  { title: '仅电影', value: 'movie' },
  { title: '仅剧集（整剧 + 单季）', value: 'tv' },
  { title: '仅整剧', value: 'show' },
  { title: '仅单季', value: 'season' },
]

const cronPresets = [
  { label: '每天 08:00', value: '0 8 * * *' },
  { label: '每 6 小时', value: '0 */6 * * *' },
  { label: '每 30 分钟', value: '*/30 * * * *' },
]

const parseCustomLists = (raw) => {
  if (!raw) return []
  if (Array.isArray(raw)) {
    return [...new Set(raw.map((s) => String(s || '').trim()).filter(Boolean))]
  }
  return [
    ...new Set(
      String(raw)
        .split(/[,\n\r]+/)
        .map((s) => s.trim())
        .filter(Boolean)
    ),
  ]
}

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

const form = reactive({
  enabled: props.initialConfig?.enabled ?? false,
  auth_mode: props.initialConfig?.auth_mode || 'public',
  trakt_username: props.initialConfig?.trakt_username || '',
  client_id: props.initialConfig?.client_id || '',
  client_secret: props.initialConfig?.client_secret || '',
  cron: props.initialConfig?.cron || '0 8 * * *',
  sync_type: props.initialConfig?.sync_type || 'all',
  add_and_enable: props.initialConfig?.add_and_enable ?? true,
  notify: props.initialConfig?.notify ?? true,
  use_proxy: props.initialConfig?.use_proxy ?? false,
  enable_sidebar_nav: props.initialConfig?.enable_sidebar_nav ?? false,
})

const customLists = ref(parseCustomLists(props.initialConfig?.custom_lists))
const customListInput = ref('')
const showSecret = ref(false)

const statusInfo = ref({
  authenticated: false,
  auth_status: 'unconfigured',
  has_refresh_token: false,
  token_expires_at: null,
  token_remaining_seconds: null,
  username_verified: false,
})

const verifyingPublic = ref(false)
const publicProfile = ref(null)
const publicError = ref('')

const requestingCode = ref(false)
const disconnecting = ref(false)
const deviceError = ref('')
const copiedCode = ref(false)
const deviceFlow = ref(null)

const saving = ref(false)
const saveError = ref('')

let pollTimer = null
let countdownTimer = null

const stopDeviceTimers = () => {
  if (pollTimer) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
  if (countdownTimer) {
    clearInterval(countdownTimer)
    countdownTimer = null
  }
}

const isPublicMode = computed(() => form.auth_mode === 'public')
const isDeviceMode = computed(() => form.auth_mode === 'device')

const formatRemaining = (seconds) => {
  if (seconds === null || seconds === undefined) return ''
  if (seconds <= 0) return '已过期'
  const hours = Math.floor(seconds / 3600)
  const mins = Math.floor((seconds % 3600) / 60)
  if (hours >= 24) {
    return `${Math.floor(hours / 24)} 天 ${hours % 24} 小时`
  }
  return `${hours} 小时 ${mins} 分钟`
}

const loadStatus = async () => {
  if (!props.api?.get) return
  try {
    const raw = await props.api.get(`plugin/${props.pluginId}/status`)
    const res = unwrapResponse(raw)
    if (res.success && res.data) {
      statusInfo.value = res.data
      if (!props.initialConfig || Object.keys(props.initialConfig).length === 0) {
        form.enabled = !!res.data.enabled
        form.auth_mode = res.data.auth_mode || 'public'
        form.trakt_username = res.data.trakt_username || ''
        form.cron = res.data.cron || '0 8 * * *'
        form.sync_type = res.data.sync_type || 'all'
        form.add_and_enable = res.data.add_and_enable ?? true
        form.notify = res.data.notify ?? true
        form.use_proxy = res.data.use_proxy ?? false
        form.enable_sidebar_nav = res.data.enable_sidebar_nav ?? false
        if (Array.isArray(res.data.custom_lists)) {
          customLists.value = res.data.custom_lists
        }
      }
    }
  } catch (_) {
    // 忽略初次加载时的静默失败，允许离线填写配置
  }
}

const addCustomList = () => {
  const val = customListInput.value.trim()
  if (!val) return
  if (!customLists.value.includes(val)) {
    customLists.value.push(val)
  }
  customListInput.value = ''
}

const removeCustomList = (idx) => {
  customLists.value.splice(idx, 1)
}

const handleVerifyPublic = async () => {
  publicError.value = ''
  publicProfile.value = null
  if (!form.client_id.trim() || !form.trakt_username.trim()) {
    publicError.value = '请先填写 Client ID 与 Trakt 用户名'
    return
  }
  verifyingPublic.value = true
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/verify_public`, {
      client_id: form.client_id.trim(),
      trakt_username: form.trakt_username.trim(),
      use_proxy: form.use_proxy,
    })
    const res = unwrapResponse(raw)
    if (!res.success) {
      publicError.value = res.message || '公开账号验证失败'
      return
    }
    publicProfile.value = res.data
    statusInfo.value.username_verified = true
    statusInfo.value.auth_status = 'public_ready'
  } catch (err) {
    publicError.value = err?.message || '验证请求异常'
  } finally {
    verifyingPublic.value = false
  }
}

const schedulePoll = (delayMs) => {
  pollTimer = setTimeout(pollDeviceOnce, delayMs)
}

const pollDeviceOnce = async () => {
  if (!deviceFlow.value || !deviceFlow.value.polling) return
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/device/poll`, {
      device_code: deviceFlow.value.device_code,
      client_id: form.client_id.trim(),
      client_secret: form.client_secret.trim(),
      use_proxy: form.use_proxy,
    })
    const res = unwrapResponse(raw)
    if (!res.success) {
      deviceFlow.value.polling = false
      deviceError.value = res.message || '轮询授权失败'
      stopDeviceTimers()
      return
    }
    const status = res.data?.status
    if (status === 'pending') {
      schedulePoll((deviceFlow.value.interval || 5) * 1000)
    } else if (status === 'slow_down') {
      deviceFlow.value.interval = Math.max((deviceFlow.value.interval || 5) + 5, res.data?.interval || 10)
      schedulePoll(deviceFlow.value.interval * 1000)
    } else if (status === 'authorized') {
      stopDeviceTimers()
      deviceFlow.value.polling = false
      deviceFlow.value.status = 'authorized'
      if (res.data?.username && !form.trakt_username) {
        form.trakt_username = res.data.username
      }
      await loadStatus()
    } else {
      stopDeviceTimers()
      deviceFlow.value.polling = false
      deviceFlow.value.status = status || 'expired'
      const msgMap = {
        expired: '设备授权码已过期，请重新生成',
        denied: '您已拒绝授权，请重新发起授权',
        already_used: '设备授权码已被使用，请重新生成',
      }
      deviceError.value = msgMap[status] || '授权未完成，请重试'
    }
  } catch (err) {
    stopDeviceTimers()
    if (deviceFlow.value) deviceFlow.value.polling = false
    deviceError.value = err?.message || '轮询授权异常'
  }
}

const handleStartDeviceFlow = async () => {
  deviceError.value = ''
  copiedCode.value = false
  stopDeviceTimers()
  if (!form.client_id.trim() || !form.client_secret.trim()) {
    deviceError.value = '使用 OAuth Device Flow 请先填写 Client ID 与 Client Secret'
    return
  }
  requestingCode.value = true
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/device/code`, {
      client_id: form.client_id.trim(),
      client_secret: form.client_secret.trim(),
      use_proxy: form.use_proxy,
    })
    const res = unwrapResponse(raw)
    if (!res.success || !res.data) {
      deviceError.value = res.message || '获取设备授权码失败'
      return
    }
    const data = res.data
    deviceFlow.value = {
      device_code: data.device_code,
      user_code: data.user_code,
      verification_url: data.verification_url || 'https://trakt.tv/activate',
      expires_in: data.expires_in || 600,
      interval: data.interval || 5,
      remainingSeconds: data.expires_in || 600,
      status: 'pending',
      polling: true,
    }
    countdownTimer = setInterval(() => {
      if (!deviceFlow.value) return
      if (deviceFlow.value.remainingSeconds > 0) {
        deviceFlow.value.remainingSeconds -= 1
      } else {
        stopDeviceTimers()
        deviceFlow.value.polling = false
        deviceFlow.value.status = 'expired'
      }
    }, 1000)
    schedulePoll((data.interval || 5) * 1000)
  } catch (err) {
    deviceError.value = err?.message || '获取设备授权码异常'
  } finally {
    requestingCode.value = false
  }
}

const handleCopyCode = async () => {
  const code = deviceFlow.value?.user_code
  if (!code) return
  try {
    await navigator.clipboard.writeText(code)
    copiedCode.value = true
    setTimeout(() => {
      copiedCode.value = false
    }, 2000)
  } catch (_) {
    copiedCode.value = false
  }
}

const handleDisconnect = async () => {
  disconnecting.value = true
  deviceError.value = ''
  stopDeviceTimers()
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/device/disconnect`, {})
    const res = unwrapResponse(raw)
    if (res.success) {
      deviceFlow.value = null
      await loadStatus()
    } else {
      deviceError.value = res.message || '断开授权失败'
    }
  } catch (err) {
    deviceError.value = err?.message || '断开授权异常'
  } finally {
    disconnecting.value = false
  }
}

const handleSave = async () => {
  saveError.value = ''
  if (customListInput.value.trim()) {
    addCustomList()
  }
  saving.value = true
  try {
    const payload = {
      ...(props.initialConfig || {}),
      enabled: form.enabled,
      auth_mode: form.auth_mode,
      trakt_username: form.trakt_username.trim(),
      client_id: form.client_id.trim(),
      client_secret: form.client_secret.trim(),
      cron: form.cron.trim() || '0 8 * * *',
      sync_type: form.sync_type,
      custom_lists: customLists.value.join(','),
      add_and_enable: form.add_and_enable,
      notify: form.notify,
      use_proxy: form.use_proxy,
      enable_sidebar_nav: form.enable_sidebar_nav,
    }
    const raw = await props.api.put(`plugin/${props.pluginId}`, payload)
    const res = unwrapResponse(raw)
    if (res && res.success === false) {
      saveError.value = res.message || '保存配置失败'
      return
    }
    emit('save')
  } catch (err) {
    saveError.value = err?.message || '保存配置异常'
  } finally {
    saving.value = false
  }
}

onMounted(() => {
  loadStatus()
})

onBeforeUnmount(() => {
  stopDeviceTimers()
})
</script>

<template>
  <div class="mp-trakt-cfg">
    <div class="mp-trakt-cfg__header">
      <div class="mp-trakt-cfg__title-group">
        <v-icon icon="mdi-movie-check-outline" color="primary" size="24" />
        <div>
          <div class="mp-trakt-cfg__title">Trakt想看 · 插件设置</div>
          <div class="mp-trakt-cfg__subtitle">支持免 OAuth 公开账号模式与 Device Flow 私密授权模式</div>
        </div>
      </div>
      <v-switch
        v-model="form.enabled"
        color="primary"
        label="启用插件"
        hide-details
        density="compact"
      />
    </div>

    <!-- Section 1: 认证模式双卡片 -->
    <div class="mp-trakt-cfg__section">
      <div class="mp-trakt-cfg__section-title">1. Trakt 认证模式</div>
      <div class="mp-trakt-cfg__mode-grid">
        <!-- 公开模式卡片 -->
        <div
          class="mp-trakt-cfg__mode-card"
          :class="{ 'mp-trakt-cfg__mode-card--active': isPublicMode }"
          @click="form.auth_mode = 'public'"
        >
          <div class="mp-trakt-cfg__mode-card-head">
            <div class="mp-trakt-cfg__mode-name">公开账号模式 (免 OAuth)</div>
            <span class="mp-trakt-cfg__pill mp-trakt-cfg__pill--green">免费推荐</span>
          </div>
          <div class="mp-trakt-cfg__mode-desc">
            仅需 Client ID + Trakt 用户名，零 OAuth 应用配额占用，令牌永不过期，适合公开 Watchlist 与公开列表。
          </div>
        </div>

        <!-- OAuth Device Flow 卡片 -->
        <div
          class="mp-trakt-cfg__mode-card"
          :class="{ 'mp-trakt-cfg__mode-card--active': isDeviceMode }"
          @click="form.auth_mode = 'device'"
        >
          <div class="mp-trakt-cfg__mode-card-head">
            <div class="mp-trakt-cfg__mode-name">OAuth 授权模式 (Device Flow)</div>
            <span class="mp-trakt-cfg__pill mp-trakt-cfg__pill--blue">私密/VIP</span>
          </div>
          <div class="mp-trakt-cfg__mode-desc">
            支持私密账号与私人列表。内置 8 位设备码授权与 24h 令牌自动刷新，无需回调域名与 OOB。
          </div>
        </div>
      </div>

      <!-- 公开模式表单 -->
      <v-card v-if="isPublicMode" variant="outlined" class="mp-trakt-cfg__auth-panel">
        <v-card-text>
          <v-row dense>
            <v-col cols="12" md="6">
              <v-text-field
                v-model="form.client_id"
                label="Trakt Client ID"
                placeholder="输入 Trakt 应用 Client ID"
                variant="outlined"
                density="compact"
                hide-details="auto"
              />
            </v-col>
            <v-col cols="12" md="6">
              <v-text-field
                v-model="form.trakt_username"
                label="Trakt 用户名 (Slug / Username)"
                placeholder="例如：justin"
                variant="outlined"
                density="compact"
                hide-details="auto"
              />
            </v-col>
          </v-row>
          <div class="mp-trakt-cfg__auth-actions">
            <v-btn
              color="success"
              variant="tonal"
              size="small"
              :loading="verifyingPublic"
              prepend-icon="mdi-account-check-outline"
              @click="handleVerifyPublic"
            >
              验证公开账号
            </v-btn>
            <span v-if="statusInfo.username_verified && !publicError" class="mp-trakt-cfg__status-ok">
              <v-icon icon="mdi-check-circle" size="16" /> 已就绪 (@{{ publicProfile?.username || form.trakt_username }})
            </span>
          </div>
          <v-alert v-if="publicProfile" type="success" variant="tonal" density="compact" class="mp-trakt-cfg__alert">
            公开账号验证成功：{{ publicProfile.name || publicProfile.username }}
            <span v-if="publicProfile.watchlist_count !== null && publicProfile.watchlist_count !== undefined">
              · Watchlist 共 {{ publicProfile.watchlist_count }} 部电影条目可读
            </span>
          </v-alert>
          <v-alert v-if="publicError" type="error" variant="tonal" density="compact" class="mp-trakt-cfg__alert">
            {{ publicError }}
          </v-alert>
        </v-card-text>
      </v-card>

      <!-- OAuth Device Flow 表单 -->
      <v-card v-else variant="outlined" class="mp-trakt-cfg__auth-panel">
        <v-card-text>
          <v-alert type="warning" variant="tonal" density="compact" class="mp-trakt-cfg__alert mp-trakt-cfg__alert--top">
            Trakt 免费账户限制最多 <strong>1 个活跃 OAuth 应用</strong>，且 Access Token 约 24 小时自动续期；若 Watchlist 为公开状态，建议优先使用免配额的「公开账号模式」。
          </v-alert>

          <v-row dense>
            <v-col cols="12" md="6">
              <v-text-field
                v-model="form.client_id"
                label="Trakt Client ID"
                placeholder="输入 Trakt 应用 Client ID"
                variant="outlined"
                density="compact"
                hide-details="auto"
              />
            </v-col>
            <v-col cols="12" md="6">
              <v-text-field
                v-model="form.client_secret"
                :type="showSecret ? 'text' : 'password'"
                :append-inner-icon="showSecret ? 'mdi-eye-off' : 'mdi-eye'"
                label="Trakt Client Secret"
                placeholder="输入 Trakt 应用 Client Secret"
                variant="outlined"
                density="compact"
                hide-details="auto"
                @click:append-inner="showSecret = !showSecret"
              />
            </v-col>
          </v-row>

          <div class="mp-trakt-cfg__auth-actions">
            <v-btn
              color="primary"
              variant="tonal"
              size="small"
              :loading="requestingCode"
              prepend-icon="mdi-qrcode"
              @click="handleStartDeviceFlow"
            >
              {{ statusInfo.has_refresh_token ? '重新生成设备授权码' : '获取设备授权码' }}
            </v-btn>
            <v-btn
              v-if="statusInfo.has_refresh_token"
              color="error"
              variant="text"
              size="small"
              :loading="disconnecting"
              prepend-icon="mdi-link-off"
              @click="handleDisconnect"
            >
              断开授权
            </v-btn>
            <span v-if="statusInfo.has_refresh_token" class="mp-trakt-cfg__status-ok">
              <v-icon icon="mdi-shield-check" size="16" />
              OAuth 已连接
              <span v-if="statusInfo.token_remaining_seconds !== null">
                （当前令牌剩余 {{ formatRemaining(statusInfo.token_remaining_seconds) }}，将自动刷新）
              </span>
            </span>
          </div>

          <!-- 内联 8 位设备码面板 -->
          <div v-if="deviceFlow" class="mp-trakt-cfg__device-box">
            <div class="mp-trakt-cfg__device-row">
              <div>
                <div class="mp-trakt-cfg__device-label">请在 Trakt 激活页面输入以下 8 位授权码：</div>
                <div class="mp-trakt-cfg__device-code">{{ deviceFlow.user_code }}</div>
              </div>
              <div class="mp-trakt-cfg__device-btns">
                <v-btn size="small" variant="outlined" prepend-icon="mdi-content-copy" @click="handleCopyCode">
                  {{ copiedCode ? '已复制' : '复制授权码' }}
                </v-btn>
                <v-btn
                  size="small"
                  color="primary"
                  variant="flat"
                  :href="deviceFlow.verification_url"
                  target="_blank"
                  rel="noopener noreferrer"
                  prepend-icon="mdi-open-in-new"
                >
                  打开 trakt.tv/activate
                </v-btn>
              </div>
            </div>
            <div class="mp-trakt-cfg__device-poll">
              <template v-if="deviceFlow.polling">
                <v-progress-circular indeterminate size="16" width="2" color="primary" />
                <span>正在等待您在浏览器中完成授权…（剩余 {{ deviceFlow.remainingSeconds }} 秒）</span>
              </template>
              <template v-else-if="deviceFlow.status === 'authorized'">
                <v-icon icon="mdi-check-circle" color="success" size="18" />
                <span class="mp-trakt-cfg__status-ok">OAuth 授权成功！令牌已自动保存。</span>
              </template>
            </div>
          </div>

          <v-alert v-if="deviceError" type="error" variant="tonal" density="compact" class="mp-trakt-cfg__alert">
            {{ deviceError }}
          </v-alert>
        </v-card-text>
      </v-card>
    </div>

    <!-- Section 2: 同步与订阅设置 -->
    <div class="mp-trakt-cfg__section">
      <div class="mp-trakt-cfg__section-title">2. 同步策略与功能开关</div>
      <v-card variant="outlined" class="mp-trakt-cfg__auth-panel">
        <v-card-text>
          <v-row dense>
            <v-col cols="12" md="6">
              <v-text-field
                v-model="form.cron"
                label="同步周期 (Cron)"
                placeholder="0 8 * * *"
                variant="outlined"
                density="compact"
                hide-details="auto"
              />
              <div class="mp-trakt-cfg__cron-presets">
                <v-chip
                  v-for="preset in cronPresets"
                  :key="preset.value"
                  size="x-small"
                  variant="tonal"
                  @click="form.cron = preset.value"
                >
                  {{ preset.label }}
                </v-chip>
              </div>
            </v-col>
            <v-col cols="12" md="6">
              <v-select
                v-model="form.sync_type"
                :items="syncTypeItems"
                item-title="title"
                item-value="value"
                label="Watchlist 同步类型"
                variant="outlined"
                density="compact"
                hide-details="auto"
              />
            </v-col>
          </v-row>

          <!-- 自定义列表标签编辑器 -->
          <div class="mp-trakt-cfg__lists-editor">
            <div class="mp-trakt-cfg__lists-label">自定义列表（支持 username/list_id 或完整 URL，支持电影/整剧/单季全同步）</div>
            <div class="mp-trakt-cfg__lists-input-row">
              <v-text-field
                v-model="customListInput"
                placeholder="例如：justin/imdb-top-rated 或 https://trakt.tv/users/justin/lists/imdb-top-rated"
                variant="outlined"
                density="compact"
                hide-details
                @keyup.enter="addCustomList"
              />
              <v-btn color="primary" variant="tonal" @click="addCustomList">添加</v-btn>
            </div>
            <div v-if="customLists.length" class="mp-trakt-cfg__chips">
              <v-chip
                v-for="(item, idx) in customLists"
                :key="item"
                closable
                size="small"
                color="primary"
                variant="tonal"
                @click:close="removeCustomList(idx)"
              >
                {{ item }}
              </v-chip>
            </div>
          </div>

          <!-- 2x2 功能开关 -->
          <v-row dense class="mp-trakt-cfg__switches">
            <v-col cols="12" sm="6">
              <v-switch
                v-model="form.add_and_enable"
                color="primary"
                label="新增订阅默认激活（关闭则添加为暂停状态 S）"
                hide-details
                density="compact"
              />
            </v-col>
            <v-col cols="12" sm="6">
              <v-switch
                v-model="form.notify"
                color="primary"
                label="同步完成发送通知"
                hide-details
                density="compact"
              />
            </v-col>
            <v-col cols="12" sm="6">
              <v-switch
                v-model="form.use_proxy"
                color="primary"
                label="使用系统代理访问 Trakt API"
                hide-details
                density="compact"
              />
            </v-col>
            <v-col cols="12" sm="6">
              <v-switch
                v-model="form.enable_sidebar_nav"
                color="primary"
                label="显示到左侧导航栏（默认关闭）"
                hide-details
                density="compact"
              />
            </v-col>
          </v-row>
        </v-card-text>
      </v-card>
    </div>

    <v-alert v-if="saveError" type="error" variant="tonal" density="compact" class="mp-trakt-cfg__alert">
      {{ saveError }}
    </v-alert>

    <div class="mp-trakt-cfg__footer">
      <v-btn variant="text" @click="emit('close')">取消</v-btn>
      <v-btn color="primary" variant="flat" :loading="saving" prepend-icon="mdi-content-save" @click="handleSave">
        保存配置
      </v-btn>
    </div>
  </div>
</template>

<style>
.mp-trakt-cfg {
  display: flex;
  flex-direction: column;
  gap: 16px;
  padding: 4px 2px;
}

.mp-trakt-cfg__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.mp-trakt-cfg__title-group {
  display: flex;
  align-items: center;
  gap: 10px;
}

.mp-trakt-cfg__title {
  font-size: 1.05rem;
  font-weight: 600;
}

.mp-trakt-cfg__subtitle {
  font-size: 0.8rem;
  opacity: 0.72;
}

.mp-trakt-cfg__section {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.mp-trakt-cfg__section-title {
  font-size: 0.9rem;
  font-weight: 600;
}

.mp-trakt-cfg__mode-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

@media (max-width: 720px) {
  .mp-trakt-cfg__mode-grid {
    grid-template-columns: 1fr;
  }
}

.mp-trakt-cfg__mode-card {
  border: 1px solid rgba(128, 128, 128, 0.28);
  border-radius: 10px;
  padding: 12px 14px;
  cursor: pointer;
  transition: border-color 0.2s ease, background-color 0.2s ease;
}

.mp-trakt-cfg__mode-card--active {
  border-color: rgb(var(--v-theme-primary, 25, 118, 210));
  background: rgba(25, 118, 210, 0.06);
}

.mp-trakt-cfg__mode-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 6px;
}

.mp-trakt-cfg__mode-name {
  font-weight: 600;
  font-size: 0.92rem;
}

.mp-trakt-cfg__mode-desc {
  font-size: 0.8rem;
  line-height: 1.45;
  opacity: 0.78;
}

.mp-trakt-cfg__pill {
  display: inline-flex;
  align-items: center;
  border-radius: 999px;
  padding: 2px 8px;
  font-size: 0.72rem;
  font-weight: 600;
}

.mp-trakt-cfg__pill--green {
  background: rgba(46, 125, 50, 0.16);
  color: #2e7d32;
}

.mp-trakt-cfg__pill--blue {
  background: rgba(25, 118, 210, 0.16);
  color: #1976d2;
}

.mp-trakt-cfg__auth-panel {
  border-radius: 10px;
}

.mp-trakt-cfg__auth-actions {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  margin-top: 12px;
}

.mp-trakt-cfg__status-ok {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 0.82rem;
  color: #2e7d32;
  font-weight: 500;
}

.mp-trakt-cfg__alert {
  margin-top: 12px;
}

.mp-trakt-cfg__alert--top {
  margin-top: 0;
  margin-bottom: 12px;
}

.mp-trakt-cfg__device-box {
  margin-top: 12px;
  padding: 12px 14px;
  border-radius: 8px;
  border: 1px dashed rgba(25, 118, 210, 0.45);
  background: rgba(25, 118, 210, 0.04);
}

.mp-trakt-cfg__device-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.mp-trakt-cfg__device-label {
  font-size: 0.8rem;
  opacity: 0.78;
}

.mp-trakt-cfg__device-code {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 1.5rem;
  font-weight: 700;
  letter-spacing: 0.16em;
  margin-top: 4px;
}

.mp-trakt-cfg__device-btns {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}

.mp-trakt-cfg__device-poll {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 10px;
  font-size: 0.82rem;
}

.mp-trakt-cfg__cron-presets {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  margin-top: 6px;
}

.mp-trakt-cfg__lists-editor {
  margin-top: 14px;
}

.mp-trakt-cfg__lists-label {
  font-size: 0.82rem;
  opacity: 0.8;
  margin-bottom: 6px;
}

.mp-trakt-cfg__lists-input-row {
  display: flex;
  gap: 8px;
  align-items: center;
}

.mp-trakt-cfg__chips {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  margin-top: 8px;
}

.mp-trakt-cfg__switches {
  margin-top: 10px;
}

.mp-trakt-cfg__footer {
  display: flex;
  justify-content: flex-end;
  gap: 10px;
  padding-top: 6px;
}
</style>
