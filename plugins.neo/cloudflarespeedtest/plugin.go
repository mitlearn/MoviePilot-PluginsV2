package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID          = "CloudflareSpeedTest"
	defaultPluginName = "Cloudflare IP优选"
	pluginVersion     = "1.0.0"
	defaultCronExpr   = "0 4 * * *"

	kvKeyResultsV4   = "results_v4"
	kvKeyResultsV6   = "results_v6"
	kvKeyHistory     = "history"
	kvKeyBinaryMeta  = "binary_meta"
	kvKeyLastApplied = "last_applied_at"
	kvKeyProbeCache  = "probe_cache"

	maxLogEntries     = 120
	maxHistoryEntries = 20
	maxStoredResults  = 50
)

// PluginConfig holds the locked canonical persisted configuration for CloudflareSpeedTest.
type PluginConfig struct {
	Enabled             bool     `json:"enabled"`
	Cron                string   `json:"cron"`
	Notify              bool     `json:"notify"`
	SelectedSiteIDs     []int64  `json:"selected_site_ids"`
	SelectedSiteDomains []string `json:"selected_site_domains"`
	ExtraDomains        []string `json:"extra_domains"`
	AutoUpdateHosts     bool     `json:"auto_update_hosts"`
	HostsPath           string   `json:"hosts_path"`
	IPMode              string   `json:"ip_mode"`
	CurrentIPv4         string   `json:"current_ipv4"`
	CurrentIPv6         string   `json:"current_ipv6"`
	DisableDownload     bool     `json:"disable_download"`
	TestThreads         int      `json:"test_threads"`
	PingTimes           int      `json:"ping_times"`
	DownloadCount       int      `json:"download_count"`
	DownloadTime        int      `json:"download_time"`
	TestPort            int      `json:"test_port"`
	TestURL             string   `json:"test_url"`
	HTTPing             bool     `json:"httping"`
	CFColo              string   `json:"cf_colo"`
	MaxLatencyMS        int      `json:"max_latency_ms"`
	MaxLossRate         float64  `json:"max_loss_rate"`
	MinSpeedMBS         float64  `json:"min_speed_mbs"`
	AllIP               bool     `json:"all_ip"`
	TimeoutSeconds      int      `json:"timeout_seconds"`
	AdditionalArgs      string   `json:"additional_args"`
	DownloadGitHubProxy string   `json:"download_github_proxy"`
	DownloadProxyHost   string   `json:"download_proxy_host"`
}

// DefaultPluginConfig returns defaults matching the locked Phase 2 schema.
func DefaultPluginConfig() PluginConfig {
	return PluginConfig{
		Enabled:             false,
		Cron:                defaultCronExpr,
		Notify:              true,
		SelectedSiteIDs:     []int64{},
		SelectedSiteDomains: []string{},
		ExtraDomains:        []string{},
		AutoUpdateHosts:     true,
		HostsPath:           "",
		IPMode:              "ipv4",
		CurrentIPv4:         "",
		CurrentIPv6:         "",
		DisableDownload:     false,
		TestThreads:         200,
		PingTimes:           4,
		DownloadCount:       5,
		DownloadTime:        10,
		TestPort:            443,
		TestURL:             "",
		HTTPing:             false,
		CFColo:              "",
		MaxLatencyMS:        300,
		MaxLossRate:         0.25,
		MinSpeedMBS:         0,
		AllIP:               false,
		TimeoutSeconds:      180,
		AdditionalArgs:      "",
	}
}

// LogEntry represents one sanitized log line in the circular buffer.
type LogEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Line      string `json:"line"`
}

// LogRingBuffer is a thread-safe circular buffer of up to 120 sanitized entries.
type LogRingBuffer struct {
	mu      sync.RWMutex
	entries []LogEntry
	cap     int
}

// NewLogRingBuffer constructs a ring buffer with capacity maxLen.
func NewLogRingBuffer(maxLen int) *LogRingBuffer {
	if maxLen <= 0 {
		maxLen = maxLogEntries
	}
	return &LogRingBuffer{
		entries: make([]LogEntry, 0, maxLen),
		cap:     maxLen,
	}
}

// Append sanitizes msg, stores it in the ring buffer, and emits to NeoLog stdout.
func (b *LogRingBuffer) Append(level, msg string, secrets ...string) {
	clean := SanitizeText(strings.TrimSpace(msg), secrets...)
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

// TaskState tracks live async/sync speedtest or binary-update progress for 2s UI polling.
type TaskState struct {
	Running    bool   `json:"running"`
	Kind       string `json:"kind"`
	RunID      string `json:"run_id"`
	Phase      string `json:"phase"`
	PhaseLabel string `json:"phase_label"`
	StartedAt  string `json:"started_at"`
	ElapsedSec int    `json:"elapsed_sec"`
	IPMode     string `json:"ip_mode"`
	LastError  string `json:"last_error"`
}

// RunHistoryEntry records one completed/failed/cancelled speedtest execution.
type RunHistoryEntry struct {
	ID            string  `json:"id"`
	StartedAt     string  `json:"started_at"`
	FinishedAt    string  `json:"finished_at"`
	DurationMS    int64   `json:"duration_ms"`
	Trigger       string  `json:"trigger"`
	IPMode        string  `json:"ip_mode"`
	BestIPv4      string  `json:"best_ipv4"`
	BestIPv6      string  `json:"best_ipv6"`
	BestLatencyMS float64 `json:"best_latency_ms"`
	BestSpeedMBS  float64 `json:"best_speed_mbs"`
	DomainsCount  int     `json:"domains_count"`
	HostsApplied  bool    `json:"hosts_applied"`
	Status        string  `json:"status"`
	Error         string  `json:"error,omitempty"`
}

// SiteBindingItem represents one Neo site enriched with canonical host, sync state, and CF probe cache.
type SiteBindingItem struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Domain        string `json:"domain"`
	Host          string `json:"host"`
	HostValid     bool   `json:"host_valid"`
	InvalidReason string `json:"invalid_reason"`
	Enabled       bool   `json:"enabled"`
	Public        bool   `json:"public"`
	RSS           bool   `json:"rss"`
	Selected      bool   `json:"selected"`
	HostsStatus   string `json:"hosts_status"`
	AppliedIPv4   string `json:"applied_ipv4"`
	AppliedIPv6   string `json:"applied_ipv6"`
	CFDetected    *bool  `json:"cf_detected"`
	CFServer      string `json:"cf_server"`
	CFCheckedAt   string `json:"cf_checked_at"`
}

// SitesResponseData matches the locked GET /sites payload.
type SitesResponseData struct {
	SiteSourceOK    bool              `json:"site_source_ok"`
	SiteSourceError string            `json:"site_source_error"`
	Total           int               `json:"total"`
	EnabledCount    int               `json:"enabled_count"`
	SelectedCount   int               `json:"selected_count"`
	OrphanedSiteIDs []int64           `json:"orphaned_site_ids"`
	OrphanedDomains []string          `json:"orphaned_domains"`
	ExtraDomains    []string          `json:"extra_domains"`
	Sites           []SiteBindingItem `json:"sites"`
}

// ActiveIPSnapshot summarizes active preferred IPv4/IPv6 and their matched metrics.
type ActiveIPSnapshot struct {
	PrimaryIP   string       `json:"primary_ip"`
	IPv4        string       `json:"ipv4"`
	IPv6        string       `json:"ipv6"`
	IPv4Metrics *SpeedResult `json:"ipv4_metrics"`
	IPv6Metrics *SpeedResult `json:"ipv6_metrics"`
}

// SpeedtestRunOptions configures an ad-hoc/cron/workflow speedtest invocation.
type SpeedtestRunOptions struct {
	Trigger         string
	IPMode          string
	ApplyHosts      *bool
	DisableDownload *bool
}

// SpeedtestRunResult is returned by synchronous speedtest execution.
type SpeedtestRunResult struct {
	RunID        string          `json:"run_id"`
	IPMode       string          `json:"ip_mode"`
	BestIPv4     string          `json:"best_ipv4"`
	BestIPv6     string          `json:"best_ipv6"`
	ResultsV4    []SpeedResult   `json:"results_v4"`
	ResultsV6    []SpeedResult   `json:"results_v6"`
	HostsApplied bool            `json:"hosts_applied"`
	DomainsCount int             `json:"domains_count"`
	Hosts        HostsStatus     `json:"hosts"`
	HistoryEntry RunHistoryEntry `json:"last_run"`
}

// CFSTPlugin implements Plugin API v1 for CloudflareSpeedTest.
type CFSTPlugin struct {
	mu            sync.RWMutex
	host          *pluginsdk.HostClient
	cfg           PluginConfig
	dataDir       string
	asset         PlatformAsset
	binaryMeta    BinaryMeta
	resultsV4     []SpeedResult
	resultsV6     []SpeedResult
	history       []RunHistoryEntry
	lastAppliedAt string
	probeCache    map[int64]SiteProbeResult
	cachedSites   []pluginsdk.SiteSummary
	sitesLoaded   bool
	sitesErr      string
	logs          *LogRingBuffer

	// Single-flight task control
	taskMu        sync.Mutex
	task          TaskState
	taskStartedAt time.Time
	taskCancel    context.CancelFunc
	bgCtx         context.Context
	bgCancel      context.CancelFunc
	bgWG          sync.WaitGroup

	// Overridable seams for deterministic offline unit tests
	releaseAPIURL   string
	downloadBaseURL string
	siteListFn      func(ctx context.Context) ([]pluginsdk.SiteSummary, error)
	probeFn         func(ctx context.Context, targets []SiteBindingItem) []SiteProbeResult
	runBinaryFn     func(ctx context.Context, binPath, workDir string, args []string, timeout time.Duration) (string, error)
	notifyFn        func(ctx context.Context, title, text string) error
}

var (
	_ pluginsdk.Plugin              = (*CFSTPlugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*CFSTPlugin)(nil)
	_ pluginsdk.CronPlugin          = (*CFSTPlugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*CFSTPlugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*CFSTPlugin)(nil)
)

// NewCFSTPlugin constructs a CFSTPlugin with locked defaults and platform asset mapping.
func NewCFSTPlugin() *CFSTPlugin {
	asset, err := ResolvePlatformAsset(runtime.GOOS, runtime.GOARCH, DetectLinuxARMVariant())
	if err != nil {
		asset = PlatformAsset{
			OSArch:           runtime.GOOS + "/" + runtime.GOARCH,
			AssetName:        "cfst_linux_amd64.tar.gz",
			ArchiveType:      "tar.gz",
			BinaryName:       cfstBinaryName,
			LegacyBinaryName: cfstLegacyBinaryName,
		}
	}
	return &CFSTPlugin{
		cfg:             DefaultPluginConfig(),
		asset:           asset,
		resultsV4:       []SpeedResult{},
		resultsV6:       []SpeedResult{},
		history:         []RunHistoryEntry{},
		probeCache:      make(map[int64]SiteProbeResult),
		logs:            NewLogRingBuffer(maxLogEntries),
		task:            TaskState{Phase: "idle", PhaseLabel: "空闲", IPMode: "ipv4"},
		releaseAPIURL:   defaultCFSTLatestAPIURL,
		downloadBaseURL: defaultCFSTDownloadBase,
	}
}

// Manifest loads manifest.yaml from plugin dir or falls back to compiled metadata.
func (p *CFSTPlugin) Manifest() pluginsdk.Manifest {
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
		Binary:           "./cloudflarespeedtest",
		Permissions: []string{
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermSiteRead,
			pluginsdk.PermMetadataRead,
			pluginsdk.PermNotifySend,
		},
		Exports: []string{"run_speedtest", "get_best_ips", "apply_hosts"},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      4,
			MaxConcurrency: 4,
		},
		CronJobs: []pluginsdk.CronJobSpec{
			{ID: "speedtest", Name: "定时 Cloudflare IP 优选", Expr: defaultCronExpr},
		},
		UI: pluginsdk.UISpec{
			Mode: pluginsdk.RenderModeJSONSchema,
		},
	}
	m.Normalize()
	return m
}

