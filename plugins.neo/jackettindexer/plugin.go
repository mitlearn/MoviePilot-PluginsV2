package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID        = "JackettIndexer"
	pluginVersion   = "1.0.0"
	defaultCronExpr = "0 */12 * * *"
	kvKeyIndexers   = "indexers"
	kvKeySyncStats  = "sync_stats"
	maxLogEntries   = 80
	maxNeoLexEnrich = 20
)

// PluginConfig holds persisted configuration for JackettIndexer.
type PluginConfig struct {
	Enabled      bool   `json:"enabled"`
	Host         string `json:"host"`
	APIKey       string `json:"api_key"`
	Proxy        bool   `json:"proxy"`
	Cron         string `json:"cron"`
	MusicEnabled bool   `json:"music_enabled"`
}

// LogEntry represents one sanitized line in the in-memory ring buffer.
type LogEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Line      string `json:"line"`
}

// LogRingBuffer is a thread-safe circular buffer of up to 80 sanitized log entries.
type LogRingBuffer struct {
	mu      sync.RWMutex
	entries []LogEntry
	cap     int
}

// NewLogRingBuffer creates a ring buffer with capacity maxLen.
func NewLogRingBuffer(maxLen int) *LogRingBuffer {
	if maxLen <= 0 {
		maxLen = maxLogEntries
	}
	return &LogRingBuffer{
		entries: make([]LogEntry, 0, maxLen),
		cap:     maxLen,
	}
}

// Append sanitizes and records a log line in the ring buffer and emits it to stdout NeoLog v2.
func (b *LogRingBuffer) Append(level, msg string, secrets ...string) {
	clean := SanitizeURL(strings.TrimSpace(msg), secrets...)
	if clean == "" {
		return
	}
	lvl := strings.ToUpper(strings.TrimSpace(level))
	if lvl == "" {
		lvl = "INFO"
	}
	now := time.Now().Format("15:04:05")
	entry := LogEntry{
		Timestamp: now,
		Level:     lvl,
		Message:   clean,
		Line:      fmt.Sprintf("%s [%s] %s", now, lvl, clean),
	}

	b.mu.Lock()
	if len(b.entries) >= b.cap {
		copy(b.entries, b.entries[1:])
		b.entries[len(b.entries)-1] = entry
	} else {
		b.entries = append(b.entries, entry)
	}
	b.mu.Unlock()

	switch lvl {
	case "ERROR":
		pluginsdk.LogError(clean)
	case "WARN":
		pluginsdk.LogWarn(clean)
	case "DEBUG":
		pluginsdk.LogDebug(clean)
	default:
		pluginsdk.LogInfo(clean)
	}
}

// Snapshot returns a chronological copy of buffered log entries.
func (b *LogRingBuffer) Snapshot() []LogEntry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]LogEntry, len(b.entries))
	copy(out, b.entries)
	return out
}

// IndexerMatrixRow combines IndexerRecord with Neo site sync status.
type IndexerMatrixRow struct {
	IndexerRecord
	Synced     bool  `json:"synced"`
	SiteID     int64 `json:"site_id,omitempty"`
	SiteActive *bool `json:"site_active,omitempty"`
}

// JackettPlugin implements Plugin API v1 for JackettIndexer.
type JackettPlugin struct {
	mu        sync.RWMutex
	host      *pluginsdk.HostClient
	cfg       PluginConfig
	client    *JackettClient
	indexers  []IndexerRecord
	stats     SyncStats
	online    *bool
	latencyMS *int64
	logs      *LogRingBuffer
	bgCancel  context.CancelFunc
	bgWG      sync.WaitGroup
}

var (
	_ pluginsdk.Plugin              = (*JackettPlugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*JackettPlugin)(nil)
	_ pluginsdk.CronPlugin          = (*JackettPlugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*JackettPlugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*JackettPlugin)(nil)
)

// NewJackettPlugin constructs a JackettPlugin with initialized ring-buffer logs.
func NewJackettPlugin() *JackettPlugin {
	return &JackettPlugin{
		cfg: PluginConfig{
			Cron: defaultCronExpr,
		},
		logs: NewLogRingBuffer(maxLogEntries),
	}
}

// Manifest loads manifest.yaml from plugin dir or falls back to compiled metadata.
func (p *JackettPlugin) Manifest() pluginsdk.Manifest {
	if exeDir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); exeDir != "" {
		if m, err := pluginsdk.LoadManifestFile(filepath.Join(exeDir, "manifest.yaml")); err == nil && m != nil {
			return *m
		}
	}
	if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
		return *m
	}
	m := pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             defaultPluginName,
		Version:          pluginVersion,
		MinCoreVersion:   "v1.0.0",
		AuthLevel:        2,
		Binary:           "./jackettindexer",
		Permissions: []string{
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermSiteRead,
			pluginsdk.PermMediaRecognize,
			pluginsdk.PermMetadataRead,
			pluginsdk.PermUIESM,
		},
		Exports: []string{"search_torrents", "list_indexers", "export_neo_sites"},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      8,
			MaxConcurrency: 8,
		},
		CronJobs: []pluginsdk.CronJobSpec{
			{ID: "sync_indexers", Name: "定时同步索引器", Expr: defaultCronExpr},
		},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			ESMEntry:      "ui/dist/index.mjs",
			ESMCSS:        "ui/dist/style.css",
			IframeEntry:   "ui/panel.html",
			MountProtocol: pluginsdk.MountProtocolMount,
		},
	}
	m.Normalize()
	return m
}

