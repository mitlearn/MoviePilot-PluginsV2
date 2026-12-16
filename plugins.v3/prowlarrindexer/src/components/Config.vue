<template>
  <div class="mp-prowlarr-cfg">
    <div class="cfg-header">
      <div class="cfg-title-group">
        <div class="cfg-title-row">
          <span class="cfg-title">Prowlarr 索引器</span>
          <v-chip
            size="small"
            variant="tonal"
            :color="statusChipColor"
          >
            {{ statusChipText }}
          </v-chip>
        </div>
        <div class="cfg-subtitle">
          批量聚合 Prowlarr 私有与半私有站点搜索 · 站点管理自动联动
        </div>
      </div>
      <div class="cfg-enable-box">
        <v-switch
          v-model="form.enabled"
          color="primary"
          label="启用插件"
          hide-details
          density="compact"
        />
      </div>
    </div>

    <v-card variant="outlined" class="cfg-card">
      <div class="cfg-section-title">服务连接</div>
      <div class="cfg-grid-2">
        <v-text-field
          v-model="form.host"
          label="服务器地址"
          placeholder="http://127.0.0.1:9696"
          hint="须以 http:// 或 https:// 开头"
          persistent-hint
          variant="outlined"
          density="comfortable"
        />
        <v-text-field
          v-model="form.api_key"
          label="API 密钥"
          placeholder="在 Prowlarr 设置 → 通用 → 安全中查看"
          hint="密钥仅用于后台鉴权，不会暴露于日志与页面链接"
          persistent-hint
          variant="outlined"
          density="comfortable"
          :type="showApiKey ? 'text' : 'password'"
        >
          <template #append-inner>
            <v-btn
              variant="text"
              size="small"
              icon
              :aria-label="showApiKey ? '隐藏密钥' : '显示密钥'"
              @click="showApiKey = !showApiKey"
            >
              <v-icon :icon="showApiKey ? 'mdi-eye-off' : 'mdi-eye'" size="18" />
            </v-btn>
          </template>
        </v-text-field>
      </div>

      <div class="cfg-test-row">
        <v-btn
          color="primary"
          variant="tonal"
          :loading="testing"
          :disabled="testing"
          prepend-icon="mdi-lan-connect"
          @click="testConnection"
        >
          测试连接
        </v-btn>
        <span class="cfg-test-hint">无需先保存即可验证当前表单的连通性与认证</span>
      </div>

      <v-alert
        v-if="testResult"
        :type="testResult.success ? 'success' : 'error'"
        variant="tonal"
        density="compact"
        class="cfg-inline-alert"
      >
        {{ testResult.message }}
      </v-alert>
    </v-card>

    <v-card variant="outlined" class="cfg-card">
      <div class="cfg-section-title">同步与网络</div>
      <div class="cfg-grid-2">
        <v-text-field
          v-model="form.cron"
          label="同步周期 (Cron)"
          placeholder="0 0 */12 * *"
          hint="5 位 Cron 表达式，默认每 12 小时同步一次"
          persistent-hint
          variant="outlined"
          density="comfortable"
        />
        <div class="cfg-switch-col">
          <v-switch
            v-model="form.proxy"
            color="primary"
            label="使用系统代理"
            hint="访问 Prowlarr 服务时走系统代理配置"
            persistent-hint
            density="compact"
          />
          <v-switch
            v-model="form.onlyonce"
            color="primary"
            label="立即同步一次"
            hint="保存后由系统调度器执行一次全量索引器同步"
            persistent-hint
            density="compact"
          />
        </div>
      </div>
    </v-card>

    <div class="cfg-linkage-strip">
      <div class="cfg-linkage-pill">
        <v-icon icon="mdi-shield-lock-outline" size="16" />
        <span>仅私有/半私有 · 中文自动回退英文/IMDb</span>
      </div>
      <div class="cfg-linkage-pill">
        <v-icon icon="mdi-music-note-outline" size="16" />
        <span>
          音乐分类 3000：随系统开启/关闭（当前{{ statusInfo.music_enable ? '已开启' : '已关闭' }}）
        </span>
      </div>
    </div>

    <div class="cfg-guide-box">
      <button type="button" class="cfg-guide-toggle" @click="guideOpen = !guideOpen">
        <span>快速配置指引</span>
        <v-icon :icon="guideOpen ? 'mdi-chevron-up' : 'mdi-chevron-down'" size="18" />
      </button>
      <div v-show="guideOpen" class="cfg-guide-body">
        <div class="cfg-guide-step">1. 填写 Prowlarr 地址与 API Key，点击「测试连接」确认连通。</div>
        <div class="cfg-guide-step">2. 打开「启用插件」并保存，系统将同步私有与半私有索引器。</div>
        <div class="cfg-guide-step">3. 在「详情工作台」点击「一键同步到站点管理」接入虚拟站点。</div>
        <div class="cfg-guide-step">4. 如需 RSS 订阅模式，可在工作台矩阵中按需安全复制 RSS 链接。</div>
      </div>
    </div>

    <v-alert
      v-if="saveError"
      type="error"
      variant="tonal"
      density="compact"
      class="cfg-inline-alert"
    >
      {{ saveError }}
    </v-alert>

    <div class="cfg-footer">
      <v-btn variant="text" :disabled="saving" @click="cancelConfig">取消</v-btn>
      <v-btn color="primary" variant="flat" :loading="saving" :disabled="saving" @click="saveConfig">
        保存
      </v-btn>
    </div>
  </div>