// Init loads persisted config, resolves persistent DataDir, restores KV caches, and registers cron.
func (p *CFSTPlugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	cfg := parseConfigMap(req.Config, DefaultPluginConfig())
	dataDir := ResolvePluginDataDir(req.DataDir, req.TempDir)

	p.mu.Lock()
	if p.bgCancel != nil {
		p.bgCancel()
		p.bgCancel = nil
	}
	p.host = host
	p.cfg = cfg
	p.dataDir = dataDir
	p.bgCtx, p.bgCancel = context.WithCancel(context.Background())
	p.mu.Unlock()

	p.taskMu.Lock()
	p.task = TaskState{Phase: "idle", PhaseLabel: "空闲", IPMode: cfg.IPMode}
	p.taskMu.Unlock()

	p.log("INFO", fmt.Sprintf("UDS 握手完成 api_version=1 data_dir=%s arch=%s", dataDir, p.asset.OSArch))

	if host != nil {
		var savedV4 []SpeedResult
		if found, err := host.KVGet(ctx, kvKeyResultsV4, &savedV4); err == nil && found && len(savedV4) > 0 {
			p.mu.Lock()
			p.resultsV4 = markActiveResult(savedV4, cfg.CurrentIPv4)
			p.mu.Unlock()
		}
		var savedV6 []SpeedResult
		if found, err := host.KVGet(ctx, kvKeyResultsV6, &savedV6); err == nil && found && len(savedV6) > 0 {
			p.mu.Lock()
			p.resultsV6 = markActiveResult(savedV6, cfg.CurrentIPv6)
			p.mu.Unlock()
		}
		var savedHist []RunHistoryEntry
		if found, err := host.KVGet(ctx, kvKeyHistory, &savedHist); err == nil && found && len(savedHist) > 0 {
			p.mu.Lock()
			p.history = savedHist
			p.mu.Unlock()
		}
		var savedBin BinaryMeta
		if found, err := host.KVGet(ctx, kvKeyBinaryMeta, &savedBin); err == nil && found {
			p.mu.Lock()
			p.binaryMeta = savedBin
			p.mu.Unlock()
		}
		var savedApplied string
		if found, err := host.KVGet(ctx, kvKeyLastApplied, &savedApplied); err == nil && found {
			p.mu.Lock()
			p.lastAppliedAt = savedApplied
			p.mu.Unlock()
		}
		var savedProbes map[int64]SiteProbeResult
		if found, err := host.KVGet(ctx, kvKeyProbeCache, &savedProbes); err == nil && found && savedProbes != nil {
			p.mu.Lock()
			p.probeCache = savedProbes
			p.mu.Unlock()
		}
	}

	// Priority guarantee for Docker-internal /etc/hosts:
	// when a container restarts/recreates without an external bind-mounted hosts file,
	// Docker resets /etc/hosts; automatically reconcile saved preferred IPs on startup.
	p.scheduleStartupHostsReconcile()

	return &pluginsdk.InitResponse{
		OK:       true,
		Enabled:  cfg.Enabled,
		CronJobs: p.activeCronJobs(),
	}, nil
}

func (p *CFSTPlugin) scheduleStartupHostsReconcile() {
	p.mu.RLock()
	cfg := p.cfg
	bgCtx := p.bgCtx
	p.mu.RUnlock()

	if !cfg.Enabled || !cfg.AutoUpdateHosts || bgCtx == nil {
		return
	}
	v4, v6 := EffectiveApplyIPs(cfg.IPMode, cfg.CurrentIPv4, cfg.CurrentIPv6)
	if v4 == "" && v6 == "" {
		return
	}
	if len(cfg.SelectedSiteIDs) == 0 && len(cfg.SelectedSiteDomains) == 0 && len(cfg.ExtraDomains) == 0 {
		return
	}

	p.bgWG.Add(1)
	go func() {
		defer p.bgWG.Done()
		select {
		case <-bgCtx.Done():
			return
		case <-time.After(1500 * time.Millisecond):
		}
		p.reconcileDockerHostsOnce(bgCtx)
	}()
}

// reconcileDockerHostsOnce re-applies persisted preferred IPs into /etc/hosts when writable and out of sync
// (e.g. after Docker container restart/recreate resets container-internal /etc/hosts).
func (p *CFSTPlugin) reconcileDockerHostsOnce(ctx context.Context) bool {
	p.mu.RLock()
	cfg := p.cfg
	dataDir := p.dataDir
	lastApplied := p.lastAppliedAt
	p.mu.RUnlock()

	if !cfg.Enabled || !cfg.AutoUpdateHosts {
		return false
	}
	v4, v6 := EffectiveApplyIPs(cfg.IPMode, cfg.CurrentIPv4, cfg.CurrentIPv6)
	if v4 == "" && v6 == "" {
		return false
	}
	domains := p.resolveTargetDomains(ctx, false)
	if len(domains) == 0 {
		return false
	}
	hostsStatus, _, _ := InspectHosts(cfg.HostsPath, dataDir, cfg.IPMode, cfg.CurrentIPv4, cfg.CurrentIPv6, domains, lastApplied)
	if !hostsStatus.Writable || hostsStatus.InSync {
		return false
	}
	appliedAt, err := ApplyManagedHosts(cfg.HostsPath, dataDir, cfg.IPMode, cfg.CurrentIPv4, cfg.CurrentIPv6, domains)
	if err != nil {
		p.log("WARN", "启动自检回写容器 Hosts 失败: "+err.Error())
		return false
	}
	p.setLastAppliedAt(ctx, appliedAt)
	p.log("INFO", fmt.Sprintf("启动自检：检测到 %s 托管区块缺失或已重置，已自动回写优选 IP 至 %d 个域名 (ipv4=%s ipv6=%s)", hostsStatus.Path, len(domains), v4, v6))
	return true
}

func (p *CFSTPlugin) resolveProxy(ctx context.Context) ResolvedProxy {
	p.mu.RLock()
	hostClient := p.host
	ghFallback := p.cfg.DownloadGitHubProxy
	proxyFallback := p.cfg.DownloadProxyHost
	p.mu.RUnlock()
	return ResolveProxyWithFallback(ctx, hostClient, ghFallback, proxyFallback)
}

func (p *CFSTPlugin) allSecretValues() []string {
	secrets := envProxySecrets()
	p.mu.RLock()
	gh := strings.TrimSpace(p.cfg.DownloadGitHubProxy)
	ph := strings.TrimSpace(p.cfg.DownloadProxyHost)
	p.mu.RUnlock()
	if gh != "" {
		secrets = append(secrets, gh)
	}
	if ph != "" {
		secrets = append(secrets, ph)
	}
	return secrets
}

// Stop cancels any active speedtest or binary download cleanly and waits for goroutines.
func (p *CFSTPlugin) Stop(_ context.Context) error {
	p.taskMu.Lock()
	taskCancel := p.taskCancel
	p.taskCancel = nil
	p.taskMu.Unlock()
	if taskCancel != nil {
		taskCancel()
	}

	p.mu.Lock()
	bgCancel := p.bgCancel
	p.bgCancel = nil
	p.mu.Unlock()
	if bgCancel != nil {
		bgCancel()
	}

	p.bgWG.Wait()
	p.log("INFO", "插件已停止")
	return nil
}

// RuntimeStatus reports live enabled state and dynamic cron schedule to Neo host.
func (p *CFSTPlugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	return enabled, nil, p.activeCronJobs()
}

func (p *CFSTPlugin) activeCronJobs() []pluginsdk.CronJobSpec {
	p.mu.RLock()
	expr := strings.TrimSpace(p.cfg.Cron)
	p.mu.RUnlock()
	if validateCronFields(expr) != "" {
		expr = defaultCronExpr
	}
	return []pluginsdk.CronJobSpec{
		{ID: "speedtest", Name: "定时 Cloudflare IP 优选", Expr: expr},
	}
}

// OnCron executes the scheduled speedtest job when enabled and not already busy.
func (p *CFSTPlugin) OnCron(ctx context.Context, jobID string) error {
	if jobID != "speedtest" {
		return nil
	}
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	if !enabled {
		return nil
	}
	if p.isTaskRunning() {
		p.log("WARN", "定时任务跳过：已有优选或更新任务正在运行")
		return nil
	}
	_, err := p.executeSpeedtestSync(ctx, SpeedtestRunOptions{Trigger: "cron"})
	return err
}