// Init initializes plugin configuration, cached indexers, and client state.
func (p *JackettPlugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	cfg := parseConfigMap(req.Config, PluginConfig{Cron: defaultCronExpr})

	p.mu.Lock()
	if p.bgCancel != nil {
		p.bgCancel()
		p.bgCancel = nil
	}
	p.host = host
	p.cfg = cfg
	p.rebuildClientLocked()
	bgCtx, bgCancel := context.WithCancel(context.Background())
	p.bgCancel = bgCancel
	p.mu.Unlock()

	p.log("INFO", "UDS 握手完成 api_version=1")

	if host != nil {
		var savedIndexers []IndexerRecord
		if found, err := host.KVGet(ctx, kvKeyIndexers, &savedIndexers); err == nil && found && len(savedIndexers) > 0 {
			p.mu.Lock()
			p.indexers = savedIndexers
			p.mu.Unlock()
		}
		var savedStats SyncStats
		if found, err := host.KVGet(ctx, kvKeySyncStats, &savedStats); err == nil && found {
			p.mu.Lock()
			p.stats = savedStats
			p.mu.Unlock()
		}
	}

	p.mu.RLock()
	needInitialSync := p.cfg.Enabled && ValidateHost(p.cfg.Host) == "" && p.cfg.APIKey != "" && len(p.indexers) == 0
	p.mu.RUnlock()

	if needInitialSync {
		p.bgWG.Add(1)
		go func() {
			defer p.bgWG.Done()
			syncCtx, cancel := context.WithTimeout(bgCtx, 45*time.Second)
			defer cancel()
			if _, _, err := p.syncIndexers(syncCtx); err != nil {
				p.log("WARN", "初始化自动同步索引器失败: "+err.Error())
			}
		}()
	}

	m := p.Manifest()
	return &pluginsdk.InitResponse{
		OK:       true,
		Enabled:  cfg.Enabled,
		CronJobs: m.CronJobs,
	}, nil
}

// Stop stops background sync tasks cleanly.
func (p *JackettPlugin) Stop(_ context.Context) error {
	p.mu.Lock()
	cancel := p.bgCancel
	p.bgCancel = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.bgWG.Wait()
	p.log("INFO", "插件已停止")
	return nil
}

// RuntimeStatus reports runtime enabled state and cron jobs to Neo host heartbeat.
func (p *JackettPlugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	m := p.Manifest()
	return enabled, nil, m.CronJobs
}

// OnCron executes scheduled jobs declared in manifest.yaml.
func (p *JackettPlugin) OnCron(ctx context.Context, jobID string) error {
	if jobID != "sync_indexers" {
		return nil
	}
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	if !enabled {
		return nil
	}
	_, _, err := p.syncIndexers(ctx)
	return err
}

// UISchema provides declarative fallback schema alongside hybrid Shadow DOM / iframe UI.
func (p *JackettPlugin) UISchema(_ context.Context) (*pluginsdk.UISchema, error) {
	p.mu.RLock()
	cfg := p.cfg
	idxCount := len(p.indexers)
	stats := p.stats
	p.mu.RUnlock()

	privCount, semiCount := countPrivacies(p.snapshotIndexers())
	tone := "info"
	if idxCount > 0 {
		tone = "success"
	}

	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         defaultPluginName,
		Subtitle:      "Jackett Torznab 私有/半私有索引器 · RSS 桥 · NeoLex v2 试搜",
		RenderMode:    pluginsdk.RenderModeHybrid,
		ESMEntry:      "ui/dist/index.mjs",
		KPIs: []pluginsdk.KPICard{
			{
				ID:    "indexers",
				Label: "可用索引器",
				Value: strconv.Itoa(idxCount),
				Unit:  "站点",
				Hint:  fmt.Sprintf("%d 私有 / %d 半私有", privCount, semiCount),
				Tone:  tone,
			},
			{
				ID:    "mcp_tools",
				Label: "MCP 工具暴露",
				Value: "2 Tools",
				Hint:  "search_torrents · list_indexers (read_only)",
				Tone:  "info",
			},
			{
				ID:    "workflow_nodes",
				Label: "工作流动作节点",
				Value: "2 Nodes",
				Hint:  "search · poll_rss",
				Tone:  "info",
			},
			{
				ID:    "permissions",
				Label: "权限快照",
				Value: "8 Grants",
				Hint:  "kv · config · site:read · media:recognize · ui:esm",
				Tone:  "neutral",
			},
		},
		HeaderActions: []pluginsdk.UIActionButton{
			{
				ID:           "sync_indexers",
				Label:        "同步索引器",
				Variant:      "primary",
				Action:       "/sync",
				Method:       http.MethodPost,
				RefreshAfter: true,
			},
		},
		Tabs: []pluginsdk.UITab{
			{
				ID:    "bridge",
				Label: "索引器与 RSS 桥",
				Badge: strconv.Itoa(idxCount),
				Sections: []pluginsdk.UISection{
					{
						ID:          "indexers_table",
						Title:       "Torznab 索引器列表",
						Description: "仅保留 private / semi-public 站点；上次同步：" + nonEmptyString(stats.LastUpdate, "尚未同步"),
						Kind:        pluginsdk.SectionKindDataTable,
						DataAction:  "/status",
						DataPath:    "indexers",
						EmptyText:   "暂无已同步索引器，请先完成基础配置并点击「同步索引器」",
						Columns: []pluginsdk.UITableColumn{
							{Key: "name", Label: "索引器"},
							{Key: "privacy", Label: "隐私", Type: "badge"},
							{Key: "domain", Label: "虚拟域名", Mono: true},
							{Key: "categories", Label: "分类", Type: "tags"},
							{Key: "synced", Label: "Neo 站点", Type: "boolean"},
						},
					},
					{
						ID:       "live_logs",
						Title:    "实时日志",
						Kind:     pluginsdk.SectionKindLogStream,
						LogScope: "plugin:" + pluginID,
					},
				},
			},
			{
				ID:    "config",
				Label: "基础配置",
				Sections: []pluginsdk.UISection{
					{
						ID:           "jackett_config_form",
						Title:        "Jackett 服务与过滤配置",
						Kind:         pluginsdk.SectionKindForm,
						DataAction:   "/config",
						SubmitAction: "/config",
						SubmitMethod: http.MethodPost,
						Fields: []pluginsdk.UIFormField{
							{Key: "enabled", Label: "启用插件", Type: "boolean", Default: cfg.Enabled},
							{Key: "music_enabled", Label: "启用音乐分类 (3000-3999)", Type: "boolean", Default: cfg.MusicEnabled},
							{Key: "host", Label: "服务器地址", Type: "text", Required: true, Placeholder: "http://192.168.1.10:9117", Default: cfg.Host},
							{Key: "api_key", Label: "API 密钥", Type: "password", Placeholder: "留空保持现有密钥不变"},
							{Key: "cron", Label: "定时同步周期 (Cron)", Type: "cron", Placeholder: defaultCronExpr, Default: nonEmptyString(cfg.Cron, defaultCronExpr)},
							{Key: "proxy", Label: "使用环境代理", Type: "boolean", Default: cfg.Proxy},
						},
					},
				},
			},
		},
	}, nil
}

