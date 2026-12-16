import { importShared } from './__federation_fn_import.js';

const {
  computed,
  defineComponent,
  h,
  onBeforeUnmount,
  onMounted,
  reactive,
  ref,
  resolveComponent,
} = await importShared('vue');

const syncTypeItems = [
  { title: '全部（电影 + 整剧 + 单季）', value: 'all' },
  { title: '仅电影', value: 'movie' },
  { title: '仅剧集（整剧 + 单季）', value: 'tv' },
  { title: '仅整剧', value: 'show' },
  { title: '仅单季', value: 'season' },
];

const cronPresets = [
  { label: '每天 08:00', value: '0 8 * * *' },
  { label: '每 6 小时', value: '0 */6 * * *' },
  { label: '每 30 分钟', value: '*/30 * * * *' },
];

const parseCustomLists = (raw) => {
  if (!raw) return [];
  if (Array.isArray(raw)) {
    return [...new Set(raw.map((s) => String(s || '').trim()).filter(Boolean))];
  }
  return [
    ...new Set(
      String(raw)
        .split(/[,\n\r]+/)
        .map((s) => s.trim())
        .filter(Boolean)
    ),
  ];
};

const unwrapResponse = (res) => {
  if (!res || typeof res !== 'object') {
    return { success: false, data: null, message: '服务无响应' };
  }
  if ('success' in res && ('data' in res || 'message' in res)) {
    return res;
  }
  if (res.data && typeof res.data === 'object' && 'success' in res.data) {
    return res.data;
  }
  return { success: true, data: res.data ?? res, message: '' };
};

