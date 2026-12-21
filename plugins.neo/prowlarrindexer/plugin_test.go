package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestValidation(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile failed: %v", err)
	}
	if m.ID != "ProwlarrIndexer" {
		t.Fatalf("unexpected id: %s", m.ID)
	}
	if m.Version != "1.0.0" {
		t.Fatalf("unexpected version: %s", m.Version)
	}
	if len(m.SidebarNav) != 0 {
		t.Fatalf("expected no sidebar_nav, got %d", len(m.SidebarNav))
	}
	if len(m.Permissions) != 7 {
		t.Fatalf("expected 7 permissions, got %d (%v)", len(m.Permissions), m.Permissions)
	}
	if m.HasPermission(pluginsdk.PermUIESM) {
		t.Fatalf("expected ui:esm permission to be removed, got %v", m.Permissions)
	}
	if !m.HTTPProxy.Enabled || len(m.HTTPProxy.Routes) != 8 {
		t.Fatalf("unexpected http_proxy config: %+v", m.HTTPProxy)
	}
	if m.HTTPProxy.Routes[0].Prefix != "/ping" || m.HTTPProxy.Routes[0].MinRole != "user" {
		t.Fatalf("first route must be /ping (min_role=user): %+v", m.HTTPProxy.Routes[0])
	}
	if len(m.MCPTools) != 2 || len(m.WorkflowActions) != 2 || len(m.Exports) != 3 {
		t.Fatalf("unexpected extensions: mcp=%d wf=%d exports=%d", len(m.MCPTools), len(m.WorkflowActions), len(m.Exports))
	}
	if m.UI.Mode != pluginsdk.RenderModeJSONSchema {
		t.Fatalf("expected json_schema UI mode, got %s", m.UI.Mode)
	}
	if m.UI.ESMEntry != "" || m.UI.IframeEntry != "" {
		t.Fatalf("expected empty esm_entry and iframe_entry for json_schema mode, got esm=%q iframe=%q", m.UI.ESMEntry, m.UI.IframeEntry)
	}
}

func TestSanitizeURL(t *testing.T) {
	raw := "Get \"http://192.168.1.10:9696/api/v1/indexer/12/newznab?t=search&apikey=supersecret123&q=matrix\" failed for user:pass@host"
	got := SanitizeURL(raw, "supersecret123")
	if strings.Contains(got, "supersecret123") {
		t.Fatalf("apikey leaked in sanitized output: %s", got)
	}
	if strings.Contains(got, "pass@") {
		t.Fatalf("password leaked in sanitized output: %s", got)
	}
	if !strings.Contains(got, "apikey=***") {
		t.Fatalf("expected masked apikey=***, got: %s", got)
	}
}

func TestRingBufferCapacityAndSanitization(t *testing.T) {
	rb := NewLogRingBuffer(maxLogEntries)
	for i := 0; i < 100; i++ {
		rb.Append("INFO", "GET http://nas:9696/api?apikey=secret9999", "secret9999")
	}
	snap := rb.Snapshot()
	if len(snap) != maxLogEntries {
		t.Fatalf("expected %d entries, got %d", maxLogEntries, len(snap))
	}
	for _, entry := range snap {
		if strings.Contains(entry.Line, "secret9999") {
			t.Fatalf("secret leaked in log ring buffer: %s", entry.Line)
		}
	}
}