// UISchema provides the native MoviePilot-Neo declarative 3-tab workbench schema.
func (p *CFSTPlugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	p.mu.RLock()
	cfg := p.cfg
	dataDir := p.dataDir
	asset := p.asset
	binMeta := p.binaryMeta
	resV4 := append([]SpeedResult(nil), p.resultsV4...)
	resV6 := append([]SpeedResult(nil), p.resultsV6...)
	hist := append([]RunHistoryEntry(nil), p.history...)
	p.mu.RUnlock()

	task := p.snapshotTask()
	sitesData, hostsStatus, domains := p.buildSitesData(ctx, false)
	bin := InspectBinary(dataDir, binMeta, asset)
	rp := p.resolveProxy(ctx)
	active := buildActiveIPSnapshot(cfg, resV4, resV6)

	modeLabel := ipModeLabel(cfg.IPMode)

	// Primary metrics aligned with current IP mode.
	primaryMetrics := active.IPv4Metrics
	if cfg.IPMode == "ipv6" {
		if active.IPv6Metrics != nil {
			primaryMetrics = active.IPv6Metrics
		}
	} else if primaryMetrics == nil {
		primaryMetrics = active.IPv6Metrics
	}

	// KPI 1: 当前优选 IP
	bestVal := nonEmptyString(active.PrimaryIP, "未测速")
	bestTone := "neutral"
	bestHint := "点击顶部「立即测速」获取最优 Cloudflare IP"
	if active.PrimaryIP != "" {
		bestTone = "success"
		var parts []string
		if cfg.IPMode == "dual" && active.IPv6 != "" && active.PrimaryIP != active.IPv6 {
			parts = append(parts, "IPv6: "+active.IPv6)
		}
		if primaryMetrics != nil && strings.TrimSpace(primaryMetrics.Colo) != "" {
			parts = append(parts, "地区 "+primaryMetrics.Colo)
		}
		if len(hist) > 0 && strings.TrimSpace(hist[0].FinishedAt) != "" {
			parts = append(parts, "最近 "+hist[0].FinishedAt)
		}
		if len(parts) == 0 {
			bestHint = "模式：" + modeLabel
		} else {
			bestHint = strings.Join(parts, " · ")
		}
	}

	// KPI 2: 延迟与下载速度
	metricVal := "—"
	metricTone := "neutral"
	metricHint := fmt.Sprintf("暂无测速指标 · 候选 IPv4 %d / IPv6 %d", len(resV4), len(resV6))
	if primaryMetrics != nil {
		metricTone = "info"
		if cfg.DisableDownload || primaryMetrics.SpeedMBS <= 0 {
			metricVal = fmt.Sprintf("%.1f ms", primaryMetrics.LatencyMS)
			metricHint = fmt.Sprintf("仅测延迟 (-dd) · 丢包 %.1f%% · 候选 IPv4 %d / IPv6 %d", primaryMetrics.LossRate*100, len(resV4), len(resV6))
		} else {
			metricVal = fmt.Sprintf("%.2f MB/s", primaryMetrics.SpeedMBS)
			metricHint = fmt.Sprintf("延迟 %.1f ms · 丢包 %.1f%% · 候选 IPv4 %d / IPv6 %d", primaryMetrics.LatencyMS, primaryMetrics.LossRate*100, len(resV4), len(resV6))
		}
	}

	// KPI 3: 托管 Hosts 域名
	hostsVal := fmt.Sprintf("%d / %d", hostsStatus.MappedDomainCount, hostsStatus.TargetDomainCount)
	hostsTone := "neutral"
	if !hostsStatus.Writable {
		hostsVal = "只读受限"
		hostsTone = "danger"
	} else if hostsStatus.ManagedActive && hostsStatus.InSync {
		hostsTone = "success"
	} else if hostsStatus.TargetDomainCount > 0 && !hostsStatus.InSync {
		hostsTone = "warning"
	}
	hostsHint := fmt.Sprintf("站点 %d · 额外 %d · %s", sitesData.SelectedCount, len(cfg.ExtraDomains), hostsStatus.Path)

	// KPI 4: CFST 核心与下载路由
	binVal := "未安装"
	binUnit := bin.OSArch
	binTone := "warning"
	if bin.Installed {
		binVal = nonEmptyString(bin.Version, "已安装")
		if bin.UpdateAvailable && bin.LatestVersion != "" {
			binUnit = "可更新 " + bin.LatestVersion
			binTone = "info"
		} else {
			binTone = "success"
		}
	}

	// HeaderActions
	var headerActions []pluginsdk.UIActionButton
	if task.Running {
		headerActions = []pluginsdk.UIActionButton{
			{
				ID:           "cancel_task",
				Label:        "取消当前任务",
				Variant:      "danger",
				Action:       "/speedtest/cancel",
				Method:       http.MethodPost,
				Payload:      map[string]any{"source": "ui"},
				RefreshAfter: true,
			},
			{
				ID:           "refresh_progress",
				Label:        "刷新进度",
				Variant:      "secondary",
				Action:       "/status",
				Method:       http.MethodGet,
				RefreshAfter: true,
			},
		}
	} else {
		binBtnVariant := "secondary"
		if !bin.Installed || bin.UpdateAvailable {
			binBtnVariant = "tonal"
		}
		headerActions = []pluginsdk.UIActionButton{
			{
				ID:           "run_speedtest",
				Label:        "立即测速",
				Variant:      "primary",
				Action:       "/speedtest/run",
				Method:       http.MethodPost,
				Payload:      map[string]any{"async": true},
				RefreshAfter: true,
			},
			{
				ID:           "update_binary",
				Label:        "下载 / 更新 CFST",
				Variant:      binBtnVariant,
				Action:       "/binary/update",
				Method:       http.MethodPost,
				Payload:      map[string]any{"action": "install", "async": true},
				RefreshAfter: true,
			},
			{
				ID:           "apply_hosts",
				Label:        "重放最优 IP 到 Hosts",
				Variant:      "secondary",
				Action:       "/hosts/apply",
				Method:       http.MethodPost,
				Payload:      map[string]any{"source": "saved"},
				RefreshAfter: true,
			},
			{
				ID:           "refresh_status",
				Label:        "刷新状态",
				Variant:      "ghost",
				Action:       "/status",
				Method:       http.MethodGet,
				RefreshAfter: true,
			},
		}
	}

	// Tab 1: 测速总览 & 优选结果
	overviewSections := make([]pluginsdk.UISection, 0, 8)
	if task.Running {
		taskKindLabel := "Cloudflare IP 优选"
		if task.Kind == "binary_update" {
			taskKindLabel = "下载 / 更新 CFST 核心"
		}
		overviewSections = append(overviewSections, pluginsdk.UISection{
			ID:          "task_running_alert",
			Title:       fmt.Sprintf("后台任务运行中：%s · %s", taskKindLabel, nonEmptyString(task.PhaseLabel, task.Phase)),
			Description: fmt.Sprintf("任务 ID: %s · 协议栈: %s · 开始于 %s · 已运行 %ds。可点击顶部「刷新进度」更新实时状态与候选结果。", task.RunID, ipModeLabel(task.IPMode), task.StartedAt, task.ElapsedSec),
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "info",
		})
	} else if !bin.Installed {
		descParts := []string{
			fmt.Sprintf("目标平台：%s（资产 %s）", bin.OSArch, bin.AssetName),
			fmt.Sprintf("下载路由：%s", rp.Diagnostics.DownloadRouteSummary),
			fmt.Sprintf("数据目录：%s", nonEmptyString(bin.DataDir, "-")),
		}
		if strings.TrimSpace(bin.Error) != "" {
			descParts = append(descParts, "最近错误："+bin.Error)
		}
		descParts = append(descParts, "请点击顶部「下载 / 更新 CFST」自动拉取；若下载受阻或超时，请前往「测速与任务配置」标签页填写 GitHub 下载加速前缀或下载代理地址兜底后重试。")
		overviewSections = append(overviewSections, pluginsdk.UISection{
			ID:          "binary_missing_alert",
			Title:       "尚未安装 CloudflareSpeedTest (cfst) 核心二进制",
			Description: strings.Join(descParts, " · "),
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "warning",
		})
	}
	if !task.Running && strings.TrimSpace(task.LastError) != "" {
		overviewSections = append(overviewSections, pluginsdk.UISection{
			ID:          "task_last_error_alert",
			Title:       "最近一次任务执行异常",
			Description: task.LastError,
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "danger",
		})
	}

	// Quick-apply bar for top candidates
	if len(resV4) > 0 || len(resV6) > 0 {
		quickActions := make([]pluginsdk.UIActionButton, 0, 4)
		for i := 0; i < len(resV4) && i < 3; i++ {
			cand := resV4[i]
			variant := "secondary"
			if i == 0 && !cand.Active {
				variant = "tonal"
			}
			quickActions = append(quickActions, pluginsdk.UIActionButton{
				ID:           fmt.Sprintf("quick_apply_v4_%d", i+1),
				Label:        fmt.Sprintf("设为优选 IPv4 #%d (%s · %.1fms)", i+1, cand.IP, cand.LatencyMS),
				Variant:      variant,
				Action:       "/hosts/apply",
				Method:       http.MethodPost,
				Payload:      map[string]any{"ipv4": cand.IP},
				RefreshAfter: true,
			})
		}
		if len(resV6) > 0 {
			cand := resV6[0]
			quickActions = append(quickActions, pluginsdk.UIActionButton{
				ID:           "quick_apply_v6_1",
				Label:        fmt.Sprintf("设为优选 IPv6 #1 (%s)", cand.IP),
				Variant:      "secondary",
				Action:       "/hosts/apply",
				Method:       http.MethodPost,
				Payload:      map[string]any{"ipv6": cand.IP},
				RefreshAfter: true,
			})
		}
		overviewSections = append(overviewSections, pluginsdk.UISection{
			ID:      "quick_apply_bar",
			Kind:    pluginsdk.SectionKindActionBar,
			Actions: quickActions,
		})
	}

	candidateCols := []pluginsdk.UITableColumn{
		{Key: "rank", Label: "排名", Mono: true},
		{Key: "ip", Label: "IP 地址", Mono: true},
		{Key: "latency_ms", Label: "延迟 (ms)", Mono: true},
		{Key: "speed_mbs", Label: "速度 (MB/s)", Mono: true},
		{Key: "loss_rate", Label: "丢包率", Mono: true},
		{Key: "colo", Label: "地区码", Type: "badge"},
		{Key: "active", Label: "生效中", Type: "boolean"},
	}

	overviewSections = append(overviewSections, pluginsdk.UISection{
		ID:          "results_v4_table",
		Title:       "IPv4 优选候选排行",
		Description: "基于 XIU2/CloudflareSpeedTest (cfst) 测速结果排序，可通过上方快捷按钮一键切换生效 IP",
		Kind:        pluginsdk.SectionKindDataTable,
		DataAction:  "/status",
		DataPath:    "results_v4",
		EmptyText:   "暂无 IPv4 测速结果，请点击顶部「立即测速」",
		Columns:     candidateCols,
	})

	if cfg.IPMode == "ipv6" || cfg.IPMode == "dual" || len(resV6) > 0 {
		overviewSections = append(overviewSections, pluginsdk.UISection{
			ID:          "results_v6_table",
			Title:       "IPv6 优选候选排行",
			Description: "基于 ipv6.txt 独立测速生成的 IPv6 候选列表",
			Kind:        pluginsdk.SectionKindDataTable,
			DataAction:  "/status",
			DataPath:    "results_v6",
			EmptyText:   "暂无 IPv6 测速结果，请确认当前环境已具备 IPv6 连通性",
			Columns:     candidateCols,
		})
	}

	// Runtime & Proxy Diagnostics inline table
	binSummary := fmt.Sprintf("未安装 (%s · %s)", bin.OSArch, bin.AssetName)
	if bin.Installed {
		shaState := "未校验"
		if bin.SHA256Verified {
			shaState = "已通过"
		}
		binSummary = fmt.Sprintf("%s %s (%s · SHA-256 %s)", nonEmptyString(bin.Name, "cfst"), nonEmptyString(bin.Version, "已安装"), bin.OSArch, shaState)
	}
	neoProxyState := "未启用"
	if rp.Diagnostics.NeoHostProxyEnabled {
		neoProxyState = "已启用"
	}
	diagRows := []map[string]any{
		{"item": "CFST 核心与 SHA-256 校验", "value": binSummary},
		{"item": "CFST 二进制路径", "value": nonEmptyString(bin.BinaryPath, "未安装（数据目录："+nonEmptyString(bin.DataDir, "-")+"）")},
		{"item": "IP 地址库行数", "value": fmt.Sprintf("ip.txt: %d 行 · ipv6.txt: %d 行", bin.IPv4Lines, bin.IPv6Lines)},
		{"item": "Neo 全局代理 (metadata:read)", "value": neoProxyState},
		{"item": "GitHub API 路由", "value": nonEmptyString(rp.Diagnostics.APIRouteSummary, "直连 GitHub API")},
		{"item": "CFST 下载路由", "value": nonEmptyString(rp.Diagnostics.DownloadRouteSummary, "直连 GitHub Release")},
		{"item": "生效 github_proxy", "value": formatDiagValueWithSource(rp.Diagnostics.EffectiveGitHubProxy, rp.Diagnostics.GitHubProxySource)},
		{"item": "生效 proxy_host（已脱敏）", "value": formatDiagValueWithSource(rp.Diagnostics.EffectiveProxyHostMasked, rp.Diagnostics.ProxyHostSource)},
		{"item": "测速隔离策略", "value": "cfst 子进程剥离所有代理与 Token 环境变量，强制直连 Cloudflare 边缘节点测速"},
	}
	overviewSections = append(overviewSections,
		pluginsdk.UISection{
			ID:          "runtime_diagnostics_table",
			Title:       "运行环境与代理路由诊断",
			Description: "展示 CFST 二进制、下载路由与测速隔离策略（凭据均已脱敏）",
			Kind:        pluginsdk.SectionKindDataTable,
			Columns: []pluginsdk.UITableColumn{
				{Key: "item", Label: "配置项"},
				{Key: "value", Label: "当前状态", Mono: true},
			},
			Rows: diagRows,
		},
		pluginsdk.UISection{
			ID:          "run_history_table",
			Title:       "最近测速历史",
			Description: "保留最近 20 次手动、定时或工作流优选执行记录",
			Kind:        pluginsdk.SectionKindDataTable,
			DataAction:  "/status",
			DataPath:    "history",
			EmptyText:   "暂无历史测速记录",
			Columns: []pluginsdk.UITableColumn{
				{Key: "started_at", Label: "开始时间", Mono: true},
				{Key: "trigger", Label: "触发方式", Type: "badge"},
				{Key: "ip_mode", Label: "协议栈", Type: "badge"},
				{Key: "best_ipv4", Label: "优选 IPv4", Mono: true},
				{Key: "best_ipv6", Label: "优选 IPv6", Mono: true},
				{Key: "best_latency_ms", Label: "延迟 (ms)", Mono: true},
				{Key: "best_speed_mbs", Label: "速度 (MB/s)", Mono: true},
				{Key: "hosts_applied", Label: "已写 Hosts", Type: "boolean"},
				{Key: "status", Label: "状态", Type: "badge"},
				{Key: "error", Label: "说明"},
			},
		},
		pluginsdk.UISection{
			ID:          "recent_logs_table",
			Title:       "最近运行日志",
			Description: "插件内存环形缓冲最近日志（敏感凭据自动脱敏）",
			Kind:        pluginsdk.SectionKindDataTable,
			DataAction:  "/status",
			DataPath:    "logs",
			EmptyText:   "暂无插件运行日志",
			Columns: []pluginsdk.UITableColumn{
				{Key: "timestamp", Label: "时间", Mono: true},
				{Key: "level", Label: "级别", Type: "badge"},
				{Key: "message", Label: "日志内容"},
			},
		},
		pluginsdk.UISection{
			ID:       "live_logs",
			Title:    "实时日志流",
			Kind:     pluginsdk.SectionKindLogStream,
			LogScope: "plugin:" + pluginID,
		},
	)

	// Tab 2: 优选站点 & Hosts 映射
	sitesSections := make([]pluginsdk.UISection, 0, 8)
	if !hostsStatus.Writable {
		sitesSections = append(sitesSections, pluginsdk.UISection{
			ID:          "hosts_sync_alert",
			Title:       "目标 Hosts 文件只读受限，无法自动写入",
			Description: nonEmptyString(hostsStatus.Error, fmt.Sprintf("路径 %s 不可写，请参考下方受管 Hosts 与 Docker extra_hosts 预览手动配置。", hostsStatus.Path)),
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "danger",
		})
	} else if hostsStatus.TargetDomainCount > 0 && !hostsStatus.InSync {
		sitesSections = append(sitesSections, pluginsdk.UISection{
			ID:          "hosts_sync_alert",
			Title:       "受管 Hosts 与当前优选配置未同步",
			Description: fmt.Sprintf("目标文件 %s 当前已映射 %d / %d 个域名；点击下方「重放当前最优 IP 到 Hosts」或「立即测速并更新 Hosts」立即同步。", hostsStatus.Path, hostsStatus.MappedDomainCount, hostsStatus.TargetDomainCount),
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "warning",
		})
	} else if hostsStatus.ManagedActive && hostsStatus.InSync {
		if hostsStatus.InDocker && !hostsStatus.ExternalHostsMounted {
			sitesSections = append(sitesSections, pluginsdk.UISection{
				ID:          "hosts_sync_alert",
				Title:       fmt.Sprintf("已同步至 Docker 容器内部 Hosts 文件（%d 个域名）", hostsStatus.MappedDomainCount),
				Description: fmt.Sprintf("目标文件：%s · 最近应用：%s · 容器重启后启动自动回写优选 IP。", hostsStatus.Path, nonEmptyString(hostsStatus.LastAppliedAt, "已生效")),
				Kind:        pluginsdk.SectionKindAlert,
				Tone:        "success",
			})
		} else {
			sitesSections = append(sitesSections, pluginsdk.UISection{
				ID:          "hosts_sync_alert",
				Title:       fmt.Sprintf("受管 Hosts 已同步（%d 个域名）", hostsStatus.MappedDomainCount),
				Description: fmt.Sprintf("目标文件：%s · 最近应用：%s · 仅管理插件隔离区块，不影响其他系统 Hosts 条目。", hostsStatus.Path, nonEmptyString(hostsStatus.LastAppliedAt, "已生效")),
				Kind:        pluginsdk.SectionKindAlert,
				Tone:        "success",
			})
		}
	} else {
		sitesSections = append(sitesSections, pluginsdk.UISection{
			ID:          "hosts_sync_alert",
			Title:       "受管 Hosts 可写，尚未写入托管条目",
			Description: fmt.Sprintf("目标路径：%s。请在下方勾选加速站点或填写额外自定义域名并保存配置，随后点击测速或重放最优 IP。", hostsStatus.Path),
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "info",
		})
	}

	if hostsStatus.Writable && hostsStatus.InDocker && !hostsStatus.ExternalHostsMounted {
		sitesSections = append(sitesSections, pluginsdk.UISection{
			ID:          "docker_hosts_scope_alert",
			Title:       "Docker 容器内部 Hosts 作用域说明",
			Description: nonEmptyString(hostsStatus.ScopeNote, "当前运行于 Docker 容器内且未挂载外部宿主机 hosts：优选 IP 优先写入容器内部 /etc/hosts 立即对 MoviePilot 生效（容器重启后插件启动将自动回写）；如需同步至宿主机或其他容器，请挂载宿主机 hosts 或使用下方 Docker extra_hosts。"),
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "info",
		})
	} else if hostsStatus.ExternalHostsMounted && strings.TrimSpace(hostsStatus.ScopeNote) != "" {
		sitesSections = append(sitesSections, pluginsdk.UISection{
			ID:          "docker_hosts_scope_alert",
			Title:       "外部挂载 Hosts 检测",
			Description: hostsStatus.ScopeNote,
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "success",
		})
	}

	if !sitesData.SiteSourceOK {
		sitesSections = append(sitesSections, pluginsdk.UISection{
			ID:          "site_source_error_alert",
			Title:       "拉取 Neo 站点列表失败",
			Description: nonEmptyString(sitesData.SiteSourceError, "暂时无法从站点管理获取列表，已保留已保存站点域名快照与额外自定义域名。"),
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "warning",
		})
	}

	if len(sitesData.OrphanedSiteIDs) > 0 {
		orphanIDStrs := make([]string, len(sitesData.OrphanedSiteIDs))
		for i, id := range sitesData.OrphanedSiteIDs {
			orphanIDStrs[i] = strconv.FormatInt(id, 10)
		}
		orphanDesc := fmt.Sprintf("失效站点 ID：%s。", strings.Join(orphanIDStrs, ", "))
		if len(sitesData.OrphanedDomains) > 0 {
			orphanDesc += fmt.Sprintf("关联旧域名：%s。", strings.Join(sitesData.OrphanedDomains, ", "))
		}
		orphanDesc += "在下方重新保存站点绑定即可清理失效项。"
		sitesSections = append(sitesSections, pluginsdk.UISection{
			ID:          "orphaned_sites_alert",
			Title:       fmt.Sprintf("检测到 %d 个已删除的失效站点绑定", len(sitesData.OrphanedSiteIDs)),
			Description: orphanDesc,
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "warning",
		})
	}

	sitesSections = append(sitesSections, pluginsdk.UISection{
		ID:   "sites_action_bar",
		Kind: pluginsdk.SectionKindActionBar,
		Actions: []pluginsdk.UIActionButton{
			{
				ID:           "probe_sites",
				Label:        "检测 CF 站点",
				Variant:      "tonal",
				Action:       "/sites/probe",
				Method:       http.MethodPost,
				Payload:      map[string]any{"site_ids": []int64{}},
				RefreshAfter: true,
			},
			{
				ID:           "run_speedtest_apply",
				Label:        "立即测速并更新 Hosts",
				Variant:      "primary",
				Action:       "/speedtest/run",
				Method:       http.MethodPost,
				Payload:      map[string]any{"async": true, "apply_hosts": true},
				RefreshAfter: true,
			},
			{
				ID:           "replay_hosts",
				Label:        "重放当前最优 IP 到 Hosts",
				Variant:      "secondary",
				Action:       "/hosts/apply",
				Method:       http.MethodPost,
				Payload:      map[string]any{"source": "saved"},
				RefreshAfter: true,
			},
			{
				ID:             "restore_hosts",
				Label:          "恢复 Hosts 备份",
				Variant:        "secondary",
				Action:         "/hosts/restore",
				Method:         http.MethodPost,
				Payload:        map[string]any{"source": "ui"},
				ConfirmTitle:   "确认恢复 Hosts 备份",
				ConfirmMessage: "将从插件数据目录中最近的备份文件恢复目标 Hosts 文件，当前托管更改会被覆盖，是否继续？",
				RefreshAfter:   true,
			},
			{
				ID:             "clear_hosts",
				Label:          "清理托管 Hosts 条目",
				Variant:        "danger",
				Action:         "/hosts/clear",
				Method:         http.MethodPost,
				Payload:        map[string]any{"source": "ui"},
				ConfirmTitle:   "确认清理托管 Hosts 条目",
				ConfirmMessage: "仅删除插件 START/END 隔离区块内的优选条目，其余系统 Hosts 条目保持不变，是否继续？",
				RefreshAfter:   true,
			},
		},
	})

	siteOptions := make([]pluginsdk.UIOption, 0, len(sitesData.Sites))
	for _, s := range sitesData.Sites {
		if !s.HostValid {
			continue
		}
		label := fmt.Sprintf("%s (%s)", nonEmptyString(s.Name, s.Host), s.Host)
		if s.CFDetected != nil && *s.CFDetected {
			label += " [CF]"
		}
		if s.HostsStatus == "synced" {
			label += " [已同步]"
		}
		if !s.Enabled {
			label += " [停用]"
		}
		siteOptions = append(siteOptions, pluginsdk.UIOption{
			Label:       label,
			Value:       strconv.FormatInt(s.ID, 10),
			Description: s.Domain,
		})
	}
	selectedSiteDefault := make([]string, 0, len(cfg.SelectedSiteIDs))
	for _, id := range cfg.SelectedSiteIDs {
		selectedSiteDefault = append(selectedSiteDefault, strconv.FormatInt(id, 10))
	}
	siteSelectHelp := fmt.Sprintf("共 %d 个可绑定有效站点（已启用 %d 个）；可先点击上方「检测 CF 站点」标记使用 Cloudflare CDN 的站点。", len(siteOptions), sitesData.EnabledCount)
	if len(siteOptions) == 0 {
		siteSelectHelp = "当前未读取到有效可绑定的 Neo 站点，可先在下方填写额外自定义加速域名。"
	}

	sitesSections = append(sitesSections, pluginsdk.UISection{
		ID:           "cfst_sites_form",
		Title:        "加速站点与额外域名绑定",
		Description:  "选择需要写入优选 IP 的 Neo 站点及额外自定义域名，点击「保存配置」生效",
		Kind:         pluginsdk.SectionKindForm,
		DataAction:   "/config",
		SubmitAction: "/config",
		SubmitMethod: http.MethodPost,
		Fields: []pluginsdk.UIFormField{
			{
				Key:     "selected_site_ids",
				Label:   "选择加速站点（Neo 站点管理）",
				Type:    "multiselect",
				ColSpan: 2,
				Default: selectedSiteDefault,
				Options: siteOptions,
				Help:    siteSelectHelp,
			},
			{
				Key:         "extra_domains_text",
				Label:       "额外自定义域名",
				Type:        "textarea",
				ColSpan:     2,
				Placeholder: "api.themoviedb.org\nimage.tmdb.org\n# 支持井号注释",
				Default:     strings.Join(cfg.ExtraDomains, "\n"),
				Help:        "每行一个域名（也支持逗号、分号或空格分隔，自动忽略 # 注释并提取规范主机名）。不可填写 IP 地址或内部虚拟索引器域名。",
			},
		},
	})

	sitesSections = append(sitesSections, pluginsdk.UISection{
		ID:          "sites_detail_table",
		Title:       "Neo 站点托管状态明细",
		Description: "实时展示站点解析域名、Cloudflare 探测结果与受管 Hosts 生效 IP",
		Kind:        pluginsdk.SectionKindDataTable,
		DataAction:  "/sites",
		DataPath:    "sites",
		EmptyText:   "未读取到 Neo 站点列表，可在上方填写额外自定义域名",
		Columns: []pluginsdk.UITableColumn{
			{Key: "name", Label: "站点"},
			{Key: "host", Label: "解析域名", Mono: true},
			{Key: "enabled", Label: "启用", Type: "boolean"},
			{Key: "selected", Label: "已选加速", Type: "boolean"},
			{Key: "cf_detected", Label: "Cloudflare", Type: "boolean"},
			{Key: "hosts_status", Label: "Hosts 状态", Type: "badge"},
			{Key: "applied_ipv4", Label: "已生效 IPv4", Mono: true},
		},
	})

	previewEntries, _ := BuildManagedEntries(cfg.IPMode, cfg.CurrentIPv4, cfg.CurrentIPv6, domains)
	previewRows := make([]map[string]any, 0, len(previewEntries))
	for _, e := range previewEntries {
		previewRows = append(previewRows, map[string]any{
			"ip":                e.IP,
			"family":            e.Family,
			"domain":            e.Domain,
			"docker_extra_host": e.Domain + ":" + e.IP,
		})
	}
	previewEmpty := "尚未选择加速站点或填写额外自定义域名，保存绑定并完成测速后将在此生成预览。"
	if len(domains) > 0 {
		previewEmpty = fmt.Sprintf("已绑定 %d 个目标域名，当前模式（%s）尚无可用优选 IP，请点击顶部「立即测速」生成映射预览。", len(domains), modeLabel)
	}
	sitesSections = append(sitesSections, pluginsdk.UISection{
		ID:          "hosts_preview_table",
		Title:       "受管 Hosts 与 Docker extra_hosts 预览",
		Description: fmt.Sprintf("目标文件：%s · 协议栈：%s · 目标域名：%d 个（Hosts 只读时可直接复制 docker_extra_hosts 配置）", hostsStatus.Path, modeLabel, len(domains)),
		Kind:        pluginsdk.SectionKindDataTable,
		EmptyText:   previewEmpty,
		Columns: []pluginsdk.UITableColumn{
			{Key: "ip", Label: "优选 IP", Mono: true},
			{Key: "family", Label: "协议栈", Type: "badge"},
			{Key: "domain", Label: "目标域名", Mono: true},
			{Key: "docker_extra_host", Label: "Docker extra_hosts", Mono: true},
		},
		Rows: previewRows,
	})

	// Tab 3: 测速与任务配置
	configSection := pluginsdk.UISection{
		ID:           "cfst_config_form",
		Title:        "测速参数、定时调度与下载兜底配置",
		Description:  "所有配置保存后即时热生效；高级参数经安全白名单校验，下载代理凭据自动脱敏存储",
		Kind:         pluginsdk.SectionKindForm,
		DataAction:   "/config",
		SubmitAction: "/config",
		SubmitMethod: http.MethodPost,
		Fields: []pluginsdk.UIFormField{
			{
				Key:     "enabled",
				Label:   "启用插件与定时优选",
				Type:    "boolean",
				Default: cfg.Enabled,
				Help:    "开启后按 Cron 定时执行优选，并支持工作流动作调用",
			},
			{
				Key:     "auto_update_hosts",
				Label:   "测速后自动写入受管 Hosts",
				Type:    "boolean",
				Default: cfg.AutoUpdateHosts,
				Help:    "测速完成后自动更新隔离的受管 Hosts 区块（Docker 容器重启时也会自动回写）",
			},
			{
				Key:         "cron",
				Label:       "定时测速周期 (Cron)",
				Type:        "cron",
				Placeholder: defaultCronExpr,
				Default:     nonEmptyString(cfg.Cron, defaultCronExpr),
				Help:        "5 段标准 Cron 表达式，例如 0 4 * * * 表示每日 04:00 执行",
			},
			{
				Key:     "notify",
				Label:   "优选 IP 变化时发送系统通知",
				Type:    "boolean",
				Default: cfg.Notify,
				Help:    "仅在优选 IPv4 或 IPv6 发生变化时推送通知",
			},
			{
				Key:         "hosts_path",
				Label:       "自定义 Hosts 文件路径",
				Type:        "text",
				ColSpan:     2,
				Placeholder: DefaultHostsPath() + "（留空默认系统 Hosts）",
				Default:     cfg.HostsPath,
				Help:        "可选绝对路径覆盖；留空则自动使用当前操作系统默认 Hosts 文件路径",
			},
			{
				Key:     "ip_mode",
				Label:   "IP 协议栈模式",
				Type:    "select",
				Default: NormalizeIPMode(cfg.IPMode),
				Options: []pluginsdk.UIOption{
					{Label: "仅 IPv4（推荐）", Value: "ipv4"},
					{Label: "仅 IPv6", Value: "ipv6"},
					{Label: "IPv4 + IPv6 双栈", Value: "dual"},
				},
				Help: "双栈模式下将分别独立运行 ip.txt 与 ipv6.txt 测速",
			},
			{
				Key:         "test_url",
				Label:       "自定义下载测速地址 (-url)",
				Type:        "text",
				Placeholder: "留空使用 cfst 默认官方测速地址",
				Default:     cfg.TestURL,
				Help:        "可选 http:// 或 https:// 测速文件 URL",
			},
			{
				Key:     "test_threads",
				Label:   "延迟测速并发线程 (-n)",
				Type:    "number",
				Default: cfg.TestThreads,
				Help:    "范围 1–1000，默认 200",
			},
			{
				Key:     "ping_times",
				Label:   "单 IP 延迟测速次数 (-t)",
				Type:    "number",
				Default: cfg.PingTimes,
				Help:    "范围 1–20，默认 4",
			},
			{
				Key:     "test_port",
				Label:   "测速目标端口 (-tp)",
				Type:    "number",
				Default: cfg.TestPort,
				Help:    "范围 1–65535，默认 443",
			},
			{
				Key:     "max_latency_ms",
				Label:   "平均延迟上限 ms (-tl)",
				Type:    "number",
				Default: cfg.MaxLatencyMS,
				Help:    "范围 10–9999，默认 300",
			},
			{
				Key:     "max_loss_rate",
				Label:   "丢包率上限 (-tlr)",
				Type:    "number",
				Default: cfg.MaxLossRate,
				Help:    "范围 0–1（如 0.25 表示 25%），默认 0.25",
			},
			{
				Key:     "min_speed_mbs",
				Label:   "最低下载速度 MB/s (-sl)",
				Type:    "number",
				Default: cfg.MinSpeedMBS,
				Help:    "范围 0–1000，0 表示不限最低速度",
			},
			{
				Key:     "download_count",
				Label:   "下载测速候选数量 (-dn)",
				Type:    "number",
				Default: cfg.DownloadCount,
				Help:    "范围 1–50，默认 5",
			},
			{
				Key:     "download_time",
				Label:   "单 IP 下载测速时长秒 (-dt)",
				Type:    "number",
				Default: cfg.DownloadTime,
				Help:    "范围 1–60，默认 10",
			},
			{
				Key:     "timeout_seconds",
				Label:   "单次测速超时秒数",
				Type:    "number",
				Default: cfg.TimeoutSeconds,
				Help:    "范围 30–900，默认 180 秒",
			},
			{
				Key:     "disable_download",
				Label:   "仅测延迟跳过下载测速 (-dd)",
				Type:    "boolean",
				Default: cfg.DisableDownload,
				Help:    "开启后不执行下载测速，耗时更短且节省带宽",
			},
			{
				Key:     "httping",
				Label:   "启用 HTTPing 模式 (-httping)",
				Type:    "boolean",
				Default: cfg.HTTPing,
				Help:    "使用 HTTPing 替代 TCPing 并可采集 Cloudflare 数据中心地区码",
			},
			{
				Key:     "all_ip",
				Label:   "测速全部 IP 段 (-allip)",
				Type:    "boolean",
				Default: cfg.AllIP,
				Help:    "对 IP 段内所有地址测速（耗时显著增加，谨慎开启）",
			},
			{
				Key:         "cf_colo",
				Label:       "指定数据中心地区码 (-cfcolo)",
				Type:        "text",
				Placeholder: "如 HKG,NRT,SIN",
				Default:     cfg.CFColo,
				Help:        "逗号分隔的 3 字母机场代码，需配合 HTTPing 模式生效",
			},
			{
				Key:         "additional_args",
				Label:       "高级额外参数（白名单校验）",
				Type:        "text",
				ColSpan:     2,
				Placeholder: "如 -tll 10 -httping-code 200",
				Default:     cfg.AdditionalArgs,
				Help:        "仅允许白名单内的 cfst 参数，禁止 -f / -o / -p 及 Shell 控制字符",
			},
			{
				Key:         "download_github_proxy",
				Label:       "GitHub 下载加速前缀（可选兜底）",
				Type:        "text",
				Placeholder: "如 https://ghfast.top（仅用于拉取 cfst，不影响测速）",
				Default:     MaskProxyURL(cfg.DownloadGitHubProxy),
				Help:        "当系统环境未提供 GITHUB_PROXY 且直连 GitHub 超时时作为下载加速兜底",
			},
			{
				Key:         "download_proxy_host",
				Label:       "下载代理地址（可选兜底）",
				Type:        "password",
				Placeholder: "如 http://127.0.0.1:7890 或 socks5://127.0.0.1:7891",
				Default:     MaskProxyURL(cfg.DownloadProxyHost),
				Help:        "仅用于下载 cfst 安装包，支持 http/https/socks5/socks5h；留空清空，未改动脱敏值时保留原凭据",
			},
		},
	}

	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         defaultPluginName,
		Subtitle:      "Cloudflare CDN 优选 · Neo 站点选择器 · 受管 Hosts 自动同步",
		RenderMode:    pluginsdk.RenderModeJSONSchema,
		KPIs: []pluginsdk.KPICard{
			{ID: "best_ip", Label: "当前优选 IP", Value: bestVal, Unit: modeLabel, Hint: bestHint, Tone: bestTone},
			{ID: "metrics", Label: "延迟与下载速度", Value: metricVal, Hint: metricHint, Tone: metricTone},
			{ID: "hosts_status", Label: "托管 Hosts 域名", Value: hostsVal, Hint: hostsHint, Tone: hostsTone},
			{ID: "cfst_binary", Label: "CFST 核心与下载路由", Value: binVal, Unit: binUnit, Hint: rp.Diagnostics.DownloadRouteSummary, Tone: binTone},
		},
		HeaderActions: headerActions,
		Tabs: []pluginsdk.UITab{
			{
				ID:       "overview",
				Label:    "测速总览 & 优选结果",
				Badge:    strconv.Itoa(len(resV4) + len(resV6)),
				Sections: overviewSections,
			},
			{
				ID:       "sites",
				Label:    "优选站点 & Hosts 映射",
				Badge:    strconv.Itoa(len(domains)),
				Sections: sitesSections,
			},
			{
				ID:       "config",
				Label:    "测速与任务配置",
				Sections: []pluginsdk.UISection{configSection},
			},
		},
	}, nil
}