const TraktSyncConfig = defineComponent({
  name: 'TraktSyncConfig',
  props: {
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
  },
  emits: ['save', 'close'],
  setup(props, { emit }) {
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
    });

    const customLists = ref(parseCustomLists(props.initialConfig?.custom_lists));
    const customListInput = ref('');
    const showSecret = ref(false);

    const statusInfo = ref({
      authenticated: false,
      auth_status: 'unconfigured',
      has_refresh_token: false,
      token_expires_at: null,
      token_remaining_seconds: null,
      username_verified: false,
    });

    const verifyingPublic = ref(false);
    const publicProfile = ref(null);
    const publicError = ref('');

    const requestingCode = ref(false);
    const disconnecting = ref(false);
    const deviceError = ref('');
    const copiedCode = ref(false);
    const deviceFlow = ref(null);

    const saving = ref(false);
    const saveError = ref('');

    let pollTimer = null;
    let countdownTimer = null;

    const stopDeviceTimers = () => {
      if (pollTimer) {
        clearTimeout(pollTimer);
        pollTimer = null;
      }
      if (countdownTimer) {
        clearInterval(countdownTimer);
        countdownTimer = null;
      }
    };

    const isPublicMode = computed(() => form.auth_mode === 'public');
    const isDeviceMode = computed(() => form.auth_mode === 'device');

    const formatRemaining = (seconds) => {
      if (seconds === null || seconds === undefined) return '';
      if (seconds <= 0) return '已过期';
      const hours = Math.floor(seconds / 3600);
      const mins = Math.floor((seconds % 3600) / 60);
      if (hours >= 24) {
        return `${Math.floor(hours / 24)} 天 ${hours % 24} 小时`;
      }
      return `${hours} 小时 ${mins} 分钟`;
    };

    const loadStatus = async () => {
      if (!props.api?.get) return;
      try {
        const raw = await props.api.get(`plugin/${props.pluginId}/status`);
        const res = unwrapResponse(raw);
        if (res.success && res.data) {
          statusInfo.value = res.data;
          if (!props.initialConfig || Object.keys(props.initialConfig).length === 0) {
            form.enabled = !!res.data.enabled;
            form.auth_mode = res.data.auth_mode || 'public';
            form.trakt_username = res.data.trakt_username || '';
            form.cron = res.data.cron || '0 8 * * *';
            form.sync_type = res.data.sync_type || 'all';
            form.add_and_enable = res.data.add_and_enable ?? true;
            form.notify = res.data.notify ?? true;
            form.use_proxy = res.data.use_proxy ?? false;
            form.enable_sidebar_nav = res.data.enable_sidebar_nav ?? false;
            if (Array.isArray(res.data.custom_lists)) {
              customLists.value = res.data.custom_lists;
            }
          }
        }
      } catch (_) {}
    };

    const addCustomList = () => {
      const val = customListInput.value.trim();
      if (!val) return;
      if (!customLists.value.includes(val)) {
        customLists.value.push(val);
      }
      customListInput.value = '';
    };

    const removeCustomList = (idx) => {
      customLists.value.splice(idx, 1);
    };

    const handleVerifyPublic = async () => {
      publicError.value = '';
      publicProfile.value = null;
      if (!form.client_id.trim() || !form.trakt_username.trim()) {
        publicError.value = '请先填写 Client ID 与 Trakt 用户名';
        return;
      }
      verifyingPublic.value = true;
      try {
        const raw = await props.api.post(`plugin/${props.pluginId}/verify_public`, {
          client_id: form.client_id.trim(),
          trakt_username: form.trakt_username.trim(),
          use_proxy: form.use_proxy,
        });
        const res = unwrapResponse(raw);
        if (!res.success) {
          publicError.value = res.message || '公开账号验证失败';
          return;
        }
        publicProfile.value = res.data;
        statusInfo.value.username_verified = true;
        statusInfo.value.auth_status = 'public_ready';
      } catch (err) {
        publicError.value = err?.message || '验证请求异常';
      } finally {
        verifyingPublic.value = false;
      }
    };

    const pollDeviceOnce = async () => {
      if (!deviceFlow.value || !deviceFlow.value.polling) return;
      try {
        const raw = await props.api.post(`plugin/${props.pluginId}/device/poll`, {
          device_code: deviceFlow.value.device_code,
          client_id: form.client_id.trim(),
          client_secret: form.client_secret.trim(),
          use_proxy: form.use_proxy,
        });
        const res = unwrapResponse(raw);
        if (!res.success) {
          deviceFlow.value.polling = false;
          deviceError.value = res.message || '轮询授权失败';
          stopDeviceTimers();
          return;
        }
        const status = res.data?.status;
        if (status === 'pending') {
          pollTimer = setTimeout(pollDeviceOnce, (deviceFlow.value.interval || 5) * 1000);
        } else if (status === 'slow_down') {
          deviceFlow.value.interval = Math.max((deviceFlow.value.interval || 5) + 5, res.data?.interval || 10);
          pollTimer = setTimeout(pollDeviceOnce, deviceFlow.value.interval * 1000);
        } else if (status === 'authorized') {
          stopDeviceTimers();
          deviceFlow.value.polling = false;
          deviceFlow.value.status = 'authorized';
          if (res.data?.username && !form.trakt_username) {
            form.trakt_username = res.data.username;
          }
          await loadStatus();
        } else {
          stopDeviceTimers();
          deviceFlow.value.polling = false;
          deviceFlow.value.status = status || 'expired';
          const msgMap = {
            expired: '设备授权码已过期，请重新生成',
            denied: '您已拒绝授权，请重新发起授权',
            already_used: '设备授权码已被使用，请重新生成',
          };
          deviceError.value = msgMap[status] || '授权未完成，请重试';
        }
      } catch (err) {
        stopDeviceTimers();
        if (deviceFlow.value) deviceFlow.value.polling = false;
        deviceError.value = err?.message || '轮询授权异常';
      }
    };

    const handleStartDeviceFlow = async () => {
      deviceError.value = '';
      copiedCode.value = false;
      stopDeviceTimers();
      if (!form.client_id.trim() || !form.client_secret.trim()) {
        deviceError.value = '使用 OAuth Device Flow 请先填写 Client ID 与 Client Secret';
        return;
      }
      requestingCode.value = true;
      try {
        const raw = await props.api.post(`plugin/${props.pluginId}/device/code`, {
          client_id: form.client_id.trim(),
          client_secret: form.client_secret.trim(),
          use_proxy: form.use_proxy,
        });
        const res = unwrapResponse(raw);
        if (!res.success || !res.data) {
          deviceError.value = res.message || '获取设备授权码失败';
          return;
        }
        const data = res.data;
        deviceFlow.value = {
          device_code: data.device_code,
          user_code: data.user_code,
          verification_url: data.verification_url || 'https://trakt.tv/activate',
          expires_in: data.expires_in || 600,
          interval: data.interval || 5,
          remainingSeconds: data.expires_in || 600,
          status: 'pending',
          polling: true,
        };
        countdownTimer = setInterval(() => {
          if (!deviceFlow.value) return;
          if (deviceFlow.value.remainingSeconds > 0) {
            deviceFlow.value.remainingSeconds -= 1;
          } else {
            stopDeviceTimers();
            deviceFlow.value.polling = false;
            deviceFlow.value.status = 'expired';
          }
        }, 1000);
        pollTimer = setTimeout(pollDeviceOnce, (data.interval || 5) * 1000);
      } catch (err) {
        deviceError.value = err?.message || '获取设备授权码异常';
      } finally {
        requestingCode.value = false;
      }
    };

    const handleCopyCode = async () => {
      const code = deviceFlow.value?.user_code;
      if (!code) return;
      try {
        await navigator.clipboard.writeText(code);
        copiedCode.value = true;
        setTimeout(() => {
          copiedCode.value = false;
        }, 2000);
      } catch (_) {
        copiedCode.value = false;
      }
    };

    const handleDisconnect = async () => {
      disconnecting.value = true;
      deviceError.value = '';
      stopDeviceTimers();
      try {
        const raw = await props.api.post(`plugin/${props.pluginId}/device/disconnect`, {});
        const res = unwrapResponse(raw);
        if (res.success) {
          deviceFlow.value = null;
          await loadStatus();
        } else {
          deviceError.value = res.message || '断开授权失败';
        }
      } catch (err) {
        deviceError.value = err?.message || '断开授权异常';
      } finally {
        disconnecting.value = false;
      }
    };

    const handleSave = async () => {
      saveError.value = '';
      if (customListInput.value.trim()) {
        addCustomList();
      }
      saving.value = true;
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
        };
        const raw = await props.api.put(`plugin/${props.pluginId}`, payload);
        const res = unwrapResponse(raw);
        if (res && res.success === false) {
          saveError.value = res.message || '保存配置失败';
          return;
        }
        emit('save');
      } catch (err) {
        saveError.value = err?.message || '保存配置异常';
      } finally {
        saving.value = false;
      }
    };

    onMounted(() => {
      loadStatus();
    });

    onBeforeUnmount(() => {
      stopDeviceTimers();
    });

    return () => {
      const VIcon = resolveComponent('v-icon');
      const VSwitch = resolveComponent('v-switch');
      const VCard = resolveComponent('v-card');
      const VCardText = resolveComponent('v-card-text');
      const VRow = resolveComponent('v-row');
      const VCol = resolveComponent('v-col');
      const VTextField = resolveComponent('v-text-field');
      const VSelect = resolveComponent('v-select');
      const VBtn = resolveComponent('v-btn');
      const VAlert = resolveComponent('v-alert');
      const VChip = resolveComponent('v-chip');
      const VProgressCircular = resolveComponent('v-progress-circular');

      const publicPanel = h(
        VCard,
        { variant: 'outlined', class: 'mp-trakt-cfg__auth-panel' },
        {
          default: () => [
            h(VCardText, null, {
              default: () => [
                h(
                  VRow,
                  { dense: true },
                  {
                    default: () => [
                      h(
                        VCol,
                        { cols: 12, md: 6 },
                        {
                          default: () => [
                            h(VTextField, {
                              modelValue: form.client_id,
                              'onUpdate:modelValue': (v) => {
                                form.client_id = v;
                              },
                              label: 'Trakt Client ID',
                              placeholder: '输入 Trakt 应用 Client ID',
                              variant: 'outlined',
                              density: 'compact',
                              hideDetails: 'auto',
                            }),
                          ],
                        }
                      ),
                      h(
                        VCol,
                        { cols: 12, md: 6 },
                        {
                          default: () => [
                            h(VTextField, {
                              modelValue: form.trakt_username,
                              'onUpdate:modelValue': (v) => {
                                form.trakt_username = v;
                              },
                              label: 'Trakt 用户名 (Slug / Username)',
                              placeholder: '例如：justin',
                              variant: 'outlined',
                              density: 'compact',
                              hideDetails: 'auto',
                            }),
                          ],
                        }
                      ),
                    ],
                  }
                ),
                h('div', { class: 'mp-trakt-cfg__auth-actions' }, [
                  h(
                    VBtn,
                    {
                      color: 'success',
                      variant: 'tonal',
                      size: 'small',
                      loading: verifyingPublic.value,
                      prependIcon: 'mdi-account-check-outline',
                      onClick: handleVerifyPublic,
                    },
                    { default: () => '验证公开账号' }
                  ),
                  statusInfo.value.username_verified && !publicError.value
                    ? h('span', { class: 'mp-trakt-cfg__status-ok' }, [
                        h(VIcon, { icon: 'mdi-check-circle', size: 16 }),
                        ` 已就绪 (@${publicProfile.value?.username || form.trakt_username})`,
                      ])
                    : null,
                ]),
                publicProfile.value
                  ? h(
                      VAlert,
                      { type: 'success', variant: 'tonal', density: 'compact', class: 'mp-trakt-cfg__alert' },
                      {
                        default: () =>
                          `公开账号验证成功：${publicProfile.value.name || publicProfile.value.username}` +
                          (publicProfile.value.watchlist_count !== null && publicProfile.value.watchlist_count !== undefined
                            ? ` · Watchlist 共 ${publicProfile.value.watchlist_count} 部电影条目可读`
                            : ''),
                      }
                    )
                  : null,
                publicError.value
                  ? h(
                      VAlert,
                      { type: 'error', variant: 'tonal', density: 'compact', class: 'mp-trakt-cfg__alert' },
                      { default: () => publicError.value }
                    )
                  : null,
              ],
            }),
          ],
        }
      );

      const devicePanel = h(
        VCard,
        { variant: 'outlined', class: 'mp-trakt-cfg__auth-panel' },
        {
          default: () => [
            h(VCardText, null, {
              default: () => [
                h(
                  VAlert,
                  {
                    type: 'warning',
                    variant: 'tonal',
                    density: 'compact',
                    class: 'mp-trakt-cfg__alert mp-trakt-cfg__alert--top',
                  },
                  {
                    default: () => [
                      'Trakt 免费账户限制最多 ',
                      h('strong', '1 个活跃 OAuth 应用'),
                      '，且 Access Token 约 24 小时自动续期；若 Watchlist 为公开状态，建议优先使用免配额的「公开账号模式」。',
                    ],
                  }
                ),
                h(
                  VRow,
                  { dense: true },
                  {
                    default: () => [
                      h(
                        VCol,
                        { cols: 12, md: 6 },
                        {
                          default: () => [
                            h(VTextField, {
                              modelValue: form.client_id,
                              'onUpdate:modelValue': (v) => {
                                form.client_id = v;
                              },
                              label: 'Trakt Client ID',
                              placeholder: '输入 Trakt 应用 Client ID',
                              variant: 'outlined',
                              density: 'compact',
                              hideDetails: 'auto',
                            }),
                          ],
                        }
                      ),
                      h(
                        VCol,
                        { cols: 12, md: 6 },
                        {
                          default: () => [
                            h(VTextField, {
                              modelValue: form.client_secret,
                              'onUpdate:modelValue': (v) => {
                                form.client_secret = v;
                              },
                              type: showSecret.value ? 'text' : 'password',
                              appendInnerIcon: showSecret.value ? 'mdi-eye-off' : 'mdi-eye',
                              'onClick:appendInner': () => {
                                showSecret.value = !showSecret.value;
                              },
                              label: 'Trakt Client Secret',
                              placeholder: '输入 Trakt 应用 Client Secret',
                              variant: 'outlined',
                              density: 'compact',
                              hideDetails: 'auto',
                            }),
                          ],
                        }
                      ),
                    ],
                  }
                ),
                h('div', { class: 'mp-trakt-cfg__auth-actions' }, [
                  h(
                    VBtn,
                    {
                      color: 'primary',
                      variant: 'tonal',
                      size: 'small',
                      loading: requestingCode.value,
                      prependIcon: 'mdi-qrcode',
                      onClick: handleStartDeviceFlow,
                    },
                    { default: () => (statusInfo.value.has_refresh_token ? '重新生成设备授权码' : '获取设备授权码') }
                  ),
                  statusInfo.value.has_refresh_token
                    ? h(
                        VBtn,
                        {
                          color: 'error',
                          variant: 'text',
                          size: 'small',
                          loading: disconnecting.value,
                          prependIcon: 'mdi-link-off',
                          onClick: handleDisconnect,
                        },
                        { default: () => '断开授权' }
                      )
                    : null,
                  statusInfo.value.has_refresh_token
                    ? h('span', { class: 'mp-trakt-cfg__status-ok' }, [
                        h(VIcon, { icon: 'mdi-shield-check', size: 16 }),
                        ' OAuth 已连接',
                        statusInfo.value.token_remaining_seconds !== null
                          ? `（当前令牌剩余 ${formatRemaining(statusInfo.value.token_remaining_seconds)}，将自动刷新）`
                          : '',
                      ])
                    : null,
                ]),
                deviceFlow.value
                  ? h('div', { class: 'mp-trakt-cfg__device-box' }, [
                      h('div', { class: 'mp-trakt-cfg__device-row' }, [
                        h('div', [
                          h('div', { class: 'mp-trakt-cfg__device-label' }, '请在 Trakt 激活页面输入以下 8 位授权码：'),
                          h('div', { class: 'mp-trakt-cfg__device-code' }, deviceFlow.value.user_code),
                        ]),
                        h('div', { class: 'mp-trakt-cfg__device-btns' }, [
                          h(
                            VBtn,
                            { size: 'small', variant: 'outlined', prependIcon: 'mdi-content-copy', onClick: handleCopyCode },
                            { default: () => (copiedCode.value ? '已复制' : '复制授权码') }
                          ),
                          h(
                            VBtn,
                            {
                              size: 'small',
                              color: 'primary',
                              variant: 'flat',
                              href: deviceFlow.value.verification_url,
                              target: '_blank',
                              rel: 'noopener noreferrer',
                              prependIcon: 'mdi-open-in-new',
                            },
                            { default: () => '打开 trakt.tv/activate' }
                          ),
                        ]),
                      ]),
                      h(
                        'div',
                        { class: 'mp-trakt-cfg__device-poll' },
                        deviceFlow.value.polling
                          ? [
                              h(VProgressCircular, { indeterminate: true, size: 16, width: 2, color: 'primary' }),
                              h('span', `正在等待您在浏览器中完成授权…（剩余 ${deviceFlow.value.remainingSeconds} 秒）`),
                            ]
                          : deviceFlow.value.status === 'authorized'
                            ? [
                                h(VIcon, { icon: 'mdi-check-circle', color: 'success', size: 18 }),
                                h('span', { class: 'mp-trakt-cfg__status-ok' }, 'OAuth 授权成功！令牌已自动保存。'),
                              ]
                            : []
                      ),
                    ])
                  : null,
                deviceError.value
                  ? h(
                      VAlert,
                      { type: 'error', variant: 'tonal', density: 'compact', class: 'mp-trakt-cfg__alert' },
                      { default: () => deviceError.value }
                    )
                  : null,
              ],
            }),
          ],
        }
      );

      return h('div', { class: 'mp-trakt-cfg' }, [
        h('div', { class: 'mp-trakt-cfg__header' }, [
          h('div', { class: 'mp-trakt-cfg__title-group' }, [
            h(VIcon, { icon: 'mdi-movie-check-outline', color: 'primary', size: 24 }),
            h('div', [
              h('div', { class: 'mp-trakt-cfg__title' }, 'Trakt想看 · 插件设置'),
              h('div', { class: 'mp-trakt-cfg__subtitle' }, '支持免 OAuth 公开账号模式与 Device Flow 私密授权模式'),
            ]),
          ]),
          h(VSwitch, {
            modelValue: form.enabled,
            'onUpdate:modelValue': (v) => {
              form.enabled = v;
            },
            color: 'primary',
            label: '启用插件',
            hideDetails: true,
            density: 'compact',
          }),
        ]),

        // Section 1
        h('div', { class: 'mp-trakt-cfg__section' }, [
          h('div', { class: 'mp-trakt-cfg__section-title' }, '1. Trakt 认证模式'),
          h('div', { class: 'mp-trakt-cfg__mode-grid' }, [
            h(
              'div',
              {
                class: ['mp-trakt-cfg__mode-card', isPublicMode.value ? 'mp-trakt-cfg__mode-card--active' : ''],
                onClick: () => {
                  form.auth_mode = 'public';
                },
              },
              [
                h('div', { class: 'mp-trakt-cfg__mode-card-head' }, [
                  h('div', { class: 'mp-trakt-cfg__mode-name' }, '公开账号模式 (免 OAuth)'),
                  h('span', { class: 'mp-trakt-cfg__pill mp-trakt-cfg__pill--green' }, '免费推荐'),
                ]),
                h(
                  'div',
                  { class: 'mp-trakt-cfg__mode-desc' },
                  '仅需 Client ID + Trakt 用户名，零 OAuth 应用配额占用，令牌永不过期，适合公开 Watchlist 与公开列表。'
                ),
              ]
            ),
            h(
              'div',
              {
                class: ['mp-trakt-cfg__mode-card', isDeviceMode.value ? 'mp-trakt-cfg__mode-card--active' : ''],
                onClick: () => {
                  form.auth_mode = 'device';
                },
              },
              [
                h('div', { class: 'mp-trakt-cfg__mode-card-head' }, [
                  h('div', { class: 'mp-trakt-cfg__mode-name' }, 'OAuth 授权模式 (Device Flow)'),
                  h('span', { class: 'mp-trakt-cfg__pill mp-trakt-cfg__pill--blue' }, '私密/VIP'),
                ]),
                h(
                  'div',
                  { class: 'mp-trakt-cfg__mode-desc' },
                  '支持私密账号与私人列表。内置 8 位设备码授权与 24h 令牌自动刷新，无需回调域名与 OOB。'
                ),
              ]
            ),
          ]),
          isPublicMode.value ? publicPanel : devicePanel,
        ]),

        // Section 2
        h('div', { class: 'mp-trakt-cfg__section' }, [
          h('div', { class: 'mp-trakt-cfg__section-title' }, '2. 同步策略与功能开关'),
          h(
            VCard,
            { variant: 'outlined', class: 'mp-trakt-cfg__auth-panel' },
            {
              default: () => [
                h(VCardText, null, {
                  default: () => [
                    h(
                      VRow,
                      { dense: true },
                      {
                        default: () => [
                          h(
                            VCol,
                            { cols: 12, md: 6 },
                            {
                              default: () => [
                                h(VTextField, {
                                  modelValue: form.cron,
                                  'onUpdate:modelValue': (v) => {
                                    form.cron = v;
                                  },
                                  label: '同步周期 (Cron)',
                                  placeholder: '0 8 * * *',
                                  variant: 'outlined',
                                  density: 'compact',
                                  hideDetails: 'auto',
                                }),
                                h(
                                  'div',
                                  { class: 'mp-trakt-cfg__cron-presets' },
                                  cronPresets.map((preset) =>
                                    h(
                                      VChip,
                                      {
                                        key: preset.value,
                                        size: 'x-small',
                                        variant: 'tonal',
                                        onClick: () => {
                                          form.cron = preset.value;
                                        },
                                      },
                                      { default: () => preset.label }
                                    )
                                  )
                                ),
                              ],
                            }
                          ),
                          h(
                            VCol,
                            { cols: 12, md: 6 },
                            {
                              default: () => [
                                h(VSelect, {
                                  modelValue: form.sync_type,
                                  'onUpdate:modelValue': (v) => {
                                    form.sync_type = v;
                                  },
                                  items: syncTypeItems,
                                  itemTitle: 'title',
                                  itemValue: 'value',
                                  label: 'Watchlist 同步类型',
                                  variant: 'outlined',
                                  density: 'compact',
                                  hideDetails: 'auto',
                                }),
                              ],
                            }
                          ),
                        ],
                      }
                    ),
                    h('div', { class: 'mp-trakt-cfg__lists-editor' }, [
                      h(
                        'div',
                        { class: 'mp-trakt-cfg__lists-label' },
                        '自定义列表（支持 username/list_id 或完整 URL，支持电影/整剧/单季全同步）'
                      ),
                      h('div', { class: 'mp-trakt-cfg__lists-input-row' }, [
                        h(VTextField, {
                          modelValue: customListInput.value,
                          'onUpdate:modelValue': (v) => {
                            customListInput.value = v;
                          },
                          placeholder: '例如：justin/imdb-top-rated 或 https://trakt.tv/users/justin/lists/imdb-top-rated',
                          variant: 'outlined',
                          density: 'compact',
                          hideDetails: true,
                          onKeyup: (e) => {
                            if (e.key === 'Enter') addCustomList();
                          },
                        }),
                        h(
                          VBtn,
                          { color: 'primary', variant: 'tonal', onClick: addCustomList },
                          { default: () => '添加' }
                        ),
                      ]),
                      customLists.value.length
                        ? h(
                            'div',
                            { class: 'mp-trakt-cfg__chips' },
                            customLists.value.map((item, idx) =>
                              h(
                                VChip,
                                {
                                  key: item,
                                  closable: true,
                                  size: 'small',
                                  color: 'primary',
                                  variant: 'tonal',
                                  'onClick:close': () => removeCustomList(idx),
                                },
                                { default: () => item }
                              )
                            )
                          )
                        : null,
                    ]),
                    h(
                      VRow,
                      { dense: true, class: 'mp-trakt-cfg__switches' },
                      {
                        default: () => [
                          h(
                            VCol,
                            { cols: 12, sm: 6 },
                            {
                              default: () => [
                                h(VSwitch, {
                                  modelValue: form.add_and_enable,
                                  'onUpdate:modelValue': (v) => {
                                    form.add_and_enable = v;
                                  },
                                  color: 'primary',
                                  label: '新增订阅默认激活（关闭则添加为暂停状态 S）',
                                  hideDetails: true,
                                  density: 'compact',
                                }),
                              ],
                            }
                          ),
                          h(
                            VCol,
                            { cols: 12, sm: 6 },
                            {
                              default: () => [
                                h(VSwitch, {
                                  modelValue: form.notify,
                                  'onUpdate:modelValue': (v) => {
                                    form.notify = v;
                                  },
                                  color: 'primary',
                                  label: '同步完成发送通知',
                                  hideDetails: true,
                                  density: 'compact',
                                }),
                              ],
                            }
                          ),
                          h(
                            VCol,
                            { cols: 12, sm: 6 },
                            {
                              default: () => [
                                h(VSwitch, {
                                  modelValue: form.use_proxy,
                                  'onUpdate:modelValue': (v) => {
                                    form.use_proxy = v;
                                  },
                                  color: 'primary',
                                  label: '使用系统代理访问 Trakt API',
                                  hideDetails: true,
                                  density: 'compact',
                                }),
                              ],
                            }
                          ),
                          h(
                            VCol,
                            { cols: 12, sm: 6 },
                            {
                              default: () => [
                                h(VSwitch, {
                                  modelValue: form.enable_sidebar_nav,
                                  'onUpdate:modelValue': (v) => {
                                    form.enable_sidebar_nav = v;
                                  },
                                  color: 'primary',
                                  label: '显示到左侧导航栏（默认关闭）',
                                  hideDetails: true,
                                  density: 'compact',
                                }),
                              ],
                            }
                          ),
                        ],
                      }
                    ),
                  ],
                }),
              ],
            }
          ),
        ]),

        saveError.value
          ? h(
              VAlert,
              { type: 'error', variant: 'tonal', density: 'compact', class: 'mp-trakt-cfg__alert' },
              { default: () => saveError.value }
            )
          : null,

        h('div', { class: 'mp-trakt-cfg__footer' }, [
          h(VBtn, { variant: 'text', onClick: () => emit('close') }, { default: () => '取消' }),
          h(
            VBtn,
            {
              color: 'primary',
              variant: 'flat',
              loading: saving.value,
              prependIcon: 'mdi-content-save',
              onClick: handleSave,
            },
            { default: () => '保存配置' }
          ),
        ]),
      ]);
    };
  },
});

export { TraktSyncConfig as default };