// ServeProxyHTTP handles transparent HTTP proxy requests forwarded by Neo at /_proxy/*.
func (p *JackettPlugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeActionResponse(w, pluginsdk.JSON(http.StatusBadRequest, pluginsdk.APIResponse{
			Success: false,
			Message: "读取请求体失败: " + err.Error(),
		}))
		return
	}
	q := make(map[string]string, len(r.URL.Query()))
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			q[k] = vals[0]
		}
	}
	req := &pluginsdk.ActionRequest{
		Method:      r.Method,
		Action:      path.Clean("/" + strings.TrimSpace(r.URL.Path)),
		Query:       q,
		Body:        body,
		Actor:       r.Header.Get(pluginsdk.HeaderActor),
		Role:        r.Header.Get(pluginsdk.HeaderRole),
		IsSuperuser: strings.EqualFold(r.Header.Get(pluginsdk.HeaderIsSuperuser), "true"),
		TraceID:     r.Header.Get(pluginsdk.HeaderTraceID),
	}
	resp := p.HandleAction(r.Context(), req)
	writeActionResponse(w, resp)
}

// HandleAction routes both Action bridge and ServeProxyHTTP requests through one dispatcher.
func (p *JackettPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.JSON(http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "空请求"})
	}
	act := path.Clean("/" + strings.TrimSpace(req.Action))
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodPost
	}

	switch act {
	case "/ping":
		return pluginsdk.OK(map[string]any{
			"plugin":  pluginID,
			"version": pluginVersion,
		}, "pong")

	case "/status":
		return p.handleStatus(ctx)

	case "/config":
		if method == http.MethodGet {
			return p.handleGetConfig()
		}
		return p.handleSaveConfig(ctx, req)

	case "/test":
		return p.handleTestConnection(ctx, req)

	case "/sync":
		return p.handleSync(ctx)

	case "/rss-url":
		if !isAdminRequest(req) {
			return pluginsdk.JSON(http.StatusForbidden, pluginsdk.APIResponse{
				Success: false,
				Message: "仅管理员可按需生成包含密钥的 RSS 地址",
			})
		}
		return p.handleRSSURL(req)

	case "/export-overlay", "/export_neo_sites":
		if act == "/export-overlay" && !isAdminRequest(req) {
			return pluginsdk.JSON(http.StatusForbidden, pluginsdk.APIResponse{
				Success: false,
				Message: "仅管理员可导出包含凭据的站点热更包",
			})
		}
		return p.handleExportOverlay(ctx)

	case "/trial-search":
		return p.handleTrialSearch(ctx, req)

	case "/workflow/search":
		return p.handleWorkflowSearch(ctx, req)

	case "/workflow/poll_rss":
		return p.handleWorkflowPollRSS(ctx, req)

	case "/mcp/search_torrents", "/search_torrents":
		return p.handleMCPSearchTorrents(ctx, req)

	case "/mcp/list_indexers", "/list_indexers":
		return p.handleMCPListIndexers(ctx, req)

	default:
		return pluginsdk.JSON(http.StatusNotFound, pluginsdk.APIResponse{
			Success: false,
			Message: "未知插件动作: " + act,
		})
	}
}

func (p *JackettPlugin) handleStatus(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	cfg := p.cfg
	stats := p.stats
	online := p.online
	latency := p.latencyMS
	hostClient := p.host
	p.mu.RUnlock()

	indexers := p.snapshotIndexers()
	syncedMap := DetectSyncedSites(ctx, hostClient)
	rows, syncedCount, catCounts := buildMatrixRows(indexers, syncedMap, cfg.MusicEnabled)
	privCount, semiCount := countPrivacies(indexers)

	return pluginsdk.OK(map[string]any{
		"plugin_id":         pluginID,
		"plugin_name":       defaultPluginName,
		"version":           pluginVersion,
		"api_version":       pluginsdk.CurrentAPIVersion,
		"render_mode":       pluginsdk.RenderModeHybrid,
		"enabled":           cfg.Enabled,
		"configured":        ValidateHost(cfg.Host) == "" && cfg.APIKey != "",
		"host":              SanitizeURL(cfg.Host, cfg.APIKey),
		"has_api_key":       cfg.APIKey != "",
		"proxy":             cfg.Proxy,
		"cron":              nonEmptyString(cfg.Cron, defaultCronExpr),
		"music_enabled":     cfg.MusicEnabled,
		"online":            online,
		"latency_ms":        latency,
		"last_update":       stats.LastUpdate,
		"stats":             stats,
		"total_indexers":    len(rows),
		"private_count":     privCount,
		"semiprivate_count": semiCount,
		"synced_sites":      syncedCount,
		"category_counts":   catCounts,
		"permissions":       p.Manifest().Permissions,
		"mcp_tools":         []string{"search_torrents", "list_indexers"},
		"workflow_actions":  []string{"search", "poll_rss"},
		"indexers":          rows,
		"logs":              p.logs.Snapshot(),
	})
}