func newMockProwlarrServer(t *testing.T, expectedKey string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != expectedKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Unauthorized"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/system/status":
			_, _ = w.Write([]byte(`{"version":"1.24.3.4754"}`))
		case "/api/v1/indexer":
			_, _ = w.Write([]byte(`[
				{
					"id": 12,
					"name": "IPTorrents",
					"enable": true,
					"privacy": "private",
					"capabilities": {
						"categories": [
							{"id": 2000, "name": "Movies", "subCategories": [{"id": 2040, "name": "Movies/HD"}]},
							{"id": 5000, "name": "TV"}
						]
					}
				},
				{
					"id": 15,
					"name": "TorrentLeech",
					"enable": true,
					"privacy": "semiPrivate"
				},
				{
					"id": 21,
					"name": "1337x",
					"enable": true,
					"privacy": "public",
					"capabilities": {"categories": [{"id": 2000, "name": "Movies"}]}
				},
				{
					"id": 22,
					"name": "AdultTracker",
					"enable": true,
					"privacy": "private",
					"capabilities": {"categories": [{"id": 6000, "name": "XXX"}, {"id": 6040, "name": "XXX/x264"}]}
				},
				{
					"id": 25,
					"name": "Redacted",
					"enable": true,
					"privacy": "private",
					"capabilities": {"categories": [{"id": 3000, "name": "Audio"}, {"id": 3010, "name": "Audio/MP3"}]}
				},
				{
					"id": 30,
					"name": "DisabledTracker",
					"enable": false,
					"privacy": "private",
					"capabilities": {"categories": [{"id": 2000, "name": "Movies"}]}
				}
			]`))
		case "/api/v1/indexer/15":
			_, _ = w.Write([]byte(`{
				"id": 15,
				"name": "TorrentLeech",
				"enable": true,
				"privacy": "semiPrivate",
				"capabilities": {
					"categories": [
						{"id": 2000, "name": "Movies"},
						{"id": 6000, "name": "XXX"}
					]
				}
			}`))
		case "/api/v1/search":
			_, _ = w.Write([]byte(`[
				{
					"title": "The.Matrix.1999.2160p.UHD.BluRay.REMUX.HEVC-TEST",
					"sortTitle": "Matrix 1999",
					"downloadUrl": "http://127.0.0.1/dl/123.torrent",
					"infoUrl": "https://tracker.example/details.php?id=123",
					"size": 52428800000,
					"seeders": 42,
					"leechers": 3,
					"grabs": 120,
					"publishDate": "2026-10-01T12:00:00Z",
					"imdbId": 133093,
					"indexerId": 12,
					"indexer": "IPTorrents",
					"indexerFlags": ["g_freeleech", "g_doubleupload"],
					"categories": [{"id": 2000, "name": "Movies"}]
				}
			]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestSyncFilteringAndMusicToggle(t *testing.T) {
	const apiKey = "prowlarr-secret-key-001"
	srv := newMockProwlarrServer(t, apiKey)
	defer srv.Close()

	cli := NewProwlarrClient(srv.URL, apiKey, false)

	// music_enabled = false: keeps private (12) and semiPrivate (15 mixed w/ XXX), filters public (21), pure XXX (22), music-only (25)
	recs, stats, err := cli.FetchAndFilterIndexers(context.Background(), false)
	if err != nil {
		t.Fatalf("FetchAndFilterIndexers failed: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 indexers with music disabled, got %d (%+v)", len(recs), recs)
	}
	if stats.FilteredPublic != 1 || stats.FilteredXXX != 1 || stats.FilteredMusic != 1 {
		t.Fatalf("unexpected filter stats: %+v", stats)
	}
	if recs[0].Domain != "prowlarr_indexer.12" || recs[1].Domain != "prowlarr_indexer.15" {
		t.Fatalf("unexpected domains: %s, %s", recs[0].Domain, recs[1].Domain)
	}

	// music_enabled = true: includes Redacted (25)
	recsMusic, statsMusic, err := cli.FetchAndFilterIndexers(context.Background(), true)
	if err != nil {
		t.Fatalf("FetchAndFilterIndexers(music=true) failed: %v", err)
	}
	if len(recsMusic) != 3 || statsMusic.FilteredMusic != 0 {
		t.Fatalf("expected 3 indexers with music enabled, got %d stats=%+v", len(recsMusic), statsMusic)
	}
}

func TestHotOverlayExportAndSHA256(t *testing.T) {
	indexers := []IndexerRecord{
		{
			ID:         "Prowlarr索引器-IPTorrents",
			IndexerID:  "12",
			Name:       "IPTorrents",
			SiteName:   "Prowlarr索引器-IPTorrents",
			Domain:     "prowlarr_indexer.12",
			URL:        "http://192.168.1.10:9696/api/v1/indexer/12",
			Privacy:    "private",
			Categories: []string{"movie", "tv"},
		},
	}
	synced := map[string]pluginsdk.SiteSummary{
		"prowlarr_indexer.12": {ID: 7, Name: "IPTorrents", Domain: "prowlarr_indexer.12", Enabled: true},
	}

	exp, err := BuildHotOverlay("http://192.168.1.10:9696", "secret_abc", indexers, synced, false)
	if err != nil {
		t.Fatalf("BuildHotOverlay failed: %v", err)
	}
	if exp.SiteCount != 1 || exp.SyncedCount != 1 {
		t.Fatalf("unexpected counts: site=%d synced=%d", exp.SiteCount, exp.SyncedCount)
	}

	var overlay HotOverlayConfig
	if err := json.Unmarshal([]byte(exp.NeoSitesJSON), &overlay); err != nil {
		t.Fatalf("invalid neo.sites.json: %v", err)
	}
	def := overlay.Supplements["prowlarr_indexer.12"]
	if def == nil || !def.Public || def.Encoding != "UTF-8" || def.Language != "en" {
		t.Fatalf("unexpected site definition: %+v", def)
	}
	if !strings.Contains(def.RSSSearchURL, "q={keyword}") || !strings.Contains(def.RSSSearchURL, "t=search") {
		t.Fatalf("expected literal {keyword} in rss_search_url, got: %s", def.RSSSearchURL)
	}

	var mf HotManifest
	if err := json.Unmarshal([]byte(exp.ManifestJSON), &mf); err != nil {
		t.Fatalf("invalid manifest.json: %v", err)
	}
	sum := sha256.Sum256([]byte(exp.NeoSitesJSON))
	wantHex := hex.EncodeToString(sum[:])
	if mf.Files["neo.sites.json"] != wantHex || exp.SHA256 != wantHex {
		t.Fatalf("sha256 mismatch: manifest=%s export=%s want=%s", mf.Files["neo.sites.json"], exp.SHA256, wantHex)
	}
}

func TestPluginActionsAndProxySecurity(t *testing.T) {
	const apiKey = "prowlarr-secret-xyz987"
	srv := newMockProwlarrServer(t, apiKey)
	defer srv.Close()

	p := NewProwlarrPlugin()
	ctx := context.Background()
	initResp, err := p.Init(ctx, nil, pluginsdk.InitRequest{
		PluginID: "ProwlarrIndexer",
		Config: map[string]any{
			"enabled":       true,
			"host":          srv.URL,
			"api_key":       apiKey,
			"music_enabled": false,
		},
	})
	if err != nil || !initResp.OK {
		t.Fatalf("Init failed: %v %+v", err, initResp)
	}

	// Test /test
	testResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/test",
		Role:   "admin",
	})
	if testResp.StatusCode != http.StatusOK || !strings.Contains(string(testResp.Body), `"online":true`) {
		t.Fatalf("/test failed: %s", string(testResp.Body))
	}

	// Test /sync
	syncResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/sync",
		Role:   "admin",
	})
	if !strings.Contains(string(syncResp.Body), `"total":2`) {
		t.Fatalf("/sync unexpected body: %s", string(syncResp.Body))
	}

	// Test /status never leaks raw APIKey and reports json_schema render_mode
	statusResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodGet,
		Action: "/status",
		Role:   "admin",
	})
	if strings.Contains(string(statusResp.Body), apiKey) {
		t.Fatalf("/status leaked raw api key!")
	}
	if !strings.Contains(string(statusResp.Body), `"render_mode":"json_schema"`) {
		t.Fatalf("/status missing json_schema render_mode: %s", string(statusResp.Body))
	}
	if !strings.Contains(string(statusResp.Body), "UDS 握手完成 api_version=1") {
		t.Fatalf("/status missing ring buffer init log: %s", string(statusResp.Body))
	}

	// Test GET /config initializes declarative form baseline without leaking raw APIKey
	cfgResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodGet,
		Action: "/config",
		Role:   "admin",
	})
	if strings.Contains(string(cfgResp.Body), apiKey) {
		t.Fatalf("GET /config leaked raw api key!")
	}
	for _, wantKey := range []string{`"api_key":""`, `"trial_keyword":""`, `"trial_mtype":""`, `"trial_indexer":""`} {
		if !strings.Contains(string(cfgResp.Body), wantKey) {
			t.Fatalf("GET /config missing %s: %s", wantKey, string(cfgResp.Body))
		}
	}

	// Test /rss-url forbids non-admin and succeeds for admin
	userRSS := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodGet,
		Action: "/rss-url",
		Query:  map[string]string{"indexer_id": "12"},
		Role:   "user",
	})
	if userRSS.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin /rss-url, got %d", userRSS.StatusCode)
	}
	adminRSS := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodGet,
		Action: "/rss-url",
		Query:  map[string]string{"indexer_id": "12"},
		Role:   "admin",
	})
	if adminRSS.StatusCode != http.StatusOK || !strings.Contains(string(adminRSS.Body), "/api/v1/indexer/12/newznab") {
		t.Fatalf("admin /rss-url failed: %s", string(adminRSS.Body))
	}

	// Test /trial-search with standard keys and DeclarativeRenderer form aliases
	trialResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/trial-search",
		Body:   []byte(`{"keyword":"The Matrix","mtype":"movie"}`),
		Role:   "admin",
	})
	if !strings.Contains(string(trialResp.Body), `"downloadvolumefactor":0`) || !strings.Contains(string(trialResp.Body), `"uploadvolumefactor":2`) {
		t.Fatalf("/trial-search promotion parsing mismatch: %s", string(trialResp.Body))
	}

	aliasTrialResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/trial-search",
		Body:   []byte(`{"trial_keyword":"The Matrix","trial_mtype":"movie","trial_indexer":"12"}`),
		Role:   "admin",
	})
	var aliasTrialEnv struct {
		Success bool `json:"success"`
		Data    struct {
			Total int              `json:"total"`
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(aliasTrialResp.Body, &aliasTrialEnv); err != nil || !aliasTrialEnv.Success || len(aliasTrialEnv.Data.Items) != 1 {
		t.Fatalf("/trial-search with declarative aliases failed: err=%v body=%s", err, string(aliasTrialResp.Body))
	}
	if _, hasMediaTag := aliasTrialEnv.Data.Items[0]["media_tag"]; !hasMediaTag {
		t.Fatalf("/trial-search item missing media_tag: %+v", aliasTrialEnv.Data.Items[0])
	}
	if sz, ok := aliasTrialEnv.Data.Items[0]["size"].(float64); !ok || sz <= 0 {
		t.Fatalf("/trial-search item missing numeric size: %+v", aliasTrialEnv.Data.Items[0])
	}
	if gotTag := formatMediaTag(&NeoLexInfo{Type: "movie", Title: "The Matrix", Year: "1999"}); gotTag != "电影 · The Matrix (1999)" {
		t.Fatalf("unexpected formatMediaTag output: %q", gotTag)
	}

	mcpResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/mcp/search_torrents",
		Body:   []byte(`{"keyword":"tt0133093"}`),
		Actor:  "alice",
		Role:   "user",
	})
	if !strings.Contains(string(mcpResp.Body), `"count":1`) {
		t.Fatalf("/mcp/search_torrents failed: %s", string(mcpResp.Body))
	}

	wfResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/workflow/search",
		Body:   []byte(`{"action_id":"search","params":{"keyword":"The Matrix"}}`),
	})
	if !strings.Contains(string(wfResp.Body), `"success":true`) || !strings.Contains(string(wfResp.Body), `"count":1`) {
		t.Fatalf("/workflow/search failed: %s", string(wfResp.Body))
	}

	pollResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/workflow/poll_rss",
		Body:   []byte(`{"action_id":"poll_rss","params":{"limit":10}}`),
	})
	if !strings.Contains(string(pollResp.Body), `"success":true`) {
		t.Fatalf("/workflow/poll_rss failed: %s", string(pollResp.Body))
	}

	// Test ServeProxyHTTP /ping
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.Header.Set(pluginsdk.HeaderRole, "admin")
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "pong") {
		t.Fatalf("ServeProxyHTTP /ping failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Test UISchema (json_schema native declarative UI, zero secret leakage)
	schema, err := p.UISchema(ctx)
	if err != nil {
		t.Fatalf("UISchema failed: %v", err)
	}
	if schema.RenderMode != pluginsdk.RenderModeJSONSchema || schema.ESMEntry != "" {
		t.Fatalf("expected json_schema with empty ESMEntry, got mode=%q esm=%q", schema.RenderMode, schema.ESMEntry)
	}
	if len(schema.KPIs) != 4 || len(schema.HeaderActions) != 4 || len(schema.Tabs) != 4 {
		t.Fatalf("unexpected UISchema layout: kpis=%d header_actions=%d tabs=%d", len(schema.KPIs), len(schema.HeaderActions), len(schema.Tabs))
	}
	schemaBytes, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshal UISchema failed: %v", err)
	}
	if strings.Contains(string(schemaBytes), apiKey) {
		t.Fatalf("UISchema leaked raw api key!")
	}
	if !strings.Contains(string(schemaBytes), "apikey=***") {
		t.Fatalf("UISchema missing sanitized Torznab template preview")
	}
	var rawSchema struct {
		HeaderActions []map[string]any `json:"header_actions"`
		Tabs          []struct {
			Sections []struct {
				Actions []map[string]any `json:"actions"`
			} `json:"sections"`
		} `json:"tabs"`
	}
	if err := json.Unmarshal(schemaBytes, &rawSchema); err != nil {
		t.Fatalf("unmarshal raw UISchema failed: %v", err)
	}
	formSubmitButtons := map[string]bool{
		"run_trial_search":     true,
		"test_form_connection": true,
	}
	sawFormTestBtn := false
	checkButtons := func(buttons []map[string]any) {
		for _, btn := range buttons {
			id, _ := btn["id"].(string)
			if id == "test_form_connection" {
				sawFormTestBtn = true
				if refresh, _ := btn["refresh_after"].(bool); refresh {
					t.Fatalf("test_form_connection must not set refresh_after=true (would wipe unsaved form inputs)")
				}
			}
			if btn["method"] != http.MethodPost {
				continue
			}
			pl, hasPayload := btn["payload"].(map[string]any)
			if formSubmitButtons[id] {
				if hasPayload && len(pl) > 0 {
					t.Fatalf("form-submitting button %q must omit payload so DeclarativeRenderer posts formValues", id)
				}
			} else if !hasPayload || len(pl) == 0 {
				t.Fatalf("non-form POST button %q must serialize a non-empty payload (not omitted by omitempty)", id)
			}
		}
	}
	checkButtons(rawSchema.HeaderActions)
	for _, tab := range rawSchema.Tabs {
		for _, sec := range tab.Sections {
			checkButtons(sec.Actions)
		}
	}
	if !sawFormTestBtn {
		t.Fatalf("expected test_form_connection action button in UISchema")
	}
	if err := p.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}