func ipModeLabel(mode string) string {
	switch NormalizeIPMode(mode) {
	case "ipv6":
		return "IPv6"
	case "dual":
		return "双栈"
	default:
		return "IPv4"
	}
}

func formatProxySourceLabel(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "env":
		return "系统环境"
	case "plugin_fallback":
		return "插件兜底"
	case "neo_host", "neo":
		return "Neo 全局"
	default:
		return ""
	}
}

func formatDiagValueWithSource(val, src string) string {
	v := strings.TrimSpace(val)
	if v == "" {
		return "未配置"
	}
	if lbl := formatProxySourceLabel(src); lbl != "" {
		return fmt.Sprintf("%s (%s)", v, lbl)
	}
	return v
}

// beginTask acquires the single-flight task slot and returns a cancellable task context.
func (p *CFSTPlugin) beginTask(parent context.Context, kind, ipMode string) (context.Context, string, error) {
	p.taskMu.Lock()
	defer p.taskMu.Unlock()
	if p.task.Running {
		return nil, "", fmt.Errorf("已有任务正在运行 (%s)，请等待完成或先取消", p.task.Kind)
	}
	if parent == nil {
		p.mu.RLock()
		parent = p.bgCtx
		p.mu.RUnlock()
		if parent == nil {
			parent = context.Background()
		}
	}
	taskCtx, cancel := context.WithCancel(parent)
	now := time.Now()
	runID := fmt.Sprintf("%s-%d", kind, now.Unix())
	p.taskStartedAt = now
	p.taskCancel = cancel
	p.task = TaskState{
		Running:    true,
		Kind:       kind,
		RunID:      runID,
		Phase:      "starting",
		PhaseLabel: "准备任务",
		StartedAt:  now.Format("2006-01-02 15:04:05"),
		ElapsedSec: 0,
		IPMode:     ipMode,
		LastError:  "",
	}
	return taskCtx, runID, nil
}