func (p *JackettPlugin) handleGetConfig() *pluginsdk.ActionResponse {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	return pluginsdk.OK(map[string]any{
		"enabled":        cfg.Enabled,
		"host":           SanitizeURL(cfg.Host, cfg.APIKey),
		"has_api_key":    cfg.APIKey != "",
		"api_key_masked": maskSecret(cfg.APIKey),
		"proxy":          cfg.Proxy,
		"cron":           nonEmptyString(cfg.Cron, defaultCronExpr),
		"music_enabled":  cfg.MusicEnabled,
	})
}

func (p *JackettPlugin) handleSaveConfig(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body map[string]any
	if err := req.DecodeJSON(&body); err != nil {
		return pluginsdk.Fail("无效的配置 JSON: " + err.Error())
	}
	if body == nil {
		body = map[string]any{}
	}

	p.mu.RLock()
	cur := p.cfg
	hostClient := p.host
	p.mu.RUnlock()

	next := cur
	if v, ok := body["enabled"]; ok {
		next.Enabled = toBoolAny(v, cur.Enabled)
	}
	if v, ok := body["host"]; ok {
		next.Host = strings.TrimRight(strings.TrimSpace(toStringAny(v)), "/")
	}
	if v, ok := body["proxy"]; ok {
		next.Proxy = toBoolAny(v, cur.Proxy)
	}
	if v, ok := body["music_enabled"]; ok {
		next.MusicEnabled = toBoolAny(v, cur.MusicEnabled)
	}
	if v, ok := body["cron"]; ok {
		next.Cron = strings.TrimSpace(toStringAny(v))
	}
	if next.Cron == "" {
		next.Cron = defaultCronExpr
	}
	if clearSecret, _ := body["clear_api_key"].(bool); clearSecret {
		next.APIKey = ""
	} else if rawKey, ok := body["api_key"]; ok {
		keyStr := strings.TrimSpace(toStringAny(rawKey))
		if keyStr != "" && !isMaskedPlaceholder(keyStr, cur.APIKey) {
			next.APIKey = keyStr
		}
	}

	if next.Enabled {
		if msg := ValidateHost(next.Host); msg != "" {
			return pluginsdk.Fail(msg)
		}
		if next.APIKey == "" {
			return pluginsdk.Fail("缺少 API 密钥")
		}
	} else if next.Host != "" {
		if msg := ValidateHost(next.Host); msg != "" {
			return pluginsdk.Fail(msg)
		}
	}
	if errMsg := validateCronFields(next.Cron); errMsg != "" {
		return pluginsdk.Fail(errMsg)
	}

	if hostClient != nil {
		savePayload := map[string]any{
			"enabled":       next.Enabled,
			"host":          next.Host,
			"api_key":       next.APIKey,
			"proxy":         next.Proxy,
			"cron":          next.Cron,
			"music_enabled": next.MusicEnabled,
		}
		if err := hostClient.ConfigSave(ctx, savePayload); err != nil {
			p.log("ERROR", "保存配置到宿主失败: "+err.Error(), next.APIKey)
			return pluginsdk.Fail("保存配置失败: " + SanitizeURL(err.Error(), next.APIKey))
		}
	}

	p.mu.Lock()
	p.cfg = next
	p.rebuildClientLocked()
	p.mu.Unlock()

	p.log("INFO", fmt.Sprintf("配置已更新 enabled=%v music_enabled=%v host=%s", next.Enabled, next.MusicEnabled, SanitizeURL(next.Host, next.APIKey)))

	syncNow := toBoolAny(body["sync_now"], false)
	var stats SyncStats
	if syncNow && next.Enabled && next.Host != "" && next.APIKey != "" {
		_, s, syncErr := p.syncIndexers(ctx)
		if syncErr != nil {
			return pluginsdk.OK(map[string]any{
				"enabled":       next.Enabled,
				"host":          SanitizeURL(next.Host, next.APIKey),
				"has_api_key":   next.APIKey != "",
				"music_enabled": next.MusicEnabled,
				"sync_error":    SanitizeURL(syncErr.Error(), next.APIKey),
			}, "配置已保存，但立即同步失败: "+SanitizeURL(syncErr.Error(), next.APIKey))
		}
		stats = s
	}

	return pluginsdk.OK(map[string]any{
		"enabled":       next.Enabled,
		"host":          SanitizeURL(next.Host, next.APIKey),
		"has_api_key":   next.APIKey != "",
		"proxy":         next.Proxy,
		"cron":          next.Cron,
		"music_enabled": next.MusicEnabled,
		"stats":         stats,
	}, "配置已保存并热生效")
}

func (p *JackettPlugin) handleTestConnection(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		Host   *string `json:"host"`
		APIKey *string `json:"api_key"`
		Proxy  *bool   `json:"proxy"`
	}
	_ = req.DecodeJSON(&body)

	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()

	testHost := cfg.Host
	if body.Host != nil {
		testHost = strings.TrimRight(strings.TrimSpace(*body.Host), "/")
	}
	testProxy := cfg.Proxy
	if body.Proxy != nil {
		testProxy = *body.Proxy
	}
	testKey := cfg.APIKey
	if body.APIKey != nil {
		k := strings.TrimSpace(*body.APIKey)
		if k != "" && !isMaskedPlaceholder(k, cfg.APIKey) {
			testKey = k
		}
	}

	cli := NewJackettClient(testHost, testKey, testProxy)
	ok, msg, latencyMS, count := cli.TestConnection(ctx)

	if testHost == cfg.Host {
		p.mu.Lock()
		p.online = &ok
		p.latencyMS = &latencyMS
		p.mu.Unlock()
	}

	lvl := "INFO"
	if !ok {
		lvl = "WARN"
	}
	p.log(lvl, fmt.Sprintf("连通性检测 %s latency=%dms count=%d", msg, latencyMS, count), testKey)

	data := map[string]any{
		"online":        ok,
		"latency_ms":    latencyMS,
		"indexer_count": count,
	}
	if !ok {
		return pluginsdk.Fail(msg, data)
	}
	return pluginsdk.OK(data, msg)
}

