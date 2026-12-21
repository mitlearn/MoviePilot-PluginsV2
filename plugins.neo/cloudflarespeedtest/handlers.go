package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ServeProxyHTTP handles transparent HTTP proxy requests forwarded by Neo at /_proxy/*.
func (p *CFSTPlugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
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

// HandleAction dispatches all HTTP proxy, UISchema, Workflow, MCP, and Export actions.
func (p *CFSTPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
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
			return p.handleGetConfig(ctx)
		}
		return p.handleSaveConfig(ctx, req)

	case "/sites":
		refresh := req.Query["refresh"] == "1" || strings.EqualFold(req.Query["refresh"], "true")
		return p.handleGetSites(ctx, refresh)

	case "/sites/bindings":
		return p.handleSaveSiteBindings(ctx, req)

	case "/sites/probe":
		return p.handleProbeSites(ctx, req)

	case "/speedtest/run", "/run_speedtest":
		return p.handleSpeedtestRun(ctx, req)

	case "/speedtest/cancel":
		return p.handleSpeedtestCancel()

	case "/binary":
		checkLatest := req.Query["check_latest"] == "1" || strings.EqualFold(req.Query["check_latest"], "true")
		return p.handleGetBinary(ctx, checkLatest)

	case "/binary/update":
		return p.handleBinaryUpdate(ctx, req)

	case "/hosts":
		return p.handleGetHosts(ctx)

	case "/hosts/apply", "/apply_hosts":
		return p.handleHostsApply(ctx, req)

	case "/hosts/clear":
		return p.handleHostsClear(ctx)

	case "/hosts/restore":
		return p.handleHostsRestore(ctx)

	case "/workflow/run_speedtest":
		return p.handleWorkflowRunSpeedtest(ctx, req)

	case "/workflow/apply_hosts":
		return p.handleWorkflowApplyHosts(ctx, req)

	case "/mcp/get_cfst_status", "/get_best_ips":
		return p.handleMCPGetStatus(ctx, req)

	case "/mcp/list_cfst_results":
		return p.handleMCPListResults(req)

	default:
		return pluginsdk.JSON(http.StatusNotFound, pluginsdk.APIResponse{
			Success: false,
			Message: "未知插件动作: " + act,
		})
	}
}

func (p *CFSTPlugin) handleStatus(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	cfg := p.cfg
	dataDir := p.dataDir
	asset := p.asset
	binMeta := p.binaryMeta
	resV4 := append([]SpeedResult{}, p.resultsV4...)
	resV6 := append([]SpeedResult{}, p.resultsV6...)
	hist := append([]RunHistoryEntry{}, p.history...)
	p.mu.RUnlock()

	sitesData, hostsStatus, resolvedDomains := p.buildSitesData(ctx, false)
	binStatus := InspectBinary(dataDir, binMeta, asset)
	rp := p.resolveProxy(ctx)
	active := buildActiveIPSnapshot(cfg, resV4, resV6)

	var lastRun *RunHistoryEntry
	if len(hist) > 0 {
		cp := hist[0]
		lastRun = &cp
	}

	return pluginsdk.OK(map[string]any{
		"plugin_id":   pluginID,
		"plugin_name": defaultPluginName,
		"version":     pluginVersion,
		"api_version": pluginsdk.CurrentAPIVersion,
		"render_mode": pluginsdk.RenderModeJSONSchema,
		"enabled":     cfg.Enabled,
		"cron":        nonEmptyString(cfg.Cron, defaultCronExpr),
		"ip_mode":     cfg.IPMode,
		"task":        p.snapshotTask(),
		"binary":      binStatus,
		"proxy":       rp.Diagnostics,
		"active":      active,
		"targets": map[string]any{
			"selected_site_count": sitesData.SelectedCount,
			"extra_domain_count":  len(cfg.ExtraDomains),
			"resolved_domains":    resolvedDomains,
			"orphaned_site_ids":   sitesData.OrphanedSiteIDs,
			"orphaned_domains":    sitesData.OrphanedDomains,
		},
		"hosts":            hostsStatus,
		"last_run":         lastRun,
		"results_v4":       resV4,
		"results_v6":       resV6,
		"history":          hist,
		"permissions":      p.Manifest().Permissions,
		"mcp_tools":        []string{"get_cfst_status", "list_cfst_results"},
		"workflow_actions": []string{"run_speedtest", "apply_hosts"},
		"logs":             p.logs.Snapshot(),
	})
}

func (p *CFSTPlugin) sanitizedConfigResponse(ctx context.Context, cfg PluginConfig) map[string]any {
	rp := p.resolveProxy(ctx)
	selectedIDs := cfg.SelectedSiteIDs
	if selectedIDs == nil {
		selectedIDs = []int64{}
	}
	selectedDomains := cfg.SelectedSiteDomains
	if selectedDomains == nil {
		selectedDomains = []string{}
	}
	extraDomains := cfg.ExtraDomains
	if extraDomains == nil {
		extraDomains = []string{}
	}
	return map[string]any{
		"enabled":                 cfg.Enabled,
		"cron":                    nonEmptyString(cfg.Cron, defaultCronExpr),
		"notify":                  cfg.Notify,
		"selected_site_ids":       selectedIDs,
		"selected_site_domains":   selectedDomains,
		"extra_domains":           extraDomains,
		"extra_domains_text":      strings.Join(extraDomains, "\n"),
		"auto_update_hosts":       cfg.AutoUpdateHosts,
		"hosts_path":              cfg.HostsPath,
		"ip_mode":                 cfg.IPMode,
		"current_ipv4":            cfg.CurrentIPv4,
		"current_ipv6":            cfg.CurrentIPv6,
		"disable_download":        cfg.DisableDownload,
		"test_threads":            cfg.TestThreads,
		"ping_times":              cfg.PingTimes,
		"download_count":          cfg.DownloadCount,
		"download_time":           cfg.DownloadTime,
		"test_port":               cfg.TestPort,
		"test_url":                cfg.TestURL,
		"httping":                 cfg.HTTPing,
		"cf_colo":                 cfg.CFColo,
		"max_latency_ms":          cfg.MaxLatencyMS,
		"max_loss_rate":           cfg.MaxLossRate,
		"min_speed_mbs":           cfg.MinSpeedMBS,
		"all_ip":                  cfg.AllIP,
		"timeout_seconds":         cfg.TimeoutSeconds,
		"additional_args":         cfg.AdditionalArgs,
		"download_github_proxy":   MaskProxyURL(cfg.DownloadGitHubProxy),
		"download_proxy_host":     MaskProxyURL(cfg.DownloadProxyHost),
		"has_download_proxy_host": strings.TrimSpace(cfg.DownloadProxyHost) != "",
		"proxy":                   rp.Diagnostics,
	}
}

func (p *CFSTPlugin) handleGetConfig(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	return pluginsdk.OK(p.sanitizedConfigResponse(ctx, cfg))
}

func (p *CFSTPlugin) handleSaveConfig(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body map[string]any
	if err := req.DecodeJSON(&body); err != nil {
		return pluginsdk.Fail("无效的配置 JSON: " + err.Error())
	}
	if body == nil {
		body = map[string]any{}
	}

	p.mu.RLock()
	cur := p.cfg
	p.mu.RUnlock()

	next := cur
	if v, ok := body["enabled"]; ok {
		next.Enabled = toBoolAny(v, cur.Enabled)
	}
	if v, ok := body["cron"]; ok {
		next.Cron = strings.TrimSpace(toStringAny(v))
	}
	if next.Cron == "" {
		next.Cron = defaultCronExpr
	}
	if msg := validateCronFields(next.Cron); msg != "" {
		return pluginsdk.Fail(msg)
	}

	if v, ok := body["notify"]; ok {
		next.Notify = toBoolAny(v, cur.Notify)
	}
	if v, ok := body["selected_site_ids"]; ok {
		next.SelectedSiteIDs = toInt64SliceAny(v)
	}
	if v, ok := body["extra_domains_text"]; ok && v != nil {
		valid, invalid := parseExtraDomainsText(toStringAny(v))
		if len(invalid) > 0 {
			return pluginsdk.Fail("额外自定义域名包含无效条目: " + strings.Join(invalid, ", "))
		}
		next.ExtraDomains = valid
	} else if v, ok := body["extra_domains"]; ok {
		valid, invalid := ParseExtraDomains(v)
		if len(invalid) > 0 {
			return pluginsdk.Fail("额外自定义域名包含无效条目: " + strings.Join(invalid, ", "))
		}
		next.ExtraDomains = valid
	}
	if v, ok := body["auto_update_hosts"]; ok {
		next.AutoUpdateHosts = toBoolAny(v, cur.AutoUpdateHosts)
	}
	if v, ok := body["hosts_path"]; ok {
		next.HostsPath = strings.TrimSpace(toStringAny(v))
		if msg := ValidateHostsPath(next.HostsPath); msg != "" {
			return pluginsdk.Fail(msg)
		}
	}
	if v, ok := body["ip_mode"]; ok {
		next.IPMode = NormalizeIPMode(toStringAny(v))
	}
	if v, ok := body["current_ipv4"]; ok {
		raw := strings.TrimSpace(toStringAny(v))
		if raw == "" {
			next.CurrentIPv4 = ""
		} else if ip, okIP := ValidateIPForFamily(raw, "ipv4"); okIP {
			next.CurrentIPv4 = ip
		} else {
			return pluginsdk.Fail("当前优选 IPv4 地址格式无效: " + raw)
		}
	}
	if v, ok := body["current_ipv6"]; ok {
		raw := strings.TrimSpace(toStringAny(v))
		if raw == "" {
			next.CurrentIPv6 = ""
		} else if ip, okIP := ValidateIPForFamily(raw, "ipv6"); okIP {
			next.CurrentIPv6 = ip
		} else {
			return pluginsdk.Fail("当前优选 IPv6 地址格式无效: " + raw)
		}
	}
	if v, ok := body["disable_download"]; ok {
		next.DisableDownload = toBoolAny(v, cur.DisableDownload)
	}
	if v, ok := body["test_threads"]; ok {
		next.TestThreads = clampInt(toIntAny(v, cur.TestThreads), 1, 1000)
	}
	if v, ok := body["ping_times"]; ok {
		next.PingTimes = clampInt(toIntAny(v, cur.PingTimes), 1, 20)
	}
	if v, ok := body["download_count"]; ok {
		next.DownloadCount = clampInt(toIntAny(v, cur.DownloadCount), 1, 50)
	}
	if v, ok := body["download_time"]; ok {
		next.DownloadTime = clampInt(toIntAny(v, cur.DownloadTime), 1, 60)
	}
	if v, ok := body["test_port"]; ok {
		next.TestPort = clampInt(toIntAny(v, cur.TestPort), 1, 65535)
	}
	if v, ok := body["test_url"]; ok {
		raw := strings.TrimSpace(toStringAny(v))
		if raw != "" {
			if msg := ValidateHTTPURL(raw); msg != "" {
				return pluginsdk.Fail("自定义测速地址无效: " + msg)
			}
		}
		next.TestURL = raw
	}
	if v, ok := body["httping"]; ok {
		next.HTTPing = toBoolAny(v, cur.HTTPing)
	}
	if v, ok := body["cf_colo"]; ok {
		raw := strings.ToUpper(strings.TrimSpace(toStringAny(v)))
		if raw != "" && !reCFColo.MatchString(raw) {
			return pluginsdk.Fail("地区码过滤格式无效，请使用逗号分隔的 3 字母机场代码（如 HKG,NRT,SIN）")
		}
		next.CFColo = raw
	}
	if v, ok := body["max_latency_ms"]; ok {
		next.MaxLatencyMS = clampInt(toIntAny(v, cur.MaxLatencyMS), 10, 9999)
	}
	if v, ok := body["max_loss_rate"]; ok {
		next.MaxLossRate = clampFloat(toFloatAny(v, cur.MaxLossRate), 0, 1)
	}
	if v, ok := body["min_speed_mbs"]; ok {
		next.MinSpeedMBS = clampFloat(toFloatAny(v, cur.MinSpeedMBS), 0, 1000)
	}
	if v, ok := body["all_ip"]; ok {
		next.AllIP = toBoolAny(v, cur.AllIP)
	}
	if v, ok := body["timeout_seconds"]; ok {
		next.TimeoutSeconds = clampInt(toIntAny(v, cur.TimeoutSeconds), 30, 900)
	}
	if v, ok := body["additional_args"]; ok {
		raw := strings.TrimSpace(toStringAny(v))
		if _, err := ParseAdditionalArgs(raw); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		next.AdditionalArgs = raw
	}
	if v, ok := body["download_github_proxy"]; ok {
		raw := strings.TrimRight(strings.TrimSpace(toStringAny(v)), "/")
		if raw == "" {
			next.DownloadGitHubProxy = ""
		} else if raw != MaskProxyURL(cur.DownloadGitHubProxy) {
			if msg := ValidateHTTPURL(raw); msg != "" {
				return pluginsdk.Fail("GitHub 下载加速前缀无效: " + msg)
			}
			next.DownloadGitHubProxy = raw
		}
	}
	if v, ok := body["download_proxy_host"]; ok {
		raw := strings.TrimSpace(toStringAny(v))
		if raw == "" {
			next.DownloadProxyHost = ""
		} else if raw != MaskProxyURL(cur.DownloadProxyHost) {
			if msg := ValidateProxyURL(raw); msg != "" {
				return pluginsdk.Fail("下载代理地址无效: " + msg)
			}
			next.DownloadProxyHost = raw
		}
	}

	next.SelectedSiteDomains = p.snapshotSelectedSiteDomains(ctx, next.SelectedSiteIDs, cur.SelectedSiteDomains)

	if err := p.persistConfig(ctx, next); err != nil {
		clean := SanitizeText(err.Error(), append(p.allSecretValues(), next.DownloadProxyHost, next.DownloadGitHubProxy)...)
		p.log("ERROR", "保存配置到宿主失败: "+clean)
		return pluginsdk.Fail("保存配置失败: " + clean)
	}

	p.mu.Lock()
	p.cfg = next
	p.resultsV4 = markActiveResult(p.resultsV4, next.CurrentIPv4)
	p.resultsV6 = markActiveResult(p.resultsV6, next.CurrentIPv6)
	p.mu.Unlock()

	p.log("INFO", fmt.Sprintf("配置已更新 enabled=%v ip_mode=%s auto_hosts=%v", next.Enabled, next.IPMode, next.AutoUpdateHosts))

	_, hostsStatus, resolvedDomains := p.buildSitesData(ctx, false)
	respData := p.sanitizedConfigResponse(ctx, next)
	respData["resolved_domains"] = resolvedDomains
	respData["hosts"] = hostsStatus
	return pluginsdk.OK(respData, "配置已保存并热生效")
}

func (p *CFSTPlugin) snapshotSelectedSiteDomains(ctx context.Context, selectedIDs []int64, fallback []string) []string {
	if len(selectedIDs) == 0 {
		return []string{}
	}
	rawSites, ok, _ := p.loadSites(ctx, false)
	if !ok || len(rawSites) == 0 {
		return append([]string{}, fallback...)
	}
	selSet := make(map[int64]bool, len(selectedIDs))
	for _, id := range selectedIDs {
		selSet[id] = true
	}
	seen := make(map[string]bool)
	out := make([]string, 0, len(selectedIDs))
	for _, s := range rawSites {
		if !selSet[s.ID] {
			continue
		}
		if host, valid, _ := ExtractCanonicalHost(s.Domain); valid && !seen[host] {
			seen[host] = true
			out = append(out, host)
		}
	}
	return out
}

func (p *CFSTPlugin) handleGetSites(ctx context.Context, refresh bool) *pluginsdk.ActionResponse {
	sitesData, _, _ := p.buildSitesData(ctx, refresh)
	msg := ""
	if !sitesData.SiteSourceOK && sitesData.SiteSourceError != "" {
		msg = "拉取 Neo 站点列表失败，可重试或使用额外自定义域名: " + sitesData.SiteSourceError
	}
	return pluginsdk.OK(sitesData, msg)
}

func (p *CFSTPlugin) applySiteBindings(ctx context.Context, selectedIDsRaw any, hasIDs bool, extraRaw any, hasExtra bool) (PluginConfig, []string, error) {
	p.mu.RLock()
	next := p.cfg
	p.mu.RUnlock()

	var invalidExtra []string
	if hasIDs {
		next.SelectedSiteIDs = toInt64SliceAny(selectedIDsRaw)
		next.SelectedSiteDomains = p.snapshotSelectedSiteDomains(ctx, next.SelectedSiteIDs, next.SelectedSiteDomains)
	}
	if hasExtra {
		valid, invalid := ParseExtraDomains(extraRaw)
		next.ExtraDomains = valid
		invalidExtra = invalid
	}

	if err := p.persistConfig(ctx, next); err != nil {
		return next, invalidExtra, fmt.Errorf("保存站点绑定失败: %s", SanitizeText(err.Error(), p.allSecretValues()...))
	}

	p.mu.Lock()
	p.cfg = next
	p.mu.Unlock()
	return next, invalidExtra, nil
}

func (p *CFSTPlugin) handleSaveSiteBindings(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body map[string]any
	if err := req.DecodeJSON(&body); err != nil {
		return pluginsdk.Fail("无效的站点绑定参数: " + err.Error())
	}
	if body == nil {
		body = map[string]any{}
	}

	idsRaw, hasIDs := body["selected_site_ids"]
	extraRaw, hasExtra := body["extra_domains"]
	applyNow := toBoolAny(body["apply_now"], false)

	next, invalidExtra, err := p.applySiteBindings(ctx, idsRaw, hasIDs, extraRaw, hasExtra)
	if err != nil {
		p.log("ERROR", err.Error())
		return pluginsdk.Fail(err.Error())
	}

	_, hostsStatus, resolvedDomains := p.buildSitesData(ctx, false)
	p.log("INFO", fmt.Sprintf("已更新加速站点绑定 sites=%d extra=%d resolved=%d", len(next.SelectedSiteIDs), len(next.ExtraDomains), len(resolvedDomains)))

	if invalidExtra == nil {
		invalidExtra = []string{}
	}

	respData := map[string]any{
		"selected_site_ids":     next.SelectedSiteIDs,
		"selected_site_domains": next.SelectedSiteDomains,
		"extra_domains":         next.ExtraDomains,
		"invalid_extra_domains": invalidExtra,
		"resolved_domains":      resolvedDomains,
		"hosts":                 hostsStatus,
	}

	if applyNow {
		p.mu.RLock()
		dataDir := p.dataDir
		p.mu.RUnlock()
		appliedAt, aerr := ApplyManagedHosts(next.HostsPath, dataDir, next.IPMode, next.CurrentIPv4, next.CurrentIPv6, resolvedDomains)
		if aerr != nil {
			p.log("WARN", "站点绑定已保存，但写入 Hosts 失败: "+aerr.Error())
			_, freshHosts, _ := p.buildSitesData(ctx, false)
			respData["hosts"] = freshHosts
			return pluginsdk.Fail(aerr.Error(), respData)
		}
		p.setLastAppliedAt(ctx, appliedAt)
		_, freshHosts, _ := p.buildSitesData(ctx, false)
		respData["hosts"] = freshHosts
		p.log("INFO", fmt.Sprintf("已应用站点绑定至受管 Hosts domains=%d", len(resolvedDomains)))
		return pluginsdk.OK(respData, fmt.Sprintf("已保存绑定并同步 %d 个域名至 Hosts", len(resolvedDomains)))
	}

	msg := fmt.Sprintf("已保存 %d 个加速域名绑定", len(resolvedDomains))
	if len(invalidExtra) > 0 {
		msg = fmt.Sprintf("已保存 %d 个有效域名（跳过 %d 个无效自定义条目）", len(resolvedDomains), len(invalidExtra))
	}
	return pluginsdk.OK(respData, msg)
}

func (p *CFSTPlugin) handleProbeSites(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		SiteIDs []int64 `json:"site_ids"`
	}
	_ = req.DecodeJSON(&body)

	sitesData, _, _ := p.buildSitesData(ctx, true)
	if len(sitesData.Sites) == 0 {
		return pluginsdk.Fail("当前没有可供探测的 Neo 站点")
	}

	filterSet := make(map[int64]bool, len(body.SiteIDs))
	for _, id := range body.SiteIDs {
		filterSet[id] = true
	}

	targets := make([]SiteBindingItem, 0, len(sitesData.Sites))
	for _, s := range sitesData.Sites {
		if !s.HostValid {
			continue
		}
		if len(filterSet) > 0 {
			if !filterSet[s.ID] {
				continue
			}
		} else if !s.Enabled {
			continue
		}
		targets = append(targets, s)
	}
	if len(targets) == 0 {
		return pluginsdk.Fail("未找到符合条件的有效启用站点可供探测")
	}

	p.mu.RLock()
	fn := p.probeFn
	hostClient := p.host
	p.mu.RUnlock()
	if fn == nil {
		fn = ProbeSitesCloudflare
	}

	results := fn(ctx, targets)
	cfCount := 0

	p.mu.Lock()
	if p.probeCache == nil {
		p.probeCache = make(map[int64]SiteProbeResult)
	}
	for _, r := range results {
		if r.Error == "" {
			p.probeCache[r.SiteID] = r
		}
		if r.IsCloudflare {
			cfCount++
		}
	}
	cacheSnap := make(map[int64]SiteProbeResult, len(p.probeCache))
	for k, v := range p.probeCache {
		cacheSnap[k] = v
	}
	p.mu.Unlock()

	if hostClient != nil {
		_ = hostClient.KVSet(ctx, kvKeyProbeCache, cacheSnap)
	}
	p.log("INFO", fmt.Sprintf("Cloudflare 站点探测完成 probed=%d cloudflare=%d", len(results), cfCount))

	return pluginsdk.OK(map[string]any{
		"probed":           len(results),
		"cloudflare_count": cfCount,
		"results":          results,
	}, fmt.Sprintf("探测完成：共检测 %d 个站点，发现 %d 个使用 Cloudflare CDN", len(results), cfCount))
}

func (p *CFSTPlugin) handleSpeedtestRun(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body map[string]any
	if len(req.Body) > 0 {
		if err := req.DecodeJSON(&body); err != nil {
			return pluginsdk.Fail("无效的测速参数: " + err.Error())
		}
	}
	if body == nil {
		body = map[string]any{}
	}

	// Convenience: if Tab 2 passes selected_site_ids / extra_domains directly, save bindings first.
	idsRaw, hasIDs := body["selected_site_ids"]
	extraRaw, hasExtra := body["extra_domains"]
	if hasIDs || hasExtra {
		if _, _, err := p.applySiteBindings(ctx, idsRaw, hasIDs, extraRaw, hasExtra); err != nil {
			return pluginsdk.Fail(err.Error())
		}
	}

	opts := SpeedtestRunOptions{Trigger: "manual"}
	if v, ok := body["ip_mode"]; ok {
		if s := strings.TrimSpace(toStringAny(v)); s != "" {
			opts.IPMode = NormalizeIPMode(s)
		}
	}
	if v, ok := body["apply_hosts"]; ok && v != nil {
		b := toBoolAny(v, true)
		opts.ApplyHosts = &b
	}
	if v, ok := body["disable_download"]; ok && v != nil {
		b := toBoolAny(v, false)
		opts.DisableDownload = &b
	}

	asyncMode := true
	if v, ok := body["async"]; ok && v != nil {
		asyncMode = toBoolAny(v, true)
	}

	if p.isTaskRunning() {
		return pluginsdk.JSON(http.StatusConflict, map[string]any{
			"success": false,
			"message": "当前已有优选或更新任务正在运行，请稍后再试或先取消",
			"data":    map[string]any{"task": p.snapshotTask()},
		})
	}

	if asyncMode {
		runID, ipMode, err := p.startSpeedtestAsync(opts)
		if err != nil {
			return pluginsdk.JSON(http.StatusConflict, map[string]any{
				"success": false,
				"message": err.Error(),
				"data":    map[string]any{"task": p.snapshotTask()},
			})
		}
		return pluginsdk.OK(map[string]any{
			"started": true,
			"run_id":  runID,
			"ip_mode": ipMode,
			"task":    p.snapshotTask(),
		}, "Cloudflare IP 优选任务已启动")
	}

	res, err := p.executeSpeedtestSync(ctx, opts)
	if err != nil {
		return pluginsdk.Fail(err.Error(), map[string]any{"task": p.snapshotTask()})
	}
	return pluginsdk.OK(res, "Cloudflare IP 优选任务完成")
}

func (p *CFSTPlugin) handleSpeedtestCancel() *pluginsdk.ActionResponse {
	cancelled := p.cancelActiveTask()
	if cancelled {
		p.log("WARN", "已请求取消正在执行的任务")
		return pluginsdk.OK(map[string]any{"cancelled": true, "task": p.snapshotTask()}, "已发送取消信号")
	}
	return pluginsdk.OK(map[string]any{"cancelled": false, "task": p.snapshotTask()}, "当前无运行中的任务")
}

func (p *CFSTPlugin) handleGetBinary(ctx context.Context, checkLatest bool) *pluginsdk.ActionResponse {
	p.mu.RLock()
	dataDir := p.dataDir
	asset := p.asset
	meta := p.binaryMeta
	p.mu.RUnlock()

	var status BinaryStatus
	if checkLatest && !p.isTaskRunning() {
		status, _ = p.ensureBinaryInstalled(ctx, "check", "")
	} else {
		status = InspectBinary(dataDir, meta, asset)
	}
	rp := p.resolveProxy(ctx)
	return pluginsdk.OK(map[string]any{
		"binary": status,
		"proxy":  rp.Diagnostics,
	})
}

func (p *CFSTPlugin) handleBinaryUpdate(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		Action  string `json:"action"`
		Version string `json:"version"`
		Async   *bool  `json:"async"`
	}
	if len(req.Body) > 0 {
		if err := req.DecodeJSON(&body); err != nil {
			return pluginsdk.Fail("无效的二进制更新参数: " + err.Error())
		}
	}

	action := strings.ToLower(strings.TrimSpace(body.Action))
	if action == "" {
		action = "install"
	}
	if action != "install" && action != "reinstall" && action != "check" {
		return pluginsdk.Fail("不支持的操作类型，请使用 install、reinstall 或 check")
	}

	if action == "check" {
		status, err := p.ensureBinaryInstalled(ctx, "check", body.Version)
		if err != nil {
			return pluginsdk.Fail(err.Error(), map[string]any{"started": false, "binary": status})
		}
		return pluginsdk.OK(map[string]any{"started": false, "binary": status}, "版本检查完成")
	}

	if p.isTaskRunning() {
		return pluginsdk.JSON(http.StatusConflict, map[string]any{
			"success": false,
			"message": "当前已有任务正在运行，无法同时更新 CFST 核心",
			"data":    map[string]any{"task": p.snapshotTask()},
		})
	}

	asyncMode := true
	if body.Async != nil {
		asyncMode = *body.Async
	}

	p.mu.RLock()
	ipMode := p.cfg.IPMode
	bgCtx := p.bgCtx
	p.mu.RUnlock()

	if asyncMode {
		taskCtx, _, err := p.beginTask(bgCtx, "binary_update", ipMode)
		if err != nil {
			return pluginsdk.JSON(http.StatusConflict, map[string]any{
				"success": false,
				"message": err.Error(),
				"data":    map[string]any{"task": p.snapshotTask()},
			})
		}
		p.bgWG.Add(1)
		go func() {
			defer p.bgWG.Done()
			if _, uerr := p.ensureBinaryInstalled(taskCtx, action, body.Version); uerr != nil {
				p.finishTask("failed", "CFST 下载失败", uerr.Error())
				return
			}
			p.finishTask("completed", "CFST 更新完成", "")
		}()

		p.mu.RLock()
		binStatus := InspectBinary(p.dataDir, p.binaryMeta, p.asset)
		p.mu.RUnlock()
		return pluginsdk.OK(map[string]any{
			"started": true,
			"binary":  binStatus,
			"task":    p.snapshotTask(),
		}, "已开始后台下载/更新 CFST 核心")
	}

	taskCtx, _, err := p.beginTask(ctx, "binary_update", ipMode)
	if err != nil {
		return pluginsdk.JSON(http.StatusConflict, map[string]any{
			"success": false,
			"message": err.Error(),
			"data":    map[string]any{"task": p.snapshotTask()},
		})
	}
	status, uerr := p.ensureBinaryInstalled(taskCtx, action, body.Version)
	if uerr != nil {
		p.finishTask("failed", "CFST 下载失败", uerr.Error())
		return pluginsdk.Fail(uerr.Error(), map[string]any{"started": false, "binary": status})
	}
	p.finishTask("completed", "CFST 更新完成", "")
	return pluginsdk.OK(map[string]any{"started": false, "binary": status}, "CFST 核心已就绪 ("+nonEmptyString(status.Version, defaultCFSTVersion)+")")
}

func (p *CFSTPlugin) handleGetHosts(ctx context.Context) *pluginsdk.ActionResponse {
	_, hostsStatus, _ := p.buildSitesData(ctx, false)
	return pluginsdk.OK(hostsStatus)
}

func (p *CFSTPlugin) handleHostsApply(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		IPv4    *string  `json:"ipv4"`
		IPv6    *string  `json:"ipv6"`
		Domains []string `json:"domains"`
	}
	if len(req.Body) > 0 {
		if err := req.DecodeJSON(&body); err != nil {
			return pluginsdk.Fail("无效的 Hosts 应用参数: " + err.Error())
		}
	}

	p.mu.RLock()
	next := p.cfg
	dataDir := p.dataDir
	resV4 := append([]SpeedResult{}, p.resultsV4...)
	resV6 := append([]SpeedResult{}, p.resultsV6...)
	p.mu.RUnlock()

	cfgChanged := false
	explicitV4 := false
	explicitV6 := false
	if body.IPv4 != nil {
		raw := strings.TrimSpace(*body.IPv4)
		if raw != "" {
			ip, ok := ValidateIPForFamily(raw, "ipv4")
			if !ok {
				return pluginsdk.Fail("指定的 IPv4 地址无效: " + raw)
			}
			explicitV4 = true
			if next.CurrentIPv4 != ip {
				next.CurrentIPv4 = ip
				cfgChanged = true
			}
		}
	}
	if body.IPv6 != nil {
		raw := strings.TrimSpace(*body.IPv6)
		if raw != "" {
			ip, ok := ValidateIPForFamily(raw, "ipv6")
			if !ok {
				return pluginsdk.Fail("指定的 IPv6 地址无效: " + raw)
			}
			explicitV6 = true
			if next.CurrentIPv6 != ip {
				next.CurrentIPv6 = ip
				cfgChanged = true
			}
		}
	}

	// If user explicitly picked an IPv6 candidate while in ipv4 mode (or vice versa),
	// promote and persist next.IPMode so subsequent GET /status and GET /sites report in_sync=true.
	if explicitV6 && next.IPMode == "ipv4" {
		if next.CurrentIPv4 != "" {
			next.IPMode = "dual"
		} else {
			next.IPMode = "ipv6"
		}
		cfgChanged = true
	}
	if explicitV4 && next.IPMode == "ipv6" {
		if next.CurrentIPv6 != "" {
			next.IPMode = "dual"
		} else {
			next.IPMode = "ipv4"
		}
		cfgChanged = true
	}

	if cfgChanged {
		if err := p.persistConfig(ctx, next); err != nil {
			return pluginsdk.Fail("更新当前优选 IP 配置失败: " + SanitizeText(err.Error(), p.allSecretValues()...))
		}
		p.mu.Lock()
		p.cfg = next
		p.resultsV4 = markActiveResult(p.resultsV4, next.CurrentIPv4)
		p.resultsV6 = markActiveResult(p.resultsV6, next.CurrentIPv6)
		resV4 = append([]SpeedResult{}, p.resultsV4...)
		resV6 = append([]SpeedResult{}, p.resultsV6...)
		p.mu.Unlock()
	}

	targetDomains := body.Domains
	if len(targetDomains) == 0 {
		targetDomains = p.resolveTargetDomains(ctx, false)
	} else {
		valid, invalid := ParseExtraDomains(targetDomains)
		if len(invalid) > 0 {
			return pluginsdk.Fail("指定的域名包含无效条目: " + strings.Join(invalid, ", "))
		}
		targetDomains = valid
	}

	activeSnap := buildActiveIPSnapshot(next, resV4, resV6)

	appliedAt, err := ApplyManagedHosts(next.HostsPath, dataDir, next.IPMode, next.CurrentIPv4, next.CurrentIPv6, targetDomains)
	if err != nil {
		p.log("WARN", "写入受管 Hosts 失败: "+err.Error())
		p.mu.RLock()
		lastApplied := p.lastAppliedAt
		p.mu.RUnlock()
		// ALWAYS include preview + docker_extra_hosts so UI opens copy fallback modal cleanly!
		hostsStatus, _, _ := InspectHosts(next.HostsPath, dataDir, next.IPMode, next.CurrentIPv4, next.CurrentIPv6, targetDomains, lastApplied)
		return pluginsdk.Fail(err.Error(), map[string]any{
			"hosts":  hostsStatus,
			"active": activeSnap,
		})
	}

	p.setLastAppliedAt(ctx, appliedAt)
	hostsStatus, _, _ := InspectHosts(next.HostsPath, dataDir, next.IPMode, next.CurrentIPv4, next.CurrentIPv6, targetDomains, appliedAt)
	p.log("INFO", fmt.Sprintf("手动应用受管 Hosts 成功 domains=%d mode=%s ipv4=%s ipv6=%s", len(targetDomains), next.IPMode, next.CurrentIPv4, next.CurrentIPv6))

	return pluginsdk.OK(map[string]any{
		"hosts":  hostsStatus,
		"active": activeSnap,
	}, fmt.Sprintf("已成功将 %d 个域名写入受管 Hosts", len(targetDomains)))
}

func (p *CFSTPlugin) handleHostsClear(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	cfg := p.cfg
	dataDir := p.dataDir
	p.mu.RUnlock()

	if err := ClearManagedHosts(cfg.HostsPath, dataDir); err != nil {
		p.log("ERROR", "清理受管 Hosts 失败: "+err.Error())
		_, hostsStatus, _ := p.buildSitesData(ctx, false)
		return pluginsdk.Fail(err.Error(), map[string]any{"hosts": hostsStatus})
	}
	p.log("INFO", "已清理受管 Hosts 区块（非托管系统条目保持不变）")
	_, hostsStatus, _ := p.buildSitesData(ctx, false)
	return pluginsdk.OK(map[string]any{"hosts": hostsStatus}, "已清理插件托管的 Hosts 条目")
}

func (p *CFSTPlugin) handleHostsRestore(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	cfg := p.cfg
	dataDir := p.dataDir
	p.mu.RUnlock()

	backupName, err := RestoreHostsBackup(cfg.HostsPath, dataDir)
	if err != nil {
		p.log("ERROR", "恢复 Hosts 备份失败: "+err.Error())
		_, hostsStatus, _ := p.buildSitesData(ctx, false)
		return pluginsdk.Fail(err.Error(), map[string]any{"hosts": hostsStatus})
	}
	p.log("INFO", "已从备份恢复 Hosts 文件: "+backupName)
	_, hostsStatus, _ := p.buildSitesData(ctx, false)
	return pluginsdk.OK(map[string]any{
		"restored_from": backupName,
		"hosts":         hostsStatus,
	}, "已从备份 ("+backupName+") 恢复 Hosts 文件")
}

func (p *CFSTPlugin) handleWorkflowRunSpeedtest(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	if !enabled {
		return pluginsdk.Fail("CloudflareSpeedTest 插件未启用")
	}

	params := extractWorkflowParams(req)
	opts := SpeedtestRunOptions{Trigger: "workflow"}
	if s := strings.TrimSpace(toStringAny(params["ip_mode"])); s != "" {
		opts.IPMode = NormalizeIPMode(s)
	}
	if v, ok := params["apply_hosts"]; ok && strings.TrimSpace(toStringAny(v)) != "" {
		b := toBoolAny(v, true)
		opts.ApplyHosts = &b
	}
	if v, ok := params["disable_download"]; ok && strings.TrimSpace(toStringAny(v)) != "" {
		b := toBoolAny(v, false)
		opts.DisableDownload = &b
	}

	res, err := p.executeSpeedtestSync(ctx, opts)
	if err != nil {
		return pluginsdk.Fail(err.Error())
	}
	p.log("INFO", fmt.Sprintf("[WORKFLOW] run_speedtest ipv4=%s ipv6=%s hosts_applied=%v", res.BestIPv4, res.BestIPv6, res.HostsApplied))
	return pluginsdk.OK(res, "工作流 Cloudflare IP 优选执行完成")
}

func (p *CFSTPlugin) handleWorkflowApplyHosts(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	if !enabled {
		return pluginsdk.Fail("CloudflareSpeedTest 插件未启用")
	}
	params := extractWorkflowParams(req)
	var ipV4Ptr, ipV6Ptr *string
	if s := strings.TrimSpace(toStringAny(params["ipv4"])); s != "" {
		ipV4Ptr = &s
	}
	if s := strings.TrimSpace(toStringAny(params["ipv6"])); s != "" {
		ipV6Ptr = &s
	}
	inner := &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/hosts/apply",
		Body:   mustMarshalJSON(map[string]any{"ipv4": ipV4Ptr, "ipv6": ipV6Ptr}),
	}
	return p.handleHostsApply(ctx, inner)
}

func (p *CFSTPlugin) handleMCPGetStatus(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	p.mu.RLock()
	cfg := p.cfg
	dataDir := p.dataDir
	asset := p.asset
	binMeta := p.binaryMeta
	resV4 := append([]SpeedResult{}, p.resultsV4...)
	resV6 := append([]SpeedResult{}, p.resultsV6...)
	p.mu.RUnlock()

	_, hostsStatus, resolvedDomains := p.buildSitesData(ctx, false)
	binStatus := InspectBinary(dataDir, binMeta, asset)
	rp := p.resolveProxy(ctx)
	active := buildActiveIPSnapshot(cfg, resV4, resV6)

	p.log("INFO", fmt.Sprintf("[MCP] get_cfst_status actor=%s", nonEmptyString(req.Actor, "mcp")))
	return pluginsdk.OK(map[string]any{
		"enabled":                cfg.Enabled,
		"ip_mode":                cfg.IPMode,
		"active":                 active,
		"resolved_domains":       resolvedDomains,
		"hosts_in_sync":          hostsStatus.InSync,
		"hosts_writable":         hostsStatus.Writable,
		"hosts_in_docker":        hostsStatus.InDocker,
		"hosts_external_mounted": hostsStatus.ExternalHostsMounted,
		"hosts_path":             hostsStatus.Path,
		"binary_installed":       binStatus.Installed,
		"binary_version":         binStatus.Version,
		"proxy":                  rp.Diagnostics,
		"task":                   p.snapshotTask(),
	})
}

func (p *CFSTPlugin) handleMCPListResults(req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		Family string `json:"family"`
		Limit  int    `json:"limit"`
	}
	_ = req.DecodeJSON(&body)
	family := strings.ToLower(strings.TrimSpace(body.Family))
	if family == "" {
		family = "all"
	}
	limit := body.Limit
	if limit <= 0 || limit > maxStoredResults {
		limit = 10
	}

	p.mu.RLock()
	resV4 := append([]SpeedResult{}, p.resultsV4...)
	resV6 := append([]SpeedResult{}, p.resultsV6...)
	p.mu.RUnlock()

	if len(resV4) > limit {
		resV4 = resV4[:limit]
	}
	if len(resV6) > limit {
		resV6 = resV6[:limit]
	}

	outV4 := []SpeedResult{}
	outV6 := []SpeedResult{}
	switch family {
	case "ipv4":
		outV4 = resV4
	case "ipv6":
		outV6 = resV6
	default:
		outV4 = resV4
		outV6 = resV6
	}

	p.log("INFO", fmt.Sprintf("[MCP] list_cfst_results actor=%s family=%s count=%d", nonEmptyString(req.Actor, "mcp"), family, len(outV4)+len(outV6)))
	return pluginsdk.OK(map[string]any{
		"family": family,
		"count":  len(outV4) + len(outV6),
		"ipv4":   outV4,
		"ipv6":   outV6,
	})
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

func mustMarshalJSON(v any) []byte {
	// Lightweight inline serialization for workflow -> handler delegation without extra imports.
	var parts []string
	if m, ok := v.(map[string]any); ok {
		for k, val := range m {
			if sp, ok := val.(*string); ok && sp != nil {
				parts = append(parts, fmt.Sprintf("%q:%q", k, *sp))
			}
		}
	}
	return []byte("{" + strings.Join(parts, ",") + "}")
}

func parseExtraDomainsText(raw string) (valid []string, invalid []string) {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line != "" {
			cleaned = append(cleaned, line)
		}
	}
	if len(cleaned) == 0 {
		return []string{}, []string{}
	}
	return ParseExtraDomains(strings.Join(cleaned, "\n"))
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