func (p *CFSTPlugin) updateTaskPhase(phase, label string) {
	p.taskMu.Lock()
	if p.task.Running {
		p.task.Phase = phase
		p.task.PhaseLabel = label
		p.task.ElapsedSec = int(time.Since(p.taskStartedAt).Seconds())
	}
	p.taskMu.Unlock()
}

func (p *CFSTPlugin) finishTask(finalPhase, finalLabel, lastErr string) {
	p.taskMu.Lock()
	cancel := p.taskCancel
	p.taskCancel = nil
	p.task.Running = false
	p.task.Phase = finalPhase
	p.task.PhaseLabel = finalLabel
	if !p.taskStartedAt.IsZero() {
		p.task.ElapsedSec = int(time.Since(p.taskStartedAt).Seconds())
	}
	p.task.LastError = lastErr
	p.taskMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *CFSTPlugin) cancelActiveTask() bool {
	p.taskMu.Lock()
	running := p.task.Running
	cancel := p.taskCancel
	if running {
		p.task.Phase = "cancelling"
		p.task.PhaseLabel = "正在取消"
	}
	p.taskMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return running
}

func (p *CFSTPlugin) isTaskRunning() bool {
	p.taskMu.Lock()
	defer p.taskMu.Unlock()
	return p.task.Running
}

func (p *CFSTPlugin) snapshotTask() TaskState {
	p.taskMu.Lock()
	defer p.taskMu.Unlock()
	t := p.task
	if t.Running && !p.taskStartedAt.IsZero() {
		t.ElapsedSec = int(time.Since(p.taskStartedAt).Seconds())
	}
	return t
}