func (p *JackettPlugin) handleSync(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	hostURL := p.cfg.Host
	apiKey := p.cfg.APIKey
	p.mu.RUnlock()

	if ValidateHost(hostURL) != "" || apiKey == "" {
		return pluginsdk.Fail("请先在「基础配置」中填写 Jackett 服务器地址与 API 密钥")
	}

	indexers, stats, err := p.syncIndexers(ctx)
	if err != nil {
		return pluginsdk.Fail(SanitizeURL(err.Error(), apiKey))
	}
	return pluginsdk.OK(map[string]any{
		"stats":    stats,
		"total":    len(indexers),
		"indexers": indexers,
	}, fmt.Sprintf("索引器同步完成：共 %d 个私有/半私有站点", len(indexers)))
}

func (p *JackettPlugin) syncIndexers(ctx context.Context) ([]IndexerRecord, SyncStats, error) {
	p.mu.RLock()
	cli := p.client
	cfg := p.cfg
	hostClient := p.host
	p.mu.RUnlock()

	if cli == nil {
		cli = NewJackettClient(cfg.Host, cfg.APIKey, cfg.Proxy)
	}
	started := time.Now()
	records, stats, err := cli.FetchAndFilterIndexers(ctx, cfg.MusicEnabled)
	latency := time.Since(started).Milliseconds()
	if err != nil {
		online := false
		p.mu.Lock()
		p.online = &online
		p.latencyMS = &latency
		p.mu.Unlock()
		p.log("ERROR", "同步索引器失败: "+err.Error(), cfg.APIKey)
		return nil, SyncStats{}, err
	}

	online := true
	p.mu.Lock()
	p.indexers = records
	p.stats = stats
	p.online = &online
	p.latencyMS = &latency
	p.mu.Unlock()

	if hostClient != nil {
		_ = hostClient.KVSet(ctx, kvKeyIndexers, records)
		_ = hostClient.KVSet(ctx, kvKeySyncStats, stats)
	}

	p.log("INFO", fmt.Sprintf(
		"同步索引器完成 total=%d filtered_public=%d filtered_xxx=%d filtered_music=%d latency=%dms",
		stats.Total, stats.FilteredPublic, stats.FilteredXXX, stats.FilteredMusic, latency,
	), cfg.APIKey)
	return records, stats, nil
}

func isValidJackettSlug(raw string) bool {
	if raw == "" || strings.Contains(raw, "..") || strings.ContainsAny(raw, "/\\?&#\x00") {
		return false
	}
	return true
}

func (p *JackettPlugin) handleRSSURL(req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		IndexerID string `json:"indexer_id"`
	}
	_ = req.DecodeJSON(&body)
	targetID := strings.TrimSpace(req.Query["indexer_id"])
	if targetID == "" {
		targetID = strings.TrimSpace(body.IndexerID)
	}
	if !isValidJackettSlug(targetID) {
		return pluginsdk.Fail("无效的 Jackett 索引器 ID")
	}

	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if ValidateHost(cfg.Host) != "" || cfg.APIKey == "" {
		return pluginsdk.Fail("Jackett 服务器地址或 API 密钥未配置")
	}

	var matched *IndexerRecord
	for _, item := range p.snapshotIndexers() {
		if strings.EqualFold(item.IndexerID, targetID) || strings.EqualFold(item.Domain, targetID) {
			cp := item
			matched = &cp
			break
		}
	}
	var cats []string
	name := targetID
	canonID := targetID
	domain := domainPrefix + strings.ToLower(targetID)
	if matched != nil {
		cats = matched.Categories
		name = matched.Name
		canonID = matched.IndexerID
		domain = matched.Domain
	}

	rssURL := BuildRSSURL(cfg.Host, cfg.APIKey, canonID, cats, cfg.MusicEnabled)
	rssSearchURL := BuildRSSSearchURL(cfg.Host, cfg.APIKey, canonID, cats, cfg.MusicEnabled)
	p.log("INFO", fmt.Sprintf("管理员 %s 按需生成 Torznab RSS 地址 indexer_id=%s", nonEmptyString(req.Actor, "admin"), canonID), cfg.APIKey)

	return pluginsdk.OK(map[string]any{
		"indexer_id":     canonID,
		"name":           name,
		"domain":         domain,
		"rss_url":        rssURL,
		"rss_search_url": rssSearchURL,
	}, "获取 RSS 地址成功")
}

func (p *JackettPlugin) handleExportOverlay(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	cfg := p.cfg
	hostClient := p.host
	p.mu.RUnlock()

	if ValidateHost(cfg.Host) != "" || cfg.APIKey == "" {
		return pluginsdk.Fail("请先配置服务器地址与 API 密钥")
	}
	indexers := p.snapshotIndexers()
	if len(indexers) == 0 {
		return pluginsdk.Fail("当前没有可导出的索引器，请先点击「同步索引器」")
	}

	synced := DetectSyncedSites(ctx, hostClient)
	export, err := BuildHotOverlay(cfg.Host, cfg.APIKey, indexers, synced, cfg.MusicEnabled)
	if err != nil {
		return pluginsdk.Fail(err.Error())
	}
	p.log("INFO", fmt.Sprintf("导出 neo.sites.json 热更包 count=%d synced=%d sha256=%s", export.SiteCount, export.SyncedCount, export.SHA256[:12]), cfg.APIKey)
	return pluginsdk.OK(export, fmt.Sprintf("已生成 %d 个索引器的 neo.sites.json 与 SHA-256 manifest.json", export.SiteCount))
}