</template>

<script setup>
import { computed, onMounted, reactive, ref, watch } from 'vue';

const props = defineProps({
  initialConfig: {
    type: Object,
    default: () => ({}),
  },
  api: {
    type: Object,
    required: true,
  },
  pluginId: {
    type: String,
    default: 'ProwlarrIndexer',
  },
});

const emit = defineEmits(['close', 'save']);

const form = reactive({
  enabled: false,
  host: '',
  api_key: '',
  proxy: false,
  cron: '0 0 */12 * *',
  onlyonce: false,
});

const showApiKey = ref(false);
const testing = ref(false);
const saving = ref(false);
const guideOpen = ref(false);
const testResult = ref(null);
const saveError = ref('');
const statusInfo = ref({
  online: null,
  latency_ms: null,
  music_enable: false,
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

watch(
  () => props.initialConfig,
  (cfg) => {
    const src = cfg || {};
    form.enabled = Boolean(src.enabled ?? false);
    form.host = String(src.host ?? '');
    form.api_key = String(src.api_key ?? '');
    form.proxy = Boolean(src.proxy ?? false);
    form.cron = String(src.cron || '0 0 */12 * *');
    form.onlyonce = Boolean(src.onlyonce ?? false);
  },
  { immediate: true, deep: true },
);

const statusChipColor = computed(() => {
  if (testing.value) return 'info';
  if (statusInfo.value.online === true) return 'success';
  if (statusInfo.value.online === false) return 'error';
  return 'default';
});

const statusChipText = computed(() => {
  if (testing.value) return '检测中...';
  if (statusInfo.value.online === true) {
    return statusInfo.value.latency_ms != null
      ? `在线 · ${statusInfo.value.latency_ms}ms`
      : '在线';
  }
  if (statusInfo.value.online === false) return '离线';
  return '未测试';
});

async function loadStatus() {
  if (!props.api || typeof props.api.get !== 'function') return;
  try {
    const raw = await props.api.get(`plugin/${props.pluginId}/status`);
    const resp = unwrapResponse(raw);
    if (resp.success && resp.data) {
      statusInfo.value = {
        online: resp.data.online ?? null,
        latency_ms: resp.data.latency_ms ?? null,
        music_enable: Boolean(resp.data.music_enable),
      };
    }
  } catch {
    // Keep silent on initial status probe failure
  }
}

async function testConnection() {
  testing.value = true;
  testResult.value = null;
  try {
    const raw = await props.api.post(`plugin/${props.pluginId}/test_connection`, {
      host: (form.host || '').trim().replace(/\/+$/, ''),
      api_key: (form.api_key || '').trim(),
      proxy: Boolean(form.proxy),
    });
    const resp = unwrapResponse(raw);
    testResult.value = {
      success: Boolean(resp.success),
      message: resp.message || (resp.success ? '连接成功' : '连接失败'),
    };
    if (resp.data) {
      statusInfo.value = {
        ...statusInfo.value,
        online: resp.data.online,
        latency_ms: resp.data.latency_ms ?? null,
      };
    }
  } catch (err) {
    testResult.value = {
      success: false,
      message: err?.message || '连接测试请求失败',
    };
  } finally {
    testing.value = false;
  }
}

async function saveConfig() {
  saving.value = true;
  saveError.value = '';
  try {
    const payload = {
      enabled: Boolean(form.enabled),
      host: (form.host || '').trim().replace(/\/+$/, ''),
      api_key: (form.api_key || '').trim(),
      proxy: Boolean(form.proxy),
      cron: (form.cron || '0 0 */12 * *').trim() || '0 0 */12 * *',
      onlyonce: Boolean(form.onlyonce),
    };
    await props.api.put(`plugin/${props.pluginId}`, payload);
    emit('save');
  } catch (err) {
    saveError.value = err?.message || '保存配置失败，请重试';
  } finally {
    saving.value = false;
  }
}

function cancelConfig() {
  emit('close');
}

onMounted(loadStatus);
</script>

<style>
.mp-prowlarr-cfg {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 4px 2px;
}
.mp-prowlarr-cfg .cfg-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.mp-prowlarr-cfg .cfg-title-group {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.mp-prowlarr-cfg .cfg-title-row {
  display: flex;
  align-items: center;
  gap: 10px;
}
.mp-prowlarr-cfg .cfg-title {
  font-size: 1.08rem;
  font-weight: 600;
}
.mp-prowlarr-cfg .cfg-subtitle {
  font-size: 0.82rem;
  opacity: 0.72;
}
.mp-prowlarr-cfg .cfg-enable-box {
  display: flex;
  align-items: center;
}
.mp-prowlarr-cfg .cfg-card {
  padding: 14px 16px;
  border-radius: 10px;
}
.mp-prowlarr-cfg .cfg-section-title {
  font-size: 0.88rem;
  font-weight: 600;
  margin-bottom: 12px;
  opacity: 0.9;
}
.mp-prowlarr-cfg .cfg-grid-2 {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px;
}
.mp-prowlarr-cfg .cfg-switch-col {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.mp-prowlarr-cfg .cfg-test-row {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-top: 12px;
  flex-wrap: wrap;
}
.mp-prowlarr-cfg .cfg-test-hint {
  font-size: 0.8rem;
  opacity: 0.68;
}
.mp-prowlarr-cfg .cfg-inline-alert {
  margin-top: 10px;
}
.mp-prowlarr-cfg .cfg-linkage-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
}
.mp-prowlarr-cfg .cfg-linkage-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 12px;
  border-radius: 8px;
  font-size: 0.8rem;
  background: rgba(128, 128, 128, 0.1);
  border: 1px solid rgba(128, 128, 128, 0.22);
}
.mp-prowlarr-cfg .cfg-guide-box {
  border-radius: 10px;
  border: 1px solid rgba(128, 128, 128, 0.22);
  overflow: hidden;
}
.mp-prowlarr-cfg .cfg-guide-toggle {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 10px 14px;
  font-size: 0.86rem;
  font-weight: 500;
  background: transparent;
  border: none;
  color: inherit;
  cursor: pointer;
}
.mp-prowlarr-cfg .cfg-guide-body {
  padding: 4px 14px 12px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 0.82rem;
  opacity: 0.82;
}
.mp-prowlarr-cfg .cfg-footer {
  display: flex;
  justify-content: flex-end;
  gap: 10px;
  padding-top: 6px;
}
@media (max-width: 720px) {
  .mp-prowlarr-cfg .cfg-grid-2 {
    grid-template-columns: 1fr;
  }
}
</style>