// ensureBinaryInstalled checks/downloads/installs cfst binary according to action ("install"|"reinstall"|"check").
func (p *CFSTPlugin) ensureBinaryInstalled(ctx context.Context, action, pinnedVersion string) (BinaryStatus, error) {
	p.mu.RLock()
	dataDir := p.dataDir
	asset := p.asset
	meta := p.binaryMeta
	hostClient := p.host
	apiURL := p.releaseAPIURL
	dlBase := p.downloadBaseURL
	p.mu.RUnlock()

	rp := p.resolveProxy(ctx)
	binPath, _ := FindInstalledCFSTBinary(dataDir, asset)
	existingInstalled := binPath != ""

	p.updateTaskPhase("checking_binary", "检查 CFST 版本")

	var rel *GitHubRelease
	var targetVer string
	var assetURL string
	var expectedDigest string

	if strings.TrimSpace(pinnedVersion) != "" {
		targetVer = strings.TrimSpace(pinnedVersion)
	} else {
		fetchedRel, route, err := FetchLatestCFSTRelease(ctx, hostClient, rp, apiURL)
		if err == nil && fetchedRel != nil {
			rel = fetchedRel
			targetVer = fetchedRel.TagName
			meta.LatestVersion = targetVer
			p.log("INFO", fmt.Sprintf("检测到 CFST 最新版本 %s (route=%s)", targetVer, route))
		} else if err != nil {
			cleanErr := SanitizeText(err.Error(), rp.EffectiveProxyHost, rp.EffectiveGitHubProxy, rp.EffectiveGitHubToken)
			p.log("WARN", "检查 CFST 最新版本失败，准备降级处理: "+cleanErr)
			if action == "check" {
				meta.LastError = cleanErr
				p.saveBinaryMeta(ctx, meta)
				return InspectBinary(dataDir, meta, asset), err
			}
			if existingInstalled && action != "reinstall" {
				meta.LastError = ""
				p.saveBinaryMeta(ctx, meta)
				return InspectBinary(dataDir, meta, asset), nil
			}
			targetVer = nonEmptyString(meta.Version, defaultCFSTVersion)
		}
	}

	if action == "check" {
		meta.LastError = ""
		p.saveBinaryMeta(ctx, meta)
		return InspectBinary(dataDir, meta, asset), nil
	}

	needDownload := action == "reinstall" || !existingInstalled
	if !needDownload && targetVer != "" && meta.Version != targetVer {
		needDownload = true
	}
	if !needDownload {
		meta.LastError = ""
		p.saveBinaryMeta(ctx, meta)
		return InspectBinary(dataDir, meta, asset), nil
	}

	if rel != nil {
		if a := rel.FindAsset(asset.AssetName); a != nil {
			assetURL = a.BrowserDownloadURL
			expectedDigest = a.Digest
		}
	}
	if assetURL == "" {
		if targetVer == "" {
			targetVer = defaultCFSTVersion
		}
		assetURL = fmt.Sprintf("%s/%s/%s", strings.TrimRight(dlBase, "/"), targetVer, asset.AssetName)
	}

	p.updateTaskPhase("downloading_binary", fmt.Sprintf("下载 CFST %s (%s)", targetVer, asset.OSArch))
	p.log("INFO", fmt.Sprintf("开始下载 %s (%s)", asset.AssetName, targetVer))

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		meta.LastError = err.Error()
		p.saveBinaryMeta(ctx, meta)
		return InspectBinary(dataDir, meta, asset), fmt.Errorf("创建数据目录失败: %w", err)
	}

	tmpArchive := filepath.Join(dataDir, fmt.Sprintf(".download-%d-%s", time.Now().UnixNano(), asset.AssetName))
	defer os.Remove(tmpArchive)

	routeUsed, shaVerified, err := DownloadArchiveWithFallback(ctx, rp, assetURL, tmpArchive, expectedDigest)
	if err != nil {
		cleanErr := SanitizeText(err.Error(), rp.EffectiveProxyHost, rp.EffectiveGitHubProxy, rp.EffectiveGitHubToken)
		meta.LastError = cleanErr
		p.saveBinaryMeta(ctx, meta)
		p.log("ERROR", "下载 CFST 失败: "+cleanErr)
		if existingInstalled && action != "reinstall" {
			p.log("WARN", "保留已有本地 CFST 二进制继续运行")
			return InspectBinary(dataDir, meta, asset), nil
		}
		return InspectBinary(dataDir, meta, asset), errors.New(cleanErr)
	}

	installedPath, err := InstallCFSTFromArchive(tmpArchive, asset.ArchiveType, dataDir, asset)
	if err != nil {
		cleanErr := SanitizeText(err.Error())
		meta.LastError = cleanErr
		p.saveBinaryMeta(ctx, meta)
		p.log("ERROR", "解压安装 CFST 失败: "+cleanErr)
		if existingInstalled && action != "reinstall" {
			return InspectBinary(dataDir, meta, asset), nil
		}
		return InspectBinary(dataDir, meta, asset), err
	}

	meta.Version = targetVer
	if meta.LatestVersion == "" {
		meta.LatestVersion = targetVer
	}
	meta.SHA256Verified = shaVerified
	meta.InstalledAt = time.Now().Format("2006-01-02 15:04:05")
	meta.LastError = ""
	p.saveBinaryMeta(ctx, meta)

	p.log("INFO", fmt.Sprintf("CFST %s 安装完成 path=%s route=%s sha256_verified=%v", targetVer, installedPath, routeUsed, shaVerified))
	return InspectBinary(dataDir, meta, asset), nil
}

// executeSpeedtestSync acquires the single-flight slot and runs the complete speedtest lifecycle synchronously.
func (p *CFSTPlugin) executeSpeedtestSync(ctx context.Context, opts SpeedtestRunOptions) (*SpeedtestRunResult, error) {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()

	ipMode := NormalizeIPMode(nonEmptyString(opts.IPMode, cfg.IPMode))
	taskCtx, runID, err := p.beginTask(ctx, "speedtest", ipMode)
	if err != nil {
		return nil, err
	}
	return p.runSpeedtestBody(taskCtx, runID, opts)
}

// startSpeedtestAsync acquires the single-flight slot and executes the speedtest in a tracked goroutine.
func (p *CFSTPlugin) startSpeedtestAsync(opts SpeedtestRunOptions) (string, string, error) {
	p.mu.RLock()
	cfg := p.cfg
	bgCtx := p.bgCtx
	p.mu.RUnlock()

	ipMode := NormalizeIPMode(nonEmptyString(opts.IPMode, cfg.IPMode))
	taskCtx, runID, err := p.beginTask(bgCtx, "speedtest", ipMode)
	if err != nil {
		return "", "", err
	}

	p.bgWG.Add(1)
	go func() {
		defer p.bgWG.Done()
		_, _ = p.runSpeedtestBody(taskCtx, runID, opts)
	}()
	return runID, ipMode, nil
}

func (p *CFSTPlugin) runSpeedtestBody(ctx context.Context, runID string, opts SpeedtestRunOptions) (*SpeedtestRunResult, error) {
	started := time.Now()
	trigger := nonEmptyString(opts.Trigger, "manual")

	p.mu.RLock()
	cfg := p.cfg
	dataDir := p.dataDir
	runBinFn := p.runBinaryFn
	p.mu.RUnlock()

	if runBinFn == nil {
		runBinFn = RunCFSTBinary
	}

	ipMode := NormalizeIPMode(nonEmptyString(opts.IPMode, cfg.IPMode))
	effectiveCfg := cfg
	effectiveCfg.IPMode = ipMode
	if opts.DisableDownload != nil {
		effectiveCfg.DisableDownload = *opts.DisableDownload
	}
	applyHosts := cfg.AutoUpdateHosts
	if opts.ApplyHosts != nil {
		applyHosts = *opts.ApplyHosts
	}

	recordFailure := func(status, phase, label, msg string) error {
		cleanMsg := SanitizeText(msg, p.allSecretValues()...)
		entry := RunHistoryEntry{
			ID:         runID,
			StartedAt:  started.Format("2006-01-02 15:04:05"),
			FinishedAt: time.Now().Format("2006-01-02 15:04:05"),
			DurationMS: time.Since(started).Milliseconds(),
			Trigger:    trigger,
			IPMode:     ipMode,
			Status:     status,
			Error:      cleanMsg,
		}
		p.appendHistory(ctx, entry)
		p.finishTask(phase, label, cleanMsg)
		return errors.New(cleanMsg)
	}

	// Step 1: Ensure binary exists (and auto-update if enabled).
	binStatus, err := p.ensureBinaryInstalled(ctx, "install", "")
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil, recordFailure("cancelled", "cancelled", "已取消", "任务已取消")
		}
		return nil, recordFailure("failed", "failed", "安装 CFST 失败", err.Error())
	}
	if !binStatus.Installed || binStatus.BinaryPath == "" {
		return nil, recordFailure("failed", "failed", "缺少 CFST 核心", "未找到可执行的 cfst 二进制文件")
	}

	timeout := time.Duration(effectiveCfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 180 * time.Second
	}

	var resultsV4 []SpeedResult
	var resultsV6 []SpeedResult
	var bestV4, bestV6 string
	var bestLat, bestSpeed float64

	runPass := func(family, ipFileName, phase, phaseLabel string) ([]SpeedResult, error) {
		ipFile := ResolveIPListFile(dataDir, binStatus.BinaryPath, ipFileName)
		if CountNonEmptyIPFileLines(ipFile) == 0 {
			return nil, fmt.Errorf("未找到有效的 %s 测速 IP 列表文件，请重新安装 CFST", ipFileName)
		}
		outCSV := filepath.Join(dataDir, fmt.Sprintf("result_%s_%s.csv", family, runID))
		defer os.Remove(outCSV)

		args, aerr := BuildCFSTArgs(effectiveCfg, ipFile, outCSV)
		if aerr != nil {
			return nil, aerr
		}
		p.updateTaskPhase(phase, phaseLabel)
		p.log("INFO", fmt.Sprintf("开始 %s 测速 (threads=%d ping=%d dd=%v)", strings.ToUpper(family), effectiveCfg.TestThreads, effectiveCfg.PingTimes, effectiveCfg.DisableDownload))

		if _, rerr := runBinFn(ctx, binStatus.BinaryPath, dataDir, args, timeout); rerr != nil {
			return nil, rerr
		}

		p.updateTaskPhase("parsing_results", "解析测速结果")
		csvBytes, readErr := os.ReadFile(outCSV)
		if readErr != nil {
			return nil, fmt.Errorf("未生成测速结果文件 (%s)，请检查网络连通性或放宽延迟/速度阈值", filepath.Base(outCSV))
		}
		rows, perr := ParseResultCSV(csvBytes, family, "")
		if perr != nil {
			return nil, perr
		}
		if len(rows) == 0 {
			return nil, fmt.Errorf("%s 测速未筛选出满足阈值的 IP（当前延迟上限 %dms / 丢包上限 %.2f / 最低速度 %.2f MB/s）", strings.ToUpper(family), effectiveCfg.MaxLatencyMS, effectiveCfg.MaxLossRate, effectiveCfg.MinSpeedMBS)
		}
		if len(rows) > maxStoredResults {
			rows = rows[:maxStoredResults]
		}
		return rows, nil
	}

	// Step 2: Run IPv4 and/or IPv6 passes separately (fixes upstream dual -f overwrite bug!).
	if ipMode == "ipv4" || ipMode == "dual" {
		rows, perr := runPass("ipv4", "ip.txt", "testing_ipv4", "正在测速 IPv4")
		if perr != nil {
			if errors.Is(perr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				return nil, recordFailure("cancelled", "cancelled", "已取消", "测速已取消")
			}
			return nil, recordFailure("failed", "failed", "IPv4 测速失败", perr.Error())
		}
		resultsV4 = rows
		bestV4 = rows[0].IP
		bestLat = rows[0].LatencyMS
		bestSpeed = rows[0].SpeedMBS
		p.log("INFO", fmt.Sprintf("IPv4 优选完成 best=%s latency=%.1fms speed=%.2fMB/s count=%d", bestV4, bestLat, bestSpeed, len(rows)))
	}

	if ipMode == "ipv6" || ipMode == "dual" {
		rows, perr := runPass("ipv6", "ipv6.txt", "testing_ipv6", "正在测速 IPv6")
		if perr != nil {
			if errors.Is(perr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				return nil, recordFailure("cancelled", "cancelled", "已取消", "测速已取消")
			}
			// In dual mode, if IPv4 succeeded and IPv6 failed (e.g. host lacks IPv6), keep IPv4 and log warning!
			if ipMode == "dual" && bestV4 != "" {
				p.log("WARN", "双栈模式 IPv6 测速未成功，将保留 IPv4 优选结果: "+perr.Error())
			} else {
				return nil, recordFailure("failed", "failed", "IPv6 测速失败", perr.Error())
			}
		} else {
			resultsV6 = rows
			bestV6 = rows[0].IP
			if bestLat == 0 {
				bestLat = rows[0].LatencyMS
				bestSpeed = rows[0].SpeedMBS
			}
			p.log("INFO", fmt.Sprintf("IPv6 优选完成 best=%s latency=%.1fms speed=%.2fMB/s count=%d", bestV6, rows[0].LatencyMS, rows[0].SpeedMBS, len(rows)))
		}
	}

	// Step 3: Persist new active IPs & results.
	p.mu.Lock()
	oldV4 := p.cfg.CurrentIPv4
	oldV6 := p.cfg.CurrentIPv6
	if bestV4 != "" {
		p.cfg.CurrentIPv4 = bestV4
		p.resultsV4 = markActiveResult(resultsV4, bestV4)
	}
	if bestV6 != "" {
		p.cfg.CurrentIPv6 = bestV6
		p.resultsV6 = markActiveResult(resultsV6, bestV6)
	}
	nextCfg := p.cfg
	snapV4 := append([]SpeedResult(nil), p.resultsV4...)
	snapV6 := append([]SpeedResult(nil), p.resultsV6...)
	hostClient := p.host
	p.mu.Unlock()

	if hostClient != nil {
		if len(resultsV4) > 0 {
			_ = hostClient.KVSet(ctx, kvKeyResultsV4, snapV4)
		}
		if len(resultsV6) > 0 {
			_ = hostClient.KVSet(ctx, kvKeyResultsV6, snapV6)
		}
		_ = p.persistConfig(ctx, nextCfg)
	}

	// Step 4: Auto-apply managed hosts if enabled & target domains exist.
	domains := p.resolveTargetDomains(ctx, false)
	hostsApplied := false
	hostsErr := ""
	if applyHosts && len(domains) > 0 {
		p.updateTaskPhase("applying_hosts", "正在写入受管 Hosts")
		appliedAt, aerr := ApplyManagedHosts(nextCfg.HostsPath, dataDir, ipMode, nextCfg.CurrentIPv4, nextCfg.CurrentIPv6, domains)
		if aerr != nil {
			hostsErr = aerr.Error()
			p.log("WARN", "测速完成但写入 Hosts 失败: "+hostsErr)
		} else {
			hostsApplied = true
			p.setLastAppliedAt(ctx, appliedAt)
			p.log("INFO", fmt.Sprintf("已自动写入受管 Hosts domains=%d ipv4=%s ipv6=%s", len(domains), nextCfg.CurrentIPv4, nextCfg.CurrentIPv6))
		}
	}

	// Step 5: Send Neo notification when preferred IP changed.
	ipChanged := (bestV4 != "" && bestV4 != oldV4) || (bestV6 != "" && bestV6 != oldV6)
	if nextCfg.Notify && ipChanged {
		p.updateTaskPhase("notifying", "发送优选完成通知")
		p.sendIPChangeNotification(ctx, ipMode, oldV4, bestV4, oldV6, bestV6, bestLat, bestSpeed, len(domains), hostsApplied, hostsErr)
	}

	entry := RunHistoryEntry{
		ID:            runID,
		StartedAt:     started.Format("2006-01-02 15:04:05"),
		FinishedAt:    time.Now().Format("2006-01-02 15:04:05"),
		DurationMS:    time.Since(started).Milliseconds(),
		Trigger:       trigger,
		IPMode:        ipMode,
		BestIPv4:      bestV4,
		BestIPv6:      bestV6,
		BestLatencyMS: bestLat,
		BestSpeedMBS:  bestSpeed,
		DomainsCount:  len(domains),
		HostsApplied:  hostsApplied,
		Status:        "success",
		Error:         hostsErr,
	}
	p.appendHistory(ctx, entry)

	p.mu.RLock()
	lastApplied := p.lastAppliedAt
	p.mu.RUnlock()
	hostsStatus, _, _ := InspectHosts(nextCfg.HostsPath, dataDir, ipMode, nextCfg.CurrentIPv4, nextCfg.CurrentIPv6, domains, lastApplied)

	p.finishTask("completed", "优选完成", hostsErr)

	return &SpeedtestRunResult{
		RunID:        runID,
		IPMode:       ipMode,
		BestIPv4:     bestV4,
		BestIPv6:     bestV6,
		ResultsV4:    snapV4,
		ResultsV6:    snapV6,
		HostsApplied: hostsApplied,
		DomainsCount: len(domains),
		Hosts:        hostsStatus,
		HistoryEntry: entry,
	}, nil
}