func (p *JackettPlugin) handleTrialSearch(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		Keyword   string `json:"keyword"`
		MType     string `json:"mtype"`
		IndexerID string `json:"indexer_id"`
		Page      int    `json:"page"`
	}
	if err := req.DecodeJSON(&body); err != nil {
		return pluginsdk.Fail("无效的试搜参数: " + err.Error())
	}
	rawKeyword := strings.TrimSpace(body.Keyword)
	if rawKeyword == "" {
		rawKeyword = strings.TrimSpace(req.Query["keyword"])
	}
	if rawKeyword == "" {
		return pluginsdk.Fail("请输入搜索关键词或 IMDb ID")
	}

	p.mu.RLock()
	cfg := p.cfg
	hostClient := p.host
	p.mu.RUnlock()

	if ValidateHost(cfg.Host) != "" || cfg.APIKey == "" {
		return pluginsdk.Fail("请先配置 Jackett 服务器地址与 API 密钥")
	}

	effectiveKeyword, recNote := p.resolveEffectiveKeyword(ctx, hostClient, rawKeyword)
	items, err := p.executeSearch(ctx, effectiveKeyword, body.IndexerID, body.MType, body.Page, false)
	if err != nil {
		return pluginsdk.Fail(SanitizeURL(err.Error(), cfg.APIKey))
	}

	enriched := p.enrichWithNeoLex(ctx, hostClient, items)
	p.log("INFO", fmt.Sprintf("NeoLex v2 识别完成 query=%q effective=%q hits=%d enriched=%d", rawKeyword, effectiveKeyword, len(items), enriched), cfg.APIKey)

	return pluginsdk.OK(map[string]any{
		"keyword":           rawKeyword,
		"effective_keyword": effectiveKeyword,
		"neolex_hint":       recNote,
		"total":             len(items),
		"enriched_count":    enriched,
		"items":             items,
	}, fmt.Sprintf("试搜完成，共 %d 条结果（NeoLex v2 识别 %d 条）", len(items), enriched))
}

func (p *JackettPlugin) handleWorkflowSearch(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	params := extractWorkflowParams(req)
	keyword := strings.TrimSpace(toStringAny(params["keyword"]))
	mtype := strings.TrimSpace(toStringAny(params["mtype"]))
	indexerID := strings.TrimSpace(toStringAny(params["indexer_id"]))
	if keyword == "" {
		return pluginsdk.Fail("工作流节点缺少 keyword 参数")
	}

	p.mu.RLock()
	cfg := p.cfg
	hostClient := p.host
	p.mu.RUnlock()
	if !cfg.Enabled {
		return pluginsdk.Fail("JackettIndexer 插件未启用")
	}

	effectiveKeyword, _ := p.resolveEffectiveKeyword(ctx, hostClient, keyword)
	items, err := p.executeSearch(ctx, effectiveKeyword, indexerID, mtype, 0, false)
	if err != nil {
		return pluginsdk.Fail(SanitizeURL(err.Error(), cfg.APIKey))
	}
	p.log("INFO", fmt.Sprintf("[WORKFLOW] search keyword=%q hits=%d", effectiveKeyword, len(items)), cfg.APIKey)

	return pluginsdk.OK(map[string]any{
		"keyword":           keyword,
		"effective_keyword": effectiveKeyword,
		"count":             len(items),
		"torrents":          items,
	}, fmt.Sprintf("Jackett 搜索返回 %d 条结果", len(items)))
}

func (p *JackettPlugin) handleWorkflowPollRSS(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	params := extractWorkflowParams(req)
	indexerID := strings.TrimSpace(toStringAny(params["indexer_id"]))
	mtype := strings.TrimSpace(toStringAny(params["mtype"]))
	limit := toIntAny(params["limit"], 30)
	if limit <= 0 || limit > 200 {
		limit = 30
	}

	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if !cfg.Enabled {
		return pluginsdk.Fail("JackettIndexer 插件未启用")
	}

	items, err := p.executeSearch(ctx, "", indexerID, mtype, 0, true)
	if err != nil {
		return pluginsdk.Fail(SanitizeURL(err.Error(), cfg.APIKey))
	}
	if len(items) > limit {
		items = items[:limit]
	}
	p.log("INFO", fmt.Sprintf("[WORKFLOW] poll_rss count=%d", len(items)), cfg.APIKey)

	return pluginsdk.OK(map[string]any{
		"count":    len(items),
		"torrents": items,
	}, fmt.Sprintf("Jackett RSS 轮询获取 %d 条最新种子", len(items)))
}

func (p *JackettPlugin) handleMCPSearchTorrents(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		Keyword   string `json:"keyword"`
		MType     string `json:"mtype"`
		IndexerID string `json:"indexer_id"`
		Limit     int    `json:"limit"`
	}
	if err := req.DecodeJSON(&body); err != nil {
		return pluginsdk.Fail("无效的 MCP 参数: " + err.Error())
	}
	keyword := strings.TrimSpace(body.Keyword)
	if keyword == "" {
		return pluginsdk.Fail("缺少必填参数 keyword")
	}
	limit := body.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	p.mu.RLock()
	cfg := p.cfg
	hostClient := p.host
	p.mu.RUnlock()
	if !cfg.Enabled {
		return pluginsdk.Fail("JackettIndexer 插件未启用")
	}

	effectiveKeyword, _ := p.resolveEffectiveKeyword(ctx, hostClient, keyword)
	items, err := p.executeSearch(ctx, effectiveKeyword, body.IndexerID, body.MType, 0, false)
	if err != nil {
		return pluginsdk.Fail(SanitizeURL(err.Error(), cfg.APIKey))
	}
	if len(items) > limit {
		items = items[:limit]
	}
	p.log("INFO", fmt.Sprintf("[MCP] search_torrents actor=%s keyword=%q hits=%d", nonEmptyString(req.Actor, "mcp"), effectiveKeyword, len(items)), cfg.APIKey)

	return pluginsdk.OK(map[string]any{
		"keyword":           keyword,
		"effective_keyword": effectiveKeyword,
		"count":             len(items),
		"items":             items,
	})
}

