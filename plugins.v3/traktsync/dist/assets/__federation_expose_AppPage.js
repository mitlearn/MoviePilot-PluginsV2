import { importShared } from './__federation_fn_import.js';

const {
  computed,
  defineComponent,
  h,
  onMounted,
  ref,
  resolveComponent,
  watch,
} = await importShared('vue');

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

const typeOptions = [
  { title: '全部类型', value: 'all' },
  { title: '电影', value: 'movie' },
  { title: '整剧', value: 'show' },
  { title: '单季', value: 'season' },
];

const actionOptions = [
  { title: '全部状态', value: 'all' },
  { title: '已订阅 (激活)', value: 'subscribe' },
  { title: '已添加 (暂停)', value: 'add' },
  { title: '媒体库已存在', value: 'exist' },
];

const actionMeta = (action) => {
  if (action === 'subscribe') return { label: '已订阅', color: 'primary' };
  if (action === 'add') return { label: '已添加 (暂停)', color: 'warning' };
  if (action === 'exist') return { label: '媒体库已存在', color: 'success' };
  return { label: action || '未知', color: 'default' };
};

const TraktSyncAppPage = defineComponent({
  name: 'TraktSyncAppPage',
  props: {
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
  },
  setup(props) {
    const loading = ref(false);
    const syncingScope = ref('');
    const bannerMessage = ref('');
    const bannerType = ref('info');

    const status = ref({
      auth_mode: 'public',
      authenticated: false,
      auth_status: 'unconfigured',
      trakt_username: '',
      last_sync_time: '',
      stats: { total: 0, movies: 0, shows: 0, seasons: 0, watchlist: 0, custom_lists: 0 },
    });

    const items = ref([]);
    const sources = ref([]);
    const total = ref(0);
    const totalPages = ref(1);
    const page = ref(1);
    const pageSize = ref(20);

    const keyword = ref('');
    const sourceFilter = ref('all');
    const typeFilter = ref('all');
    const actionFilter = ref('all');
    const viewMode = ref('grid');

    const deleteDialog = ref(false);
    const deleteTarget = ref(null);
    const deleteSubscribe = ref(false);
    const deleting = ref(false);

    const sourceOptions = computed(() => {
      const opts = [
        { title: '全部来源', value: 'all' },
        { title: 'Watchlist', value: 'watchlist' },
        { title: '全部自定义列表', value: 'custom' },
      ];
      for (const s of sources.value) {
        opts.push({ title: s, value: s });
      }
      return opts;
    });

    const authLabel = computed(() => {
      if (!status.value.authenticated) return '未完成配置';
      if (status.value.auth_mode === 'public') {
        return `公开模式 · @${status.value.trakt_username}`;
      }
      return 'OAuth Device 已授权';
    });

    const fetchStatus = async () => {
      if (!props.api?.get) return;
      try {
        const raw = await props.api.get(`plugin/${props.pluginId}/status`);
        const res = unwrapResponse(raw);
        if (res.success && res.data) {
          status.value = res.data;
        }
      } catch (_) {}
    };

    const fetchHistory = async () => {
      if (!props.api?.get) return;
      loading.value = true;
      try {
        const params = {
          page: page.value,
          page_size: pageSize.value,
        };
        if (keyword.value.trim()) params.keyword = keyword.value.trim();
        if (sourceFilter.value !== 'all') params.source = sourceFilter.value;
        if (typeFilter.value !== 'all') params.media_type = typeFilter.value;
        if (actionFilter.value !== 'all') params.action = actionFilter.value;

        const raw = await props.api.get(`plugin/${props.pluginId}/history`, { params });
        const res = unwrapResponse(raw);
        if (res.success && res.data) {
          items.value = res.data.items || [];
          total.value = res.data.total || 0;
          totalPages.value = res.data.total_pages || 1;
          sources.value = res.data.sources || [];
          if (res.data.stats) {
            status.value.stats = res.data.stats;
          }
        }
      } catch (err) {
        bannerType.value = 'error';
        bannerMessage.value = err?.message || '加载同步历史失败';
      } finally {
        loading.value = false;
      }
    };

    const refreshAll = async () => {
      await Promise.all([fetchStatus(), fetchHistory()]);
    };

    const handleSync = async (scope) => {
      if (!props.api?.post || syncingScope.value) return;
      syncingScope.value = scope;
      bannerMessage.value = '';
      try {
        const raw = await props.api.post(`plugin/${props.pluginId}/sync`, { scope });
        const res = unwrapResponse(raw);
        if (res.success && res.data) {
          const d = res.data;
          bannerType.value = d.errors > 0 ? 'warning' : 'success';
          bannerMessage.value =
            `${scope === 'watchlist' ? 'Watchlist' : '自定义列表'}同步完成：` +
            `新增电影 ${d.movies_added} 部，新增剧集 ${d.shows_added} 部，` +
            `已存在 ${d.movies_exists + d.shows_exists} 部` +
            (d.errors ? `，错误 ${d.errors} 个` : '');
          await refreshAll();
        } else {
          bannerType.value = 'error';
          bannerMessage.value = res.message || '触发同步失败';
        }
      } catch (err) {
        bannerType.value = 'error';
        bannerMessage.value = err?.message || '触发同步异常';
      } finally {
        syncingScope.value = '';
      }
    };

    const openDeleteDialog = (item) => {
      deleteTarget.value = item;
      deleteSubscribe.value = false;
      deleteDialog.value = true;
    };

    const confirmDelete = async () => {
      if (!deleteTarget.value || !props.api?.post) return;
      deleting.value = true;
      try {
        const target = deleteTarget.value;
        const raw = await props.api.post(`plugin/${props.pluginId}/history/delete`, {
          media_source: target.media_source || 'tmdb',
          media_id: String(target.media_id || target.tmdbid || ''),
          season: target.season ?? null,
          delete_subscribe: deleteSubscribe.value,
        });
        const res = unwrapResponse(raw);
        if (res.success) {
          bannerType.value = 'success';
          bannerMessage.value = res.message || '删除成功';
          deleteDialog.value = false;
          await refreshAll();
        } else {
          bannerType.value = 'error';
          bannerMessage.value = res.message || '删除失败';
        }
      } catch (err) {
        bannerType.value = 'error';
        bannerMessage.value = err?.message || '删除异常';
      } finally {
        deleting.value = false;
      }
    };

    watch([sourceFilter, typeFilter, actionFilter], () => {
      page.value = 1;
      fetchHistory();
    });

    watch(page, () => {
      fetchHistory();
    });

    onMounted(() => {
      refreshAll();
    });

    return () => {
      const VIcon = resolveComponent('v-icon');
      const VBtn = resolveComponent('v-btn');
      const VBtnToggle = resolveComponent('v-btn-toggle');
      const VAlert = resolveComponent('v-alert');
      const VCard = resolveComponent('v-card');
      const VCardTitle = resolveComponent('v-card-title');
      const VCardText = resolveComponent('v-card-text');
      const VCardActions = resolveComponent('v-card-actions');
      const VTextField = resolveComponent('v-text-field');
      const VSelect = resolveComponent('v-select');
      const VChip = resolveComponent('v-chip');
      const VPagination = resolveComponent('v-pagination');
      const VDialog = resolveComponent('v-dialog');
      const VSpacer = resolveComponent('v-spacer');

      const renderKpiCard = (icon, color, label, val, small) =>
        h(
          VCard,
          { variant: 'tonal', class: 'mp-trakt-page__kpi-card' },
          {
            default: () => [
              h(
                VCardText,
                { class: 'mp-trakt-page__kpi-inner' },
                {
                  default: () => [
                    h(VIcon, { icon, size: 28, color }),
                    h('div', [
                      h('div', { class: 'mp-trakt-page__kpi-label' }, label),
                      h(
                        'div',
                        { class: ['mp-trakt-page__kpi-val', small ? 'mp-trakt-page__kpi-val--sm' : ''] },
                        String(val)
                      ),
                    ]),
                  ],
                }
              ),
            ],
          }
        );

      const renderPosterGrid = () =>
        h(
          'div',
          { class: 'mp-trakt-page__poster-grid' },
          items.value.map((item) =>
            h(
              VCard,
              {
                key: `${item.media_source}-${item.media_id}-${item.season ?? 'all'}`,
                variant: 'outlined',
                class: 'mp-trakt-page__poster-card',
              },
              {
                default: () => [
                  h('div', { class: 'mp-trakt-page__poster-row' }, [
                    h('div', { class: 'mp-trakt-page__poster-thumb' }, [
                      item.poster
                        ? h('img', { src: item.poster, alt: item.title, loading: 'lazy' })
                        : h('div', { class: 'mp-trakt-page__poster-placeholder' }, [
                            h(VIcon, { icon: 'mdi-movie-open-outline', size: 28 }),
                          ]),
                    ]),
                    h('div', { class: 'mp-trakt-page__poster-body' }, [
                      h('div', { class: 'mp-trakt-page__card-head' }, [
                        item.tmdb_url
                          ? h(
                              'a',
                              {
                                href: item.tmdb_url,
                                target: '_blank',
                                rel: 'noopener noreferrer',
                                class: 'mp-trakt-page__item-link',
                              },
                              item.title
                            )
                          : h('span', { class: 'mp-trakt-page__item-title' }, item.title),
                        h(VBtn, {
                          icon: 'mdi-delete-outline',
                          size: 'x-small',
                          variant: 'text',
                          color: 'error',
                          onClick: () => openDeleteDialog(item),
                        }),
                      ]),
                      h('div', { class: 'mp-trakt-page__badges' }, [
                        h(
                          VChip,
                          { size: 'x-small', color: actionMeta(item.action).color, variant: 'tonal' },
                          { default: () => actionMeta(item.action).label }
                        ),
                        item.season !== null && item.season !== undefined
                          ? h(
                              VChip,
                              { size: 'x-small', color: 'info', variant: 'tonal' },
                              { default: () => `S${item.season} · 单季` }
                            )
                          : h(
                              VChip,
                              { size: 'x-small', variant: 'tonal' },
                              { default: () => (item.type === '电影' ? '电影' : '整剧') }
                            ),
                        h(
                          VChip,
                          { size: 'x-small', variant: 'outlined' },
                          { default: () => (item.source === 'watchlist' ? 'Watchlist' : item.source) }
                        ),
                      ]),
                      h('div', { class: 'mp-trakt-page__meta' }, [
                        h('span', `${(item.media_source || 'tmdb').toUpperCase()}: ${item.media_id}`),
                        h('span', item.time || ''),
                      ]),
                    ]),
                  ]),
                ],
              }
            )
          )
        );

      const renderTable = () =>
        h(
          VCard,
          { variant: 'outlined', class: 'mp-trakt-page__table-wrap' },
          {
            default: () => [
              h('table', { class: 'mp-trakt-page__table' }, [
                h('thead', [
                  h('tr', [
                    h('th', '片名'),
                    h('th', '类型 / 季别'),
                    h('th', '来源'),
                    h('th', '状态'),
                    h('th', '媒体 ID'),
                    h('th', '同步时间'),
                    h('th', '操作'),
                  ]),
                ]),
                h(
                  'tbody',
                  items.value.map((item) =>
                    h('tr', { key: `${item.media_source}-${item.media_id}-${item.season ?? 'all'}` }, [
                      h('td', [
                        item.tmdb_url
                          ? h(
                              'a',
                              {
                                href: item.tmdb_url,
                                target: '_blank',
                                rel: 'noopener noreferrer',
                                class: 'mp-trakt-page__item-link',
                              },
                              item.title
                            )
                          : h('span', item.title),
                      ]),
                      h('td', [
                        item.season !== null && item.season !== undefined
                          ? h(
                              VChip,
                              { size: 'x-small', color: 'info', variant: 'tonal' },
                              { default: () => `第 ${item.season} 季` }
                            )
                          : h('span', item.type === '电影' ? '电影' : '整剧'),
                      ]),
                      h('td', item.source === 'watchlist' ? 'Watchlist' : item.source),
                      h('td', [
                        h(
                          VChip,
                          { size: 'x-small', color: actionMeta(item.action).color, variant: 'tonal' },
                          { default: () => actionMeta(item.action).label }
                        ),
                      ]),
                      h('td', `${(item.media_source || 'tmdb').toUpperCase()}:${item.media_id}`),
                      h('td', item.time || ''),
                      h('td', [
                        h(VBtn, {
                          icon: 'mdi-delete-outline',
                          size: 'x-small',
                          variant: 'text',
                          color: 'error',
                          onClick: () => openDeleteDialog(item),
                        }),
                      ]),
                    ])
                  )
                ),
              ]),
            ],
          }
        );

      return h('div', { class: 'mp-trakt-page' }, [
        // 顶部栏
        h('div', { class: 'mp-trakt-page__header' }, [
          h('div', { class: 'mp-trakt-page__brand' }, [
            h(VIcon, { icon: 'mdi-movie-check-outline', color: 'primary', size: 28 }),
            h('div', [
              h('div', { class: 'mp-trakt-page__title' }, 'Trakt想看 · 同步中心'),
              h('div', { class: 'mp-trakt-page__subtitle' }, '统一管理 Watchlist 与自定义列表同步记录及订阅联动'),
            ]),
          ]),
          h('div', { class: 'mp-trakt-page__header-actions' }, [
            h(
              VBtn,
              {
                variant: 'outlined',
                size: 'small',
                prependIcon: 'mdi-refresh',
                loading: loading.value,
                onClick: refreshAll,
              },
              { default: () => '刷新' }
            ),
            h(
              VBtn,
              {
                color: 'primary',
                variant: 'tonal',
                size: 'small',
                prependIcon: 'mdi-bookmark-check-outline',
                loading: syncingScope.value === 'watchlist',
                disabled: !!syncingScope.value,
                onClick: () => handleSync('watchlist'),
              },
              { default: () => '同步 Watchlist' }
            ),
            h(
              VBtn,
              {
                color: 'secondary',
                variant: 'flat',
                size: 'small',
                prependIcon: 'mdi-playlist-play',
                loading: syncingScope.value === 'custom_lists',
                disabled: !!syncingScope.value,
                onClick: () => handleSync('custom_lists'),
              },
              { default: () => '同步自定义列表' }
            ),
          ]),
        ]),

        bannerMessage.value
          ? h(
              VAlert,
              {
                type: bannerType.value,
                variant: 'tonal',
                density: 'compact',
                closable: true,
                'onClick:close': () => {
                  bannerMessage.value = '';
                },
              },
              { default: () => bannerMessage.value }
            )
          : null,

        // 4 KPI Cards
        h('div', { class: 'mp-trakt-page__kpi-grid' }, [
          renderKpiCard(
            'mdi-shield-account-outline',
            status.value.authenticated ? 'success' : 'warning',
            '认证状态',
            authLabel.value,
            false
          ),
          renderKpiCard('mdi-database-check-outline', 'primary', '累计同步记录', status.value.stats?.total || 0, false),
          renderKpiCard(
            'mdi-filmstrip-box-multiple',
            'info',
            '电影 / 整剧 / 单季',
            `${status.value.stats?.movies || 0} / ${status.value.stats?.shows || 0} / ${status.value.stats?.seasons || 0}`,
            false
          ),
          renderKpiCard('mdi-clock-check-outline', 'secondary', '上次同步', status.value.last_sync_time || '未同步', true),
        ]),

        // Filter toolbar
        h('div', { class: 'mp-trakt-page__toolbar' }, [
          h(VTextField, {
            modelValue: keyword.value,
            'onUpdate:modelValue': (v) => {
              keyword.value = v || '';
            },
            placeholder: '搜索片名、ID 或年份…',
            prependInnerIcon: 'mdi-magnify',
            variant: 'outlined',
            density: 'compact',
            hideDetails: true,
            clearable: true,
            class: 'mp-trakt-page__search',
            onKeyup: (e) => {
              if (e.key === 'Enter') {
                page.value = 1;
                fetchHistory();
              }
            },
            'onClick:clear': () => {
              keyword.value = '';
              page.value = 1;
              fetchHistory();
            },
          }),
          h(VSelect, {
            modelValue: sourceFilter.value,
            'onUpdate:modelValue': (v) => {
              sourceFilter.value = v;
            },
            items: sourceOptions.value,
            itemTitle: 'title',
            itemValue: 'value',
            variant: 'outlined',
            density: 'compact',
            hideDetails: true,
            class: 'mp-trakt-page__filter',
          }),
          h(VSelect, {
            modelValue: typeFilter.value,
            'onUpdate:modelValue': (v) => {
              typeFilter.value = v;
            },
            items: typeOptions,
            itemTitle: 'title',
            itemValue: 'value',
            variant: 'outlined',
            density: 'compact',
            hideDetails: true,
            class: 'mp-trakt-page__filter',
          }),
          h(VSelect, {
            modelValue: actionFilter.value,
            'onUpdate:modelValue': (v) => {
              actionFilter.value = v;
            },
            items: actionOptions,
            itemTitle: 'title',
            itemValue: 'value',
            variant: 'outlined',
            density: 'compact',
            hideDetails: true,
            class: 'mp-trakt-page__filter',
          }),
          h(
            VBtnToggle,
            {
              modelValue: viewMode.value,
              'onUpdate:modelValue': (v) => {
                if (v) viewMode.value = v;
              },
              mandatory: true,
              density: 'compact',
              variant: 'outlined',
              color: 'primary',
            },
            {
              default: () => [
                h(
                  VBtn,
                  { value: 'grid', size: 'small', prependIcon: 'mdi-view-grid-outline' },
                  { default: () => '海报网格' }
                ),
                h(VBtn, { value: 'table', size: 'small', prependIcon: 'mdi-table' }, { default: () => '紧凑表格' }),
              ],
            }
          ),
        ]),

        // Body
        !loading.value && !items.value.length
          ? h('div', { class: 'mp-trakt-page__empty' }, '暂无符合条件的同步记录')
          : viewMode.value === 'grid'
            ? renderPosterGrid()
            : renderTable(),

        // Pagination
        total.value > 0
          ? h('div', { class: 'mp-trakt-page__pagination' }, [
              h('span', { class: 'mp-trakt-page__page-info' }, `共 ${total.value} 条记录`),
              h(VPagination, {
                modelValue: page.value,
                'onUpdate:modelValue': (v) => {
                  page.value = v;
                },
                length: totalPages.value,
                density: 'compact',
                totalVisible: 7,
              }),
            ])
          : null,

        // Delete confirmation dialog
        h(
          VDialog,
          {
            modelValue: deleteDialog.value,
            'onUpdate:modelValue': (v) => {
              deleteDialog.value = v;
            },
            maxWidth: 480,
          },
          {
            default: () => [
              h(
                VCard,
                { class: 'mp-trakt-page__dialog' },
                {
                  default: () => [
                    h(VCardTitle, null, { default: () => '删除同步记录' }),
                    h(VCardText, null, {
                      default: () => [
                        h('div', { class: 'mp-trakt-page__dialog-target' }, [
                          '确定删除 ',
                          h('strong', deleteTarget.value?.title || ''),
                          ' 的同步记录吗？',
                        ]),
                        h('div', { class: 'mp-trakt-page__delete-options' }, [
                          h(
                            'div',
                            {
                              class: [
                                'mp-trakt-page__delete-opt',
                                !deleteSubscribe.value ? 'mp-trakt-page__delete-opt--active' : '',
                              ],
                              onClick: () => {
                                deleteSubscribe.value = false;
                              },
                            },
                            [
                              h(VIcon, {
                                icon: !deleteSubscribe.value ? 'mdi-radiobox-marked' : 'mdi-radiobox-blank',
                                color: 'primary',
                                size: 18,
                              }),
                              h('span', '仅移除同步记录（保留订阅，下次重新检测）'),
                            ]
                          ),
                          h(
                            'div',
                            {
                              class: [
                                'mp-trakt-page__delete-opt',
                                deleteSubscribe.value ? 'mp-trakt-page__delete-opt--active' : '',
                              ],
                              onClick: () => {
                                deleteSubscribe.value = true;
                              },
                            },
                            [
                              h(VIcon, {
                                icon: deleteSubscribe.value ? 'mdi-radiobox-marked' : 'mdi-radiobox-blank',
                                color: 'error',
                                size: 18,
                              }),
                              h('span', '同时删除对应订阅（仅删当前季，不误删其他季）'),
                            ]
                          ),
                        ]),
                      ],
                    }),
                    h(VCardActions, null, {
                      default: () => [
                        h(VSpacer),
                        h(
                          VBtn,
                          {
                            variant: 'text',
                            onClick: () => {
                              deleteDialog.value = false;
                            },
                          },
                          { default: () => '取消' }
                        ),
                        h(
                          VBtn,
                          {
                            color: deleteSubscribe.value ? 'error' : 'primary',
                            variant: 'flat',
                            loading: deleting.value,
                            onClick: confirmDelete,
                          },
                          { default: () => '确认删除' }
                        ),
                      ],
                    }),
                  ],
                }
              ),
            ],
          }
        ),
      ]);
    };
  },
});

export { TraktSyncAppPage as default };