func (p *CFSTPlugin) sendIPChangeNotification(ctx context.Context, ipMode, oldV4, newV4, oldV6, newV6 string, lat, speed float64, domCount int, hostsApplied bool, hostsErr string) {
	var lines []string
	if newV4 != "" {
		lines = append(lines, fmt.Sprintf("IPv4：%s -> %s", nonEmptyString(oldV4, "无"), newV4))
	}
	if newV6 != "" {
		lines = append(lines, fmt.Sprintf("IPv6：%s -> %s", nonEmptyString(oldV6, "无"), newV6))
	}
	if speed > 0 {
		lines = append(lines, fmt.Sprintf("测速指标：延迟 %.1f ms · 下载 %.2f MB/s", lat, speed))
	} else if lat > 0 {
		lines = append(lines, fmt.Sprintf("测速指标：延迟 %.1f ms（仅测延迟 -dd）", lat))
	}
	if hostsApplied {
		lines = append(lines, fmt.Sprintf("受管 Hosts：已自动同步 %d 个域名", domCount))
	} else if hostsErr != "" {
		lines = append(lines, "受管 Hosts：写入失败，请在插件面板复制 Hosts/Docker 配置")
	} else {
		lines = append(lines, fmt.Sprintf("目标域名：%d 个（未开启自动写入）", domCount))
	}
	title := "【Cloudflare IP 优选完成】"
	text := strings.Join(lines, "\n")

	p.mu.RLock()
	fn := p.notifyFn
	hostClient := p.host
	p.mu.RUnlock()

	if fn != nil {
		if err := fn(ctx, title, text); err != nil {
			p.log("WARN", "发送通知失败: "+err.Error())
		}
		return
	}
	if hostClient == nil {
		return
	}
	if _, err := hostClient.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
		MType: "Plugin",
		Title: title,
		Text:  text,
	}); err != nil {
		p.log("WARN", "发送宿主通知失败: "+err.Error())
	} else {
		p.log("INFO", fmt.Sprintf("已发送优选完成通知 (mode=%s)", ipMode))
	}
}

func (p *CFSTPlugin) persistConfig(ctx context.Context, cfg PluginConfig) error {
	p.mu.RLock()
	hostClient := p.host
	p.mu.RUnlock()
	if hostClient == nil {
		return nil
	}
	return hostClient.ConfigSave(ctx, configToMap(cfg))
}

func (p *CFSTPlugin) saveBinaryMeta(ctx context.Context, meta BinaryMeta) {
	p.mu.Lock()
	p.binaryMeta = meta
	hostClient := p.host
	p.mu.Unlock()
	if hostClient != nil {
		_ = hostClient.KVSet(ctx, kvKeyBinaryMeta, meta)
	}
}

func (p *CFSTPlugin) setLastAppliedAt(ctx context.Context, ts string) {
	p.mu.Lock()
	p.lastAppliedAt = ts
	hostClient := p.host
	p.mu.Unlock()
	if hostClient != nil {
		_ = hostClient.KVSet(ctx, kvKeyLastApplied, ts)
	}
}

func (p *CFSTPlugin) appendHistory(ctx context.Context, entry RunHistoryEntry) {
	p.mu.Lock()
	p.history = append([]RunHistoryEntry{entry}, p.history...)
	if len(p.history) > maxHistoryEntries {
		p.history = p.history[:maxHistoryEntries]
	}
	snap := append([]RunHistoryEntry(nil), p.history...)
	hostClient := p.host
	p.mu.Unlock()
	if hostClient != nil {
		_ = hostClient.KVSet(ctx, kvKeyHistory, snap)
	}
}

func (p *CFSTPlugin) log(level, msg string, secrets ...string) {
	if p.logs == nil {
		return
	}
	allSecrets := append(p.allSecretValues(), secrets...)
	p.logs.Append(level, msg, allSecrets...)
}

// loadSites fetches Neo sites via host.ListSites (site:read) with in-memory fallback.
func (p *CFSTPlugin) loadSites(ctx context.Context, refresh bool) ([]pluginsdk.SiteSummary, bool, string) {
	p.mu.RLock()
	loaded := p.sitesLoaded
	cached := append([]pluginsdk.SiteSummary(nil), p.cachedSites...)
	cachedErr := p.sitesErr
	fn := p.siteListFn
	hostClient := p.host
	p.mu.RUnlock()

	if loaded && !refresh && cachedErr == "" {
		return cached, true, ""
	}

	var sites []pluginsdk.SiteSummary
	var err error
	if fn != nil {
		sites, err = fn(ctx)
	} else if hostClient != nil {
		sites, err = hostClient.ListSites(ctx)
	} else {
		return []pluginsdk.SiteSummary{}, true, ""
	}

	if err != nil {
		cleanErr := SanitizeText(err.Error())
		p.mu.Lock()
		p.sitesErr = cleanErr
		p.mu.Unlock()
		return cached, false, cleanErr
	}

	p.mu.Lock()
	p.cachedSites = append([]pluginsdk.SiteSummary(nil), sites...)
	p.sitesLoaded = true
	p.sitesErr = ""
	p.mu.Unlock()
	return sites, true, ""
}