func (p *JackettPlugin) handleMCPListIndexers(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		Privacy  string `json:"privacy"`
		Category string `json:"category"`
	}
	_ = req.DecodeJSON(&body)
	privFilter := strings.ToLower(strings.TrimSpace(body.Privacy))
	catFilter := strings.ToLower(strings.TrimSpace(body.Category))

	p.mu.RLock()
	hostClient := p.host
	musicOn := p.cfg.MusicEnabled
	p.mu.RUnlock()

	indexers := p.snapshotIndexers()
	syncedMap := DetectSyncedSites(ctx, hostClient)
	rows, _, _ := buildMatrixRows(indexers, syncedMap, musicOn)

	filtered := make([]IndexerMatrixRow, 0, len(rows))
	for _, r := range rows {
		if privFilter != "" && strings.ToLower(r.Privacy) != privFilter {
			continue
		}
		if catFilter != "" && !containsString(r.Categories, catFilter) {
			continue
		}
		filtered = append(filtered, r)
	}
	privCount, semiCount := countPrivacies(indexers)
	p.log("INFO", fmt.Sprintf("[MCP] list_indexers actor=%s count=%d", nonEmptyString(req.Actor, "mcp"), len(filtered)))

	return pluginsdk.OK(map[string]any{
		"count":             len(filtered),
		"private_count":     privCount,
		"semiprivate_count": semiCount,
		"items":             filtered,
	})
}

func (p *JackettPlugin) executeSearch(ctx context.Context, keyword, indexerIDStr, mtype string, page int, isBrowse bool) ([]TorrentItem, error) {
	p.mu.RLock()
	cli := p.client
	cfg := p.cfg
	p.mu.RUnlock()

	if cli == nil {
		cli = NewJackettClient(cfg.Host, cfg.APIKey, cfg.Proxy)
	}
	if ValidateHost(cfg.Host) != "" || cfg.APIKey == "" {
		return nil, fmt.Errorf("请先配置服务器地址与 API 密钥")
	}

	indexers := p.snapshotIndexers()
	var targets []IndexerRecord
	want := strings.TrimSpace(indexerIDStr)
	if want != "" {
		if !isValidJackettSlug(want) {
			return nil, fmt.Errorf("无效的索引器 ID: %s", want)
		}
		for _, idx := range indexers {
			if strings.EqualFold(idx.IndexerID, want) || strings.EqualFold(idx.Domain, want) {
				targets = append(targets, idx)
				break
			}
		}
		if len(targets) == 0 {
			targets = append(targets, IndexerRecord{
				IndexerID: want,
				Name:      want,
				SiteName:  defaultPluginName + "-" + want,
				Domain:    domainPrefix + strings.ToLower(want),
			})
		}
	} else {
		for _, idx := range indexers {
			if supportsMediaType(idx.Categories, mtype, cfg.MusicEnabled) {
				targets = append(targets, idx)
			}
		}
	}
	if len(targets) == 0 {
		return []TorrentItem{}, nil
	}
	return cli.Search(ctx, keyword, targets, mtype, cfg.MusicEnabled, page, isBrowse)
}

func (p *JackettPlugin) resolveEffectiveKeyword(ctx context.Context, host *pluginsdk.HostClient, raw string) (string, string) {
	if IsIMDBID(raw) || IsEnglishKeyword(raw) || host == nil {
		return raw, ""
	}
	rec, err := host.RecognizeMedia(ctx, pluginsdk.MediaRecognizeRequest{Title: raw, IsFile: false})
	if err != nil || rec == nil {
		return raw, ""
	}
	if strings.TrimSpace(rec.EnTitle) != "" {
		return strings.TrimSpace(rec.EnTitle), "NeoLex v2 已自动提取英文标题: " + strings.TrimSpace(rec.EnTitle)
	}
	if strings.TrimSpace(rec.IMDBID) != "" {
		imdb := FormatIMDBID(rec.IMDBID)
		return imdb, "NeoLex v2 已自动提取 IMDb ID: " + imdb
	}
	return raw, ""
}

func (p *JackettPlugin) enrichWithNeoLex(ctx context.Context, host *pluginsdk.HostClient, items []TorrentItem) int {
	if host == nil || len(items) == 0 {
		return 0
	}
	limit := min(len(items), maxNeoLexEnrich)
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var mu sync.Mutex
	enriched := 0

	for i := 0; i < limit; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			rec, err := host.RecognizeMedia(ctx, pluginsdk.MediaRecognizeRequest{
				Title:  items[idx].Title,
				IsFile: false,
			})
			if err != nil || rec == nil {
				return
			}
			items[idx].NeoLex = &NeoLexInfo{
				Title:        rec.Title,
				EnTitle:      rec.EnTitle,
				Year:         rec.Year,
				Type:         rec.Type,
				Season:       rec.Season,
				Episode:      rec.Episode,
				Resolution:   rec.Resolution,
				VideoCodec:   rec.VideoCodec,
				AudioCodec:   rec.AudioCodec,
				ReleaseGroup: rec.ReleaseGroup,
				TMDBID:       rec.TMDBID,
				IMDBID:       rec.IMDBID,
			}
			mu.Lock()
			enriched++
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	return enriched
}

