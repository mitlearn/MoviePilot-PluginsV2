import { importShared } from './__federation_fn_import.js';

const {
  computed,
  createBlock,
  createCommentVNode,
  createElementBlock,
  createTextVNode,
  createVNode,
  defineComponent,
  onMounted,
  openBlock,
  reactive,
  ref,
  resolveComponent,
  toDisplayString,
  vShow,
  watch,
  withCtx,
  withDirectives,
} = await importShared('vue');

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

const _sfc_main = defineComponent({
  name: 'ProwlarrIndexerConfig',
  props: {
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
  },
  emits: ['close', 'save'],
  setup(props, { emit }) {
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
      } catch (_err) {
        // Ignore initial probe error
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

    return () => {
      const _component_v_chip = resolveComponent('v-chip');
      const _component_v_switch = resolveComponent('v-switch');
      const _component_v_card = resolveComponent('v-card');
      const _component_v_text_field = resolveComponent('v-text-field');
      const _component_v_btn = resolveComponent('v-btn');
      const _component_v_icon = resolveComponent('v-icon');
      const _component_v_alert = resolveComponent('v-alert');

      return (
        openBlock(),
        createElementBlock('div', { class: 'mp-prowlarr-cfg' }, [
          createVNode('div', { class: 'cfg-header' }, [
            createVNode('div', { class: 'cfg-title-group' }, [
              createVNode('div', { class: 'cfg-title-row' }, [
                createVNode('span', { class: 'cfg-title' }, 'Prowlarr 索引器'),
                createVNode(
                  _component_v_chip,
                  {
                    size: 'small',
                    variant: 'tonal',
                    color: statusChipColor.value,
                  },
                  {
                    default: withCtx(() => [createTextVNode(toDisplayString(statusChipText.value))]),
                  },
                ),
              ]),
              createVNode(
                'div',
                { class: 'cfg-subtitle' },
                '批量聚合 Prowlarr 私有与半私有站点搜索 · 站点管理自动联动',
              ),
            ]),
            createVNode('div', { class: 'cfg-enable-box' }, [
              createVNode(_component_v_switch, {
                modelValue: form.enabled,
                'onUpdate:modelValue': ($event) => {
                  form.enabled = $event;
                },
                color: 'primary',
                label: '启用插件',
                'hide-details': true,
                density: 'compact',
              }),
            ]),
          ]),

          createVNode(
            _component_v_card,
            { variant: 'outlined', class: 'cfg-card' },
            {
              default: withCtx(() => [
                createVNode('div', { class: 'cfg-section-title' }, '服务连接'),
                createVNode('div', { class: 'cfg-grid-2' }, [
                  createVNode(_component_v_text_field, {
                    modelValue: form.host,
                    'onUpdate:modelValue': ($event) => {
                      form.host = $event;
                    },
                    label: '服务器地址',
                    placeholder: 'http://127.0.0.1:9696',
                    hint: '须以 http:// 或 https:// 开头',
                    'persistent-hint': true,
                    variant: 'outlined',
                    density: 'comfortable',
                  }),
                  createVNode(
                    _component_v_text_field,
                    {
                      modelValue: form.api_key,
                      'onUpdate:modelValue': ($event) => {
                        form.api_key = $event;
                      },
                      label: 'API 密钥',
                      placeholder: '在 Prowlarr 设置 → 通用 → 安全中查看',
                      hint: '密钥仅用于后台鉴权，不会暴露于日志与页面链接',
                      'persistent-hint': true,
                      variant: 'outlined',
                      density: 'comfortable',
                      type: showApiKey.value ? 'text' : 'password',
                    },
                    {
                      'append-inner': withCtx(() => [
                        createVNode(
                          _component_v_btn,
                          {
                            variant: 'text',
                            size: 'small',
                            icon: true,
                            'aria-label': showApiKey.value ? '隐藏密钥' : '显示密钥',
                            onClick: () => {
                              showApiKey.value = !showApiKey.value;
                            },
                          },
                          {
                            default: withCtx(() => [
                              createVNode(_component_v_icon, {
                                icon: showApiKey.value ? 'mdi-eye-off' : 'mdi-eye',
                                size: '18',
                              }),
                            ]),
                          },
                        ),
                      ]),
                    },
                  ),
                ]),
                createVNode('div', { class: 'cfg-test-row' }, [
                  createVNode(
                    _component_v_btn,
                    {
                      color: 'primary',
                      variant: 'tonal',
                      loading: testing.value,
                      disabled: testing.value,
                      'prepend-icon': 'mdi-lan-connect',
                      onClick: testConnection,
                    },
                    {
                      default: withCtx(() => [createTextVNode('测试连接')]),
                    },
                  ),
                  createVNode(
                    'span',
                    { class: 'cfg-test-hint' },
                    '无需先保存即可验证当前表单的连通性与认证',
                  ),
                ]),
                testResult.value
                  ? (openBlock(),
                    createBlock(
                      _component_v_alert,
                      {
                        key: 0,
                        type: testResult.value.success ? 'success' : 'error',
                        variant: 'tonal',
                        density: 'compact',
                        class: 'cfg-inline-alert',
                      },
                      {
                        default: withCtx(() => [
                          createTextVNode(toDisplayString(testResult.value.message)),
                        ]),
                      },
                    ))
                  : createCommentVNode('v-if', true),
              ]),
            },
          ),

          createVNode(
            _component_v_card,
            { variant: 'outlined', class: 'cfg-card' },
            {
              default: withCtx(() => [
                createVNode('div', { class: 'cfg-section-title' }, '同步与网络'),
                createVNode('div', { class: 'cfg-grid-2' }, [
                  createVNode(_component_v_text_field, {
                    modelValue: form.cron,
                    'onUpdate:modelValue': ($event) => {
                      form.cron = $event;
                    },
                    label: '同步周期 (Cron)',
                    placeholder: '0 0 */12 * *',
                    hint: '5 位 Cron 表达式，默认每 12 小时同步一次',
                    'persistent-hint': true,
                    variant: 'outlined',
                    density: 'comfortable',
                  }),
                  createVNode('div', { class: 'cfg-switch-col' }, [
                    createVNode(_component_v_switch, {
                      modelValue: form.proxy,
                      'onUpdate:modelValue': ($event) => {
                        form.proxy = $event;
                      },
                      color: 'primary',
                      label: '使用系统代理',
                      hint: '访问 Prowlarr 服务时走系统代理配置',
                      'persistent-hint': true,
                      density: 'compact',
                    }),
                    createVNode(_component_v_switch, {
                      modelValue: form.onlyonce,
                      'onUpdate:modelValue': ($event) => {
                        form.onlyonce = $event;
                      },
                      color: 'primary',
                      label: '立即同步一次',
                      hint: '保存后由系统调度器执行一次全量索引器同步',
                      'persistent-hint': true,
                      density: 'compact',
                    }),
                  ]),
                ]),
              ]),
            },
          ),

          createVNode('div', { class: 'cfg-linkage-strip' }, [
            createVNode('div', { class: 'cfg-linkage-pill' }, [
              createVNode(_component_v_icon, { icon: 'mdi-shield-lock-outline', size: '16' }),
              createVNode('span', null, '仅私有/半私有 · 中文自动回退英文/IMDb'),
            ]),
            createVNode('div', { class: 'cfg-linkage-pill' }, [
              createVNode(_component_v_icon, { icon: 'mdi-music-note-outline', size: '16' }),
              createVNode(
                'span',
                null,
                `音乐分类 3000：随系统开启/关闭（当前${statusInfo.value.music_enable ? '已开启' : '已关闭'}）`,
              ),
            ]),
          ]),

          createVNode('div', { class: 'cfg-guide-box' }, [
            createVNode(
              'button',
              {
                type: 'button',
                class: 'cfg-guide-toggle',
                onClick: () => {
                  guideOpen.value = !guideOpen.value;
                },
              },
              [
                createVNode('span', null, '快速配置指引'),
                createVNode(_component_v_icon, {
                  icon: guideOpen.value ? 'mdi-chevron-up' : 'mdi-chevron-down',
                  size: '18',
                }),
              ],
            ),
            withDirectives(
              createVNode(
                'div',
                { class: 'cfg-guide-body' },
                [
                  createVNode(
                    'div',
                    { class: 'cfg-guide-step' },
                    '1. 填写 Prowlarr 地址与 API Key，点击「测试连接」确认连通。',
                  ),
                  createVNode(
                    'div',
                    { class: 'cfg-guide-step' },
                    '2. 打开「启用插件」并保存，系统将同步私有与半私有索引器。',
                  ),
                  createVNode(
                    'div',
                    { class: 'cfg-guide-step' },
                    '3. 在「详情工作台」点击「一键同步到站点管理」接入虚拟站点。',
                  ),
                  createVNode(
                    'div',
                    { class: 'cfg-guide-step' },
                    '4. 如需 RSS 订阅模式，可在工作台矩阵中按需安全复制 RSS 链接。',
                  ),
                ],
                null,
              ),
              [[vShow, guideOpen.value]],
            ),
          ]),

          saveError.value
            ? (openBlock(),
              createBlock(
                _component_v_alert,
                {
                  key: 1,
                  type: 'error',
                  variant: 'tonal',
                  density: 'compact',
                  class: 'cfg-inline-alert',
                },
                {
                  default: withCtx(() => [createTextVNode(toDisplayString(saveError.value))]),
                },
              ))
            : createCommentVNode('v-if', true),

          createVNode('div', { class: 'cfg-footer' }, [
            createVNode(
              _component_v_btn,
              {
                variant: 'text',
                disabled: saving.value,
                onClick: cancelConfig,
              },
              {
                default: withCtx(() => [createTextVNode('取消')]),
              },
            ),
            createVNode(
              _component_v_btn,
              {
                color: 'primary',
                variant: 'flat',
                loading: saving.value,
                disabled: saving.value,
                onClick: saveConfig,
              },
              {
                default: withCtx(() => [createTextVNode('保存')]),
              },
            ),
          ]),
        ])
      );
    };
  },
});

export { _sfc_main as default };