// buildSitesData assembles GET /sites payload including canonical host, drift status, orphans, and CF probe cache.
func (p *CFSTPlugin) buildSitesData(ctx context.Context, refresh bool) (SitesResponseData, HostsStatus, []string) {
	rawSites, ok, srcErr := p.loadSites(ctx, refresh)

	p.mu.RLock()
	cfg := p.cfg
	dataDir := p.dataDir
	lastApplied := p.lastAppliedAt
	probes := make(map[int64]SiteProbeResult, len(p.probeCache))
	for k, v := range p.probeCache {
		probes[k] = v
	}
	p.mu.RUnlock()

	selectedSet := make(map[int64]bool, len(cfg.SelectedSiteIDs))
	for _, id := range cfg.SelectedSiteIDs {
		selectedSet[id] = true
	}

	presentIDs := make(map[int64]bool, len(rawSites))
	siteHostByID := make(map[int64]string, len(rawSites))
	resolvedDomains := make([]string, 0, len(cfg.SelectedSiteIDs)+len(cfg.ExtraDomains))
	seenDomain := make(map[string]bool)

	for _, s := range rawSites {
		presentIDs[s.ID] = true
		host, valid, _ := ExtractCanonicalHost(s.Domain)
		if valid {
			siteHostByID[s.ID] = host
			if selectedSet[s.ID] && !seenDomain[host] {
				seenDomain[host] = true
				resolvedDomains = append(resolvedDomains, host)
			}
		}
	}

	// If site source temporarily failed, fall back to persisted selected_site_domains snapshot.
	if !ok && len(resolvedDomains) == 0 {
		for _, dom := range cfg.SelectedSiteDomains {
			if h, valid, _ := ExtractCanonicalHost(dom); valid && !seenDomain[h] {
				seenDomain[h] = true
				resolvedDomains = append(resolvedDomains, h)
			}
		}
	}

	for _, dom := range cfg.ExtraDomains {
		if h, valid, _ := ExtractCanonicalHost(dom); valid && !seenDomain[h] {
			seenDomain[h] = true
			resolvedDomains = append(resolvedDomains, h)
		}
	}

	hostsStatus, appliedV4Map, appliedV6Map := InspectHosts(
		cfg.HostsPath, dataDir, cfg.IPMode, cfg.CurrentIPv4, cfg.CurrentIPv6, resolvedDomains, lastApplied,
	)

	items := make([]SiteBindingItem, 0, len(rawSites))
	enabledCount := 0
	selectedCount := 0
	for _, s := range rawSites {
		if s.Enabled {
			enabledCount++
		}
		host, valid, reason := ExtractCanonicalHost(s.Domain)
		selected := selectedSet[s.ID]
		if selected {
			selectedCount++
		}
		appliedV4 := appliedV4Map[host]
		appliedV6 := appliedV6Map[host]
		hStatus := ComputeSiteHostsStatus(host, valid, selected, cfg.IPMode, cfg.CurrentIPv4, cfg.CurrentIPv6, appliedV4, appliedV6)

		var cfDetected *bool
		cfServer := ""
		cfCheckedAt := ""
		if pr, found := probes[s.ID]; found && pr.Error == "" && pr.CheckedAt != "" {
			v := pr.IsCloudflare
			cfDetected = &v
			cfServer = pr.ServerHeader
			cfCheckedAt = pr.CheckedAt
		}

		items = append(items, SiteBindingItem{
			ID:            s.ID,
			Name:          s.Name,
			Domain:        s.Domain,
			Host:          host,
			HostValid:     valid,
			InvalidReason: reason,
			Enabled:       s.Enabled,
			Public:        s.Public,
			RSS:           s.RSS,
			Selected:      selected,
			HostsStatus:   hStatus,
			AppliedIPv4:   appliedV4,
			AppliedIPv6:   appliedV6,
			CFDetected:    cfDetected,
			CFServer:      cfServer,
			CFCheckedAt:   cfCheckedAt,
		})
	}

	orphanedIDs := make([]int64, 0)
	if ok {
		for _, id := range cfg.SelectedSiteIDs {
			if !presentIDs[id] {
				orphanedIDs = append(orphanedIDs, id)
			}
		}
	}
	orphanedDomains := make([]string, 0)
	if len(orphanedIDs) > 0 {
		activeHosts := make(map[string]bool, len(siteHostByID))
		for _, h := range siteHostByID {
			activeHosts[h] = true
		}
		for _, dom := range cfg.SelectedSiteDomains {
			if !activeHosts[dom] {
				orphanedDomains = append(orphanedDomains, dom)
			}
		}
	}

	data := SitesResponseData{
		SiteSourceOK:    ok,
		SiteSourceError: srcErr,
		Total:           len(items),
		EnabledCount:    enabledCount,
		SelectedCount:   selectedCount,
		OrphanedSiteIDs: orphanedIDs,
		OrphanedDomains: orphanedDomains,
		ExtraDomains:    append([]string{}, cfg.ExtraDomains...),
		Sites:           items,
	}
	return data, hostsStatus, resolvedDomains
}

func (p *CFSTPlugin) resolveTargetDomains(ctx context.Context, refresh bool) []string {
	_, _, domains := p.buildSitesData(ctx, refresh)
	return domains
}

func buildActiveIPSnapshot(cfg PluginConfig, resV4, resV6 []SpeedResult) ActiveIPSnapshot {
	snap := ActiveIPSnapshot{
		IPv4: cfg.CurrentIPv4,
		IPv6: cfg.CurrentIPv6,
	}
	if cfg.IPMode == "ipv6" && cfg.CurrentIPv6 != "" {
		snap.PrimaryIP = cfg.CurrentIPv6
	} else if cfg.CurrentIPv4 != "" {
		snap.PrimaryIP = cfg.CurrentIPv4
	} else {
		snap.PrimaryIP = cfg.CurrentIPv6
	}
	if cfg.CurrentIPv4 != "" {
		for i := range resV4 {
			if resV4[i].IP == cfg.CurrentIPv4 {
				cp := resV4[i]
				cp.Active = true
				snap.IPv4Metrics = &cp
				break
			}
		}
	}
	if cfg.CurrentIPv6 != "" {
		for i := range resV6 {
			if resV6[i].IP == cfg.CurrentIPv6 {
				cp := resV6[i]
				cp.Active = true
				snap.IPv6Metrics = &cp
				break
			}
		}
	}
	return snap
}

func markActiveResult(rows []SpeedResult, activeIP string) []SpeedResult {
	out := make([]SpeedResult, len(rows))
	for i, r := range rows {
		r.Active = activeIP != "" && r.IP == activeIP
		out[i] = r
	}
	return out
}

func configToMap(cfg PluginConfig) map[string]any {
	return map[string]any{
		"enabled":               cfg.Enabled,
		"cron":                  cfg.Cron,
		"notify":                cfg.Notify,
		"selected_site_ids":     cfg.SelectedSiteIDs,
		"selected_site_domains": cfg.SelectedSiteDomains,
		"extra_domains":         cfg.ExtraDomains,
		"auto_update_hosts":     cfg.AutoUpdateHosts,
		"hosts_path":            cfg.HostsPath,
		"ip_mode":               cfg.IPMode,
		"current_ipv4":          cfg.CurrentIPv4,
		"current_ipv6":          cfg.CurrentIPv6,
		"disable_download":      cfg.DisableDownload,
		"test_threads":          cfg.TestThreads,
		"ping_times":            cfg.PingTimes,
		"download_count":        cfg.DownloadCount,
		"download_time":         cfg.DownloadTime,
		"test_port":             cfg.TestPort,
		"test_url":              cfg.TestURL,
		"httping":               cfg.HTTPing,
		"cf_colo":               cfg.CFColo,
		"max_latency_ms":        cfg.MaxLatencyMS,
		"max_loss_rate":         cfg.MaxLossRate,
		"min_speed_mbs":         cfg.MinSpeedMBS,
		"all_ip":                cfg.AllIP,
		"timeout_seconds":       cfg.TimeoutSeconds,
		"additional_args":       cfg.AdditionalArgs,
		"download_github_proxy": cfg.DownloadGitHubProxy,
		"download_proxy_host":   cfg.DownloadProxyHost,
	}
}

func parseConfigMap(raw map[string]any, base PluginConfig) PluginConfig {
	out := base
	if raw == nil {
		return out
	}
	if v, ok := raw["enabled"]; ok {
		out.Enabled = toBoolAny(v, out.Enabled)
	}
	if v, ok := raw["cron"]; ok {
		if s := strings.TrimSpace(toStringAny(v)); s != "" {
			out.Cron = s
		}
	}
	if v, ok := raw["notify"]; ok {
		out.Notify = toBoolAny(v, out.Notify)
	}
	if v, ok := raw["selected_site_ids"]; ok {
		out.SelectedSiteIDs = toInt64SliceAny(v)
	}
	if v, ok := raw["selected_site_domains"]; ok {
		valid, _ := ParseExtraDomains(v)
		out.SelectedSiteDomains = valid
	}
	if v, ok := raw["extra_domains"]; ok {
		valid, _ := ParseExtraDomains(v)
		out.ExtraDomains = valid
	}
	if v, ok := raw["auto_update_hosts"]; ok {
		out.AutoUpdateHosts = toBoolAny(v, out.AutoUpdateHosts)
	}
	if v, ok := raw["hosts_path"]; ok {
		out.HostsPath = strings.TrimSpace(toStringAny(v))
	}
	if v, ok := raw["ip_mode"]; ok {
		out.IPMode = NormalizeIPMode(toStringAny(v))
	}
	if v, ok := raw["current_ipv4"]; ok {
		if ip, okIP := ValidateIPForFamily(toStringAny(v), "ipv4"); okIP {
			out.CurrentIPv4 = ip
		} else if strings.TrimSpace(toStringAny(v)) == "" {
			out.CurrentIPv4 = ""
		}
	}
	if v, ok := raw["current_ipv6"]; ok {
		if ip, okIP := ValidateIPForFamily(toStringAny(v), "ipv6"); okIP {
			out.CurrentIPv6 = ip
		} else if strings.TrimSpace(toStringAny(v)) == "" {
			out.CurrentIPv6 = ""
		}
	}
	if v, ok := raw["disable_download"]; ok {
		out.DisableDownload = toBoolAny(v, out.DisableDownload)
	}
	if v, ok := raw["test_threads"]; ok {
		out.TestThreads = clampInt(toIntAny(v, out.TestThreads), 1, 1000)
	}
	if v, ok := raw["ping_times"]; ok {
		out.PingTimes = clampInt(toIntAny(v, out.PingTimes), 1, 20)
	}
	if v, ok := raw["download_count"]; ok {
		out.DownloadCount = clampInt(toIntAny(v, out.DownloadCount), 1, 50)
	}
	if v, ok := raw["download_time"]; ok {
		out.DownloadTime = clampInt(toIntAny(v, out.DownloadTime), 1, 60)
	}
	if v, ok := raw["test_port"]; ok {
		out.TestPort = clampInt(toIntAny(v, out.TestPort), 1, 65535)
	}
	if v, ok := raw["test_url"]; ok {
		out.TestURL = strings.TrimSpace(toStringAny(v))
	}
	if v, ok := raw["httping"]; ok {
		out.HTTPing = toBoolAny(v, out.HTTPing)
	}
	if v, ok := raw["cf_colo"]; ok {
		out.CFColo = strings.ToUpper(strings.TrimSpace(toStringAny(v)))
	}
	if v, ok := raw["max_latency_ms"]; ok {
		out.MaxLatencyMS = clampInt(toIntAny(v, out.MaxLatencyMS), 10, 9999)
	}
	if v, ok := raw["max_loss_rate"]; ok {
		out.MaxLossRate = clampFloat(toFloatAny(v, out.MaxLossRate), 0, 1)
	}
	if v, ok := raw["min_speed_mbs"]; ok {
		out.MinSpeedMBS = clampFloat(toFloatAny(v, out.MinSpeedMBS), 0, 1000)
	}
	if v, ok := raw["all_ip"]; ok {
		out.AllIP = toBoolAny(v, out.AllIP)
	}
	if v, ok := raw["timeout_seconds"]; ok {
		out.TimeoutSeconds = clampInt(toIntAny(v, out.TimeoutSeconds), 30, 900)
	}
	if v, ok := raw["additional_args"]; ok {
		out.AdditionalArgs = strings.TrimSpace(toStringAny(v))
	}
	if v, ok := raw["download_github_proxy"]; ok {
		out.DownloadGitHubProxy = strings.TrimRight(strings.TrimSpace(toStringAny(v)), "/")
	} else if v, ok := raw["github_proxy"]; ok {
		out.DownloadGitHubProxy = strings.TrimRight(strings.TrimSpace(toStringAny(v)), "/")
	}
	if v, ok := raw["download_proxy_host"]; ok {
		out.DownloadProxyHost = strings.TrimSpace(toStringAny(v))
	} else if v, ok := raw["proxy_host"]; ok {
		out.DownloadProxyHost = strings.TrimSpace(toStringAny(v))
	}
	if out.Cron == "" {
		out.Cron = defaultCronExpr
	}
	if out.SelectedSiteIDs == nil {
		out.SelectedSiteIDs = []int64{}
	}
	if out.SelectedSiteDomains == nil {
		out.SelectedSiteDomains = []string{}
	}
	if out.ExtraDomains == nil {
		out.ExtraDomains = []string{}
	}
	return out
}

func validateCronFields(expr string) string {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return "Cron 表达式必须为 5 段标准格式（如 0 4 * * *）"
	}
	return ""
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
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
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

func toFloatAny(v any, fallback float64) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return f
		}
	}
	return fallback
}

func toInt64SliceAny(v any) []int64 {
	seen := make(map[int64]bool)
	out := make([]int64, 0)
	add := func(id int64) {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	switch list := v.(type) {
	case []int64:
		for _, id := range list {
			add(id)
		}
	case []int:
		for _, id := range list {
			add(int64(id))
		}
	case []string:
		for _, s := range list {
			if id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
				add(id)
			}
		}
	case []any:
		for _, item := range list {
			switch n := item.(type) {
			case float64:
				add(int64(n))
			case int64:
				add(n)
			case int:
				add(int64(n))
			case string:
				if id, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
					add(id)
				}
			}
		}
	}
	return out
}

func clampInt(v, minVal, maxVal int) int {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func clampFloat(v, minVal, maxVal float64) float64 {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}