func (p *JackettPlugin) rebuildClientLocked() {
	if ValidateHost(p.cfg.Host) == "" && p.cfg.APIKey != "" {
		p.client = NewJackettClient(p.cfg.Host, p.cfg.APIKey, p.cfg.Proxy)
	} else {
		p.client = nil
	}
}

func (p *JackettPlugin) snapshotIndexers() []IndexerRecord {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]IndexerRecord, len(p.indexers))
	copy(out, p.indexers)
	return out
}

func (p *JackettPlugin) log(level, msg string, secrets ...string) {
	if p.logs == nil {
		return
	}
	p.mu.RLock()
	key := p.cfg.APIKey
	p.mu.RUnlock()
	allSecrets := append([]string{key}, secrets...)
	p.logs.Append(level, msg, allSecrets...)
}

func buildMatrixRows(indexers []IndexerRecord, syncedMap map[string]pluginsdk.SiteSummary, musicEnabled bool) ([]IndexerMatrixRow, int, map[string]int) {
	rows := make([]IndexerMatrixRow, 0, len(indexers))
	syncedCount := 0
	catCounts := map[string]int{"movie": 0, "tv": 0, "music": 0}

	for _, idx := range indexers {
		var cats []string
		for _, c := range idx.Categories {
			if c == "music" && !musicEnabled {
				continue
			}
			cats = append(cats, c)
			catCounts[c]++
		}
		if len(cats) == 0 {
			continue
		}
		cp := idx
		cp.Categories = cats
		dom := NormalizeDomain(idx.Domain)
		site, ok := syncedMap[dom]
		row := IndexerMatrixRow{
			IndexerRecord: cp,
			Synced:        ok,
		}
		if ok {
			syncedCount++
			row.SiteID = site.ID
			active := site.Enabled
			row.SiteActive = &active
		}
		rows = append(rows, row)
	}
	return rows, syncedCount, catCounts
}

func countPrivacies(indexers []IndexerRecord) (priv int, semi int) {
	for _, idx := range indexers {
		if strings.EqualFold(idx.Privacy, "semiprivate") {
			semi++
		} else {
			priv++
		}
	}
	return priv, semi
}

func supportsMediaType(cats []string, mtype string, musicEnabled bool) bool {
	if len(cats) == 0 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(mtype)) {
	case "":
		return true
	case "movie", "电影":
		return containsString(cats, "movie")
	case "tv", "电视剧", "剧集":
		return containsString(cats, "tv")
	case "music", "音乐":
		return musicEnabled && containsString(cats, "music")
	default:
		return true
	}
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func parseConfigMap(raw map[string]any, base PluginConfig) PluginConfig {
	out := base
	if raw == nil {
		return out
	}
	if v, ok := raw["enabled"]; ok {
		out.Enabled = toBoolAny(v, out.Enabled)
	}
	if v, ok := raw["host"]; ok {
		out.Host = strings.TrimRight(strings.TrimSpace(toStringAny(v)), "/")
	}
	if v, ok := raw["api_key"]; ok {
		out.APIKey = strings.TrimSpace(toStringAny(v))
	}
	if v, ok := raw["proxy"]; ok {
		out.Proxy = toBoolAny(v, out.Proxy)
	}
	if v, ok := raw["cron"]; ok {
		if s := strings.TrimSpace(toStringAny(v)); s != "" {
			out.Cron = s
		}
	}
	if v, ok := raw["music_enabled"]; ok {
		out.MusicEnabled = toBoolAny(v, out.MusicEnabled)
	}
	if out.Cron == "" {
		out.Cron = defaultCronExpr
	}
	return out
}

func extractWorkflowParams(req *pluginsdk.ActionRequest) map[string]any {
	var envelope map[string]any
	_ = req.DecodeJSON(&envelope)
	if envelope == nil {
		return map[string]any{}
	}
	if inner, ok := envelope["params"].(map[string]any); ok {
		return inner
	}
	return envelope
}

func isAdminRequest(req *pluginsdk.ActionRequest) bool {
	if req == nil {
		return false
	}
	if req.IsSuperuser {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(req.Role), "admin") {
		return true
	}
	return strings.TrimSpace(req.Role) == ""
}

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "****"
	}
	return s[:2] + strings.Repeat("*", len(s)-4) + s[len(s)-2:]
}

func isMaskedPlaceholder(incoming, current string) bool {
	if incoming == "***" || incoming == "******" || incoming == "****" {
		return true
	}
	if current != "" && incoming == maskSecret(current) {
		return true
	}
	return false
}

func validateCronFields(expr string) string {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return "Cron 表达式必须为 5 段标准格式（如 0 */12 * * *）"
	}
	return ""
}

func writeActionResponse(w http.ResponseWriter, resp *pluginsdk.ActionResponse) {
	if resp == nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"success":false,"message":"动作未找到"}`))
		return
	}
	ct := resp.ContentType
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	code := resp.StatusCode
	if code == 0 {
		code = http.StatusOK
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(code)
	_, _ = w.Write(resp.Body)
}

func nonEmptyString(s, fallback string) string {
	if strings.TrimSpace(s) != "" {
		return s
	}
	return fallback
}

func toStringAny(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

func toBoolAny(v any, fallback bool) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		s := strings.ToLower(strings.TrimSpace(b))
		if s == "true" || s == "1" || s == "yes" {
			return true
		}
		if s == "false" || s == "0" || s == "no" {
			return false
		}
	case float64:
		return b != 0
	case int:
		return b != 0
	}
	return fallback
}

func toIntAny(v any, fallback int) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return i
		}
	}
	return fallback
}
