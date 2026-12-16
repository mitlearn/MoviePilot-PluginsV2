import { importShared } from './__federation_fn_import.js';

const {
  Fragment,
  computed,
  createBlock,
  createCommentVNode,
  createElementBlock,
  createTextVNode,
  createVNode,
  defineComponent,
  onMounted,
  openBlock,
  ref,
  renderList,
  resolveComponent,
  toDisplayString,
  vShow,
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

const _sfc_main = defineComponent({
  name: 'ProwlarrIndexerPage',
  props: {
    api: {
      type: Object,
      required: true,
    },
    pluginId: {
      type: String,
      default: 'ProwlarrIndexer',
    },
  },
  setup(props) {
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
      { title: '半私有 (SemiPrivate)', value: 'semiprivate' },
    ];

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
        items.push({ title: `${idx.name} (ID:${idx.indexer_id})`, value: idx.indexer_id });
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
        if (priv !== 'all' && (item.privacy || '').toLowerCase() !== priv) {
          return false;
        }
        if (cat !== 'all' && !(item.categories || []).includes(cat)) {
          return false;
        }
        return true;
      });
    });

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
        feedback.value = {
          type: 'success',
          text: `已复制 ${item.name} 的 RSS 订阅地址到剪贴板`,
        };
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

    return () => {
      const _component_v_chip = resolveComponent('v-chip');
      const _component_v_btn = resolveComponent('v-btn');
      const _component_v_alert = resolveComponent('v-alert');
      const _component_v_card = resolveComponent('v-card');
      const _component_v_tabs = resolveComponent('v-tabs');
      const _component_v_tab = resolveComponent('v-tab');
      const _component_v_text_field = resolveComponent('v-text-field');
      const _component_v_select = resolveComponent('v-select');
      const _component_v_progress_circular = resolveComponent('v-progress-circular');

      return (
        openBlock(),
        createElementBlock('div', { class: 'mp-prowlarr-page' }, [
          createVNode('div', { class: 'pg-header' }, [
            createVNode('div', { class: 'pg-title-block' }, [
              createVNode('div', { class: 'pg-title-row' }, [
                createVNode('span', { class: 'pg-title' }, 'Prowlarr 索引器 · 详情工作台'),
                createVNode(
                  _component_v_chip,
                  { size: 'small', variant: 'tonal', color: 'primary' },
                  { default: withCtx(() => [createTextVNode('v3.1.0')]) },
                ),
              ]),
              createVNode(
                'div',
                { class: 'pg-host-text' },
                `服务地址：${status.value.host || '尚未配置服务器地址'}`,
              ),
            ]),
            createVNode('div', { class: 'pg-actions' }, [
              createVNode(
                _component_v_btn,
                {
                  variant: 'tonal',
                  color: 'primary',
                  size: 'small',
                  'prepend-icon': 'mdi-sync',
                  loading: syncingIndexers.value,
                  disabled: syncingIndexers.value || syncingSites.value,
                  onClick: syncIndexers,
                },
                { default: withCtx(() => [createTextVNode('立即同步索引器')]) },
              ),
              createVNode(
                _component_v_btn,
                {
                  variant: 'flat',
                  color: 'primary',
                  size: 'small',
                  'prepend-icon': 'mdi-database-plus-outline',
                  loading: syncingSites.value,
                  disabled:
                    syncingSites.value ||
                    syncingIndexers.value ||
                    status.value.indexers.length === 0,
                  onClick: syncAllSites,
                },
                { default: withCtx(() => [createTextVNode('一键同步到站点管理')]) },
              ),
            ]),
          ]),

          feedback.value
            ? (openBlock(),
              createBlock(
                _component_v_alert,
                {
                  key: 0,
                  type: feedback.value.type,
                  variant: 'tonal',
                  density: 'compact',
                  closable: true,
                  class: 'pg-alert',
                  'onClick:close': () => {
                    feedback.value = null;
                  },
                },
                {
                  default: withCtx(() => [createTextVNode(toDisplayString(feedback.value.text))]),
                },
              ))
            : createCommentVNode('v-if', true),

          createVNode('div', { class: 'pg-kpi-grid' }, [
            createVNode(
              _component_v_card,
              { variant: 'tonal', class: 'pg-kpi-card' },
              {
                default: withCtx(() => [
                  createVNode('div', { class: 'pg-kpi-label' }, '服务状态'),
                  createVNode(
                    'div',
                    { class: 'pg-kpi-value' },
                    toDisplayString(serviceStatusLabel.value),
                  ),
                  createVNode(
                    'div',
                    { class: 'pg-kpi-sub' },
                    toDisplayString(serviceLatencyLabel.value),
                  ),
                ]),
              },
            ),
            createVNode(
              _component_v_card,
              { variant: 'tonal', class: 'pg-kpi-card' },
              {
                default: withCtx(() => [
                  createVNode('div', { class: 'pg-kpi-label' }, '站点管理'),
                  createVNode(
                    'div',
                    { class: 'pg-kpi-value' },
                    `${status.value.synced_sites}/${status.value.total_indexers}`,
                  ),
                  createVNode('div', { class: 'pg-kpi-sub' }, '已同步至系统站点'),
                ]),
              },
            ),
            createVNode(
              _component_v_card,
              { variant: 'tonal', class: 'pg-kpi-card' },
              {
                default: withCtx(() => [
                  createVNode('div', { class: 'pg-kpi-label' }, '分类覆盖'),
                  createVNode(
                    'div',
                    { class: 'pg-kpi-value' },
                    `电影 ${status.value.category_counts.movie} / 剧集 ${status.value.category_counts.tv} / 音乐 ${status.value.category_counts.music}`,
                  ),
                  createVNode(
                    'div',
                    { class: 'pg-kpi-sub' },
                    `音乐 3000 ${status.value.music_enable ? '已随系统开启' : '随系统关闭'}`,
                  ),
                ]),
              },
            ),
            createVNode(
              _component_v_card,
              { variant: 'tonal', class: 'pg-kpi-card' },
              {
                default: withCtx(() => [
                  createVNode('div', { class: 'pg-kpi-label' }, '上次同步'),
                  createVNode(
                    'div',
                    { class: 'pg-kpi-value pg-kpi-time' },
                    toDisplayString(status.value.last_update || '尚未同步'),
                  ),
                  createVNode(
                    'div',
                    { class: 'pg-kpi-sub' },
                    `周期：${status.value.cron || '0 0 */12 * *'}`,
                  ),
                ]),
              },
            ),
          ]),

          createVNode(
            _component_v_tabs,
            {
              modelValue: activeTab.value,
              'onUpdate:modelValue': ($event) => {
                activeTab.value = $event;
              },
              color: 'primary',
              class: 'pg-tabs',
            },
            {
              default: withCtx(() => [
                createVNode(
                  _component_v_tab,
                  { value: 'matrix' },
                  { default: withCtx(() => [createTextVNode('索引器矩阵')]) },
                ),
                createVNode(
                  _component_v_tab,
                  { value: 'sandbox' },
                  { default: withCtx(() => [createTextVNode('实时试搜沙盒')]) },
                ),
              ]),
            },
          ),

          withDirectives(
            createVNode('div', { class: 'pg-panel' }, [
              createVNode('div', { class: 'pg-filter-bar' }, [
                createVNode(_component_v_text_field, {
                  modelValue: searchFilter.value,
                  'onUpdate:modelValue': ($event) => {
                    searchFilter.value = $event;
                  },
                  placeholder: '筛选名称、虚拟域名或 ID...',
                  'prepend-inner-icon': 'mdi-magnify',
                  variant: 'outlined',
                  density: 'compact',
                  'hide-details': true,
                  clearable: true,
                  class: 'pg-filter-input',
                }),
                createVNode(_component_v_select, {
                  modelValue: privacyFilter.value,
                  'onUpdate:modelValue': ($event) => {
                    privacyFilter.value = $event;
                  },
                  items: privacyOptions,
                  'item-title': 'title',
                  'item-value': 'value',
                  label: '隐私级别',
                  variant: 'outlined',
                  density: 'compact',
                  'hide-details': true,
                  class: 'pg-filter-select',
                }),
                createVNode(_component_v_select, {
                  modelValue: categoryFilter.value,
                  'onUpdate:modelValue': ($event) => {
                    categoryFilter.value = $event;
                  },
                  items: categoryOptions.value,
                  'item-title': 'title',
                  'item-value': 'value',
                  label: '分类',
                  variant: 'outlined',
                  density: 'compact',
                  'hide-details': true,
                  class: 'pg-filter-select',
                }),
              ]),

              createVNode(
                _component_v_card,
                { variant: 'outlined', class: 'pg-table-card' },
                {
                  default: withCtx(() => [
                    loadingStatus.value
                      ? (openBlock(),
                        createElementBlock('div', { key: 0, class: 'pg-empty' }, [
                          createVNode(_component_v_progress_circular, {
                            indeterminate: true,
                            size: '24',
                            color: 'primary',
                          }),
                          createVNode('span', null, '正在加载索引器矩阵...'),
                        ]))
                      : filteredIndexers.value.length === 0
                        ? (openBlock(),
                          createElementBlock('div', { key: 1, class: 'pg-empty' }, [
                            createVNode('span', null, '暂无匹配的索引器记录'),
                          ]))
                        : (openBlock(),
                          createElementBlock('div', { key: 2, class: 'pg-table-wrap' }, [
                            createVNode('table', { class: 'pg-table' }, [
                              createVNode('thead', null, [
                                createVNode('tr', null, [
                                  createVNode('th', null, '索引器名称'),
                                  createVNode('th', null, '隐私'),
                                  createVNode('th', null, '虚拟域名'),
                                  createVNode('th', null, '分类覆盖'),
                                  createVNode('th', null, '站点管理'),
                                  createVNode('th', null, '操作'),
                                ]),
                              ]),
                              createVNode('tbody', null, [
                                (openBlock(true),
                                createElementBlock(
                                  Fragment,
                                  null,
                                  renderList(filteredIndexers.value, (item) => (
                                    openBlock(),
                                    createElementBlock('tr', { key: item.indexer_id }, [
                                      createVNode(
                                        'td',
                                        { class: 'pg-cell-name' },
                                        toDisplayString(item.name),
                                      ),
                                      createVNode('td', null, [
                                        createVNode(
                                          _component_v_chip,
                                          {
                                            size: 'x-small',
                                            variant: 'tonal',
                                            color:
                                              (item.privacy || '').toLowerCase() === 'private'
                                                ? 'indigo'
                                                : 'teal',
                                          },
                                          {
                                            default: withCtx(() => [
                                              createTextVNode(
                                                (item.privacy || '').toLowerCase() === 'private'
                                                  ? '私有'
                                                  : '半私有',
                                              ),
                                            ]),
                                          },
                                        ),
                                      ]),
                                      createVNode(
                                        'td',
                                        { class: 'pg-cell-domain' },
                                        toDisplayString(item.domain),
                                      ),
                                      createVNode('td', null, [
                                        createVNode('div', { class: 'pg-cat-chips' }, [
                                          (openBlock(true),
                                          createElementBlock(
                                            Fragment,
                                            null,
                                            renderList(item.categories || [], (cat) => (
                                              openBlock(),
                                              createBlock(
                                                _component_v_chip,
                                                {
                                                  key: cat,
                                                  size: 'x-small',
                                                  variant: 'outlined',
                                                },
                                                {
                                                  default: withCtx(() => [
                                                    createTextVNode(
                                                      toDisplayString(categoryLabel(cat)),
                                                    ),
                                                  ]),
                                                },
                                              )
                                            )),
                                            128,
                                          )),
                                        ]),
                                      ]),
                                      createVNode('td', null, [
                                        createVNode(
                                          _component_v_chip,
                                          {
                                            size: 'x-small',
                                            variant: 'tonal',
                                            color: item.synced ? 'success' : 'warning',
                                          },
                                          {
                                            default: withCtx(() => [
                                              createTextVNode(item.synced ? '已同步' : '未添加'),
                                            ]),
                                          },
                                        ),
                                      ]),
                                      createVNode('td', null, [
                                        createVNode('div', { class: 'pg-row-actions' }, [
                                          createVNode(
                                            _component_v_btn,
                                            {
                                              size: 'x-small',
                                              variant: 'tonal',
                                              color: 'primary',
                                              disabled:
                                                item.synced || rowBusyId.value === item.indexer_id,
                                              loading: rowBusyId.value === item.indexer_id,
                                              onClick: () => addSingleSite(item),
                                            },
                                            {
                                              default: withCtx(() => [
                                                createTextVNode(
                                                  item.synced ? '已接入' : '添加到站点',
                                                ),
                                              ]),
                                            },
                                          ),
                                          createVNode(
                                            _component_v_btn,
                                            {
                                              size: 'x-small',
                                              variant: 'outlined',
                                              disabled: copyBusyId.value === item.indexer_id,
                                              loading: copyBusyId.value === item.indexer_id,
                                              onClick: () => copyRssUrl(item),
                                            },
                                            {
                                              default: withCtx(() => [createTextVNode('复制 RSS')]),
                                            },
                                          ),
                                        ]),
                                      ]),
                                    ])
                                  )),
                                  128,
                                )),
                              ]),
                            ]),
                          ])),
                  ]),
                },
              ),
            ]),
            [[vShow, activeTab.value === 'matrix']],
          ),

          withDirectives(
            createVNode('div', { class: 'pg-panel' }, [
              createVNode('div', { class: 'pg-sandbox-bar' }, [
                createVNode(_component_v_text_field, {
                  modelValue: trialKeyword.value,
                  'onUpdate:modelValue': ($event) => {
                    trialKeyword.value = $event;
                  },
                  placeholder: '输入英文关键词或 IMDb ID (如 The Matrix / tt0133093)',
                  variant: 'outlined',
                  density: 'compact',
                  'hide-details': true,
                  class: 'pg-sandbox-kw',
                  onKeyup: ($event) => {
                    if ($event.key === 'Enter') runTrialSearch();
                  },
                }),
                createVNode(_component_v_select, {
                  modelValue: trialMtype.value,
                  'onUpdate:modelValue': ($event) => {
                    trialMtype.value = $event;
                  },
                  items: trialMtypeOptions.value,
                  'item-title': 'title',
                  'item-value': 'value',
                  label: '媒体类型',
                  variant: 'outlined',
                  density: 'compact',
                  'hide-details': true,
                  class: 'pg-sandbox-select',
                }),
                createVNode(_component_v_select, {
                  modelValue: trialIndexerId.value,
                  'onUpdate:modelValue': ($event) => {
                    trialIndexerId.value = $event;
                  },
                  items: indexerDropdownOptions.value,
                  'item-title': 'title',
                  'item-value': 'value',
                  label: '目标索引器',
                  variant: 'outlined',
                  density: 'compact',
                  'hide-details': true,
                  class: 'pg-sandbox-select',
                }),
                createVNode(
                  _component_v_btn,
                  {
                    color: 'primary',
                    variant: 'flat',
                    'prepend-icon': 'mdi-magnify',
                    loading: searching.value,
                    disabled: searching.value || !(trialKeyword.value || '').trim(),
                    onClick: runTrialSearch,
                  },
                  { default: withCtx(() => [createTextVNode('实时试搜')]) },
                ),
              ]),

              trialError.value
                ? (openBlock(),
                  createBlock(
                    _component_v_alert,
                    {
                      key: 1,
                      type: 'warning',
                      variant: 'tonal',
                      density: 'compact',
                      class: 'pg-alert',
                    },
                    {
                      default: withCtx(() => [createTextVNode(toDisplayString(trialError.value))]),
                    },
                  ))
                : createCommentVNode('v-if', true),

              searching.value
                ? (openBlock(),
                  createElementBlock('div', { key: 2, class: 'pg-empty' }, [
                    createVNode(_component_v_progress_circular, {
                      indeterminate: true,
                      size: '24',
                      color: 'primary',
                    }),
                    createVNode('span', null, '正在向 Prowlarr 发起试搜...'),
                  ]))
                : trialSearched.value && trialResults.value.length === 0 && !trialError.value
                  ? (openBlock(),
                    createElementBlock('div', { key: 3, class: 'pg-empty' }, [
                      createVNode('span', null, '未检索到匹配的种子结果'),
                    ]))
                  : (openBlock(),
                    createElementBlock('div', { key: 4, class: 'pg-results-list' }, [
                      (openBlock(true),
                      createElementBlock(
                        Fragment,
                        null,
                        renderList(trialResults.value, (hit, idx) => (
                          openBlock(),
                          createBlock(
                            _component_v_card,
                            {
                              key: `${hit.enclosure || hit.title}-${idx}`,
                              variant: 'outlined',
                              class: 'pg-result-card',
                            },
                            {
                              default: withCtx(() => [
                                createVNode('div', { class: 'pg-result-top' }, [
                                  isHttpUrl(hit.page_url)
                                    ? (openBlock(),
                                      createElementBlock(
                                        'a',
                                        {
                                          key: 0,
                                          href: hit.page_url,
                                          target: '_blank',
                                          rel: 'noopener noreferrer',
                                          class: 'pg-result-title',
                                        },
                                        toDisplayString(hit.title),
                                        8,
                                        ['href'],
                                      ))
                                    : (openBlock(),
                                      createElementBlock(
                                        'span',
                                        { key: 1, class: 'pg-result-title' },
                                        toDisplayString(hit.title),
                                      )),
                                  createVNode('div', { class: 'pg-result-tags' }, [
                                    hit.downloadvolumefactor === 0
                                      ? (openBlock(),
                                        createBlock(
                                          _component_v_chip,
                                          {
                                            key: 'free',
                                            size: 'x-small',
                                            color: 'success',
                                            variant: 'tonal',
                                          },
                                          { default: withCtx(() => [createTextVNode('免费')]) },
                                        ))
                                      : hit.downloadvolumefactor === 0.5
                                        ? (openBlock(),
                                          createBlock(
                                            _component_v_chip,
                                            {
                                              key: 'half',
                                              size: 'x-small',
                                              color: 'info',
                                              variant: 'tonal',
                                            },
                                            { default: withCtx(() => [createTextVNode('50%')]) },
                                          ))
                                        : createCommentVNode('v-if', true),
                                    hit.uploadvolumefactor === 2
                                      ? (openBlock(),
                                        createBlock(
                                          _component_v_chip,
                                          {
                                            key: '2x',
                                            size: 'x-small',
                                            color: 'warning',
                                            variant: 'tonal',
                                          },
                                          { default: withCtx(() => [createTextVNode('2xUp')]) },
                                        ))
                                      : createCommentVNode('v-if', true),
                                    hit.category
                                      ? (openBlock(),
                                        createBlock(
                                          _component_v_chip,
                                          { key: 'cat', size: 'x-small', variant: 'outlined' },
                                          {
                                            default: withCtx(() => [
                                              createTextVNode(
                                                toDisplayString(categoryLabel(hit.category)),
                                              ),
                                            ]),
                                          },
                                        ))
                                      : createCommentVNode('v-if', true),
                                  ]),
                                ]),
                                createVNode('div', { class: 'pg-result-meta' }, [
                                  createVNode('span', null, `大小：${formatSize(hit.size)}`),
                                  createVNode('span', null, `做种：${hit.seeders}`),
                                  createVNode('span', null, `下载：${hit.peers}`),
                                  hit.grabs > 0
                                    ? (openBlock(),
                                      createElementBlock(
                                        'span',
                                        { key: 'grabs' },
                                        `完成：${hit.grabs}`,
                                      ))
                                    : createCommentVNode('v-if', true),
                                  createVNode('span', null, `站点：${hit.site_name || '-'}`),
                                  hit.pubdate
                                    ? (openBlock(),
                                      createElementBlock(
                                        'span',
                                        { key: 'pub' },
                                        `发布：${hit.pubdate}`,
                                      ))
                                    : createCommentVNode('v-if', true),
                                ]),
                              ]),
                            },
                          )
                        )),
                        128,
                      )),
                    ])),
            ]),
            [[vShow, activeTab.value === 'sandbox']],
          ),
        ])
      );
    };
  },
});

export { _sfc_main as default };
