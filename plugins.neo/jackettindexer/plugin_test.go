package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestJackettManifestValidation(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile failed: %v", err)
	}
	if m.ID != "JackettIndexer" || m.Version != "1.0.0" {
		t.Fatalf("unexpected manifest identity: id=%s version=%s", m.ID, m.Version)
	}
	if len(m.SidebarNav) != 0 {
		t.Fatalf("expected no sidebar_nav, got %d", len(m.SidebarNav))
	}
	if len(m.Permissions) != 8 {
		t.Fatalf("expected 8 permissions, got %d (%v)", len(m.Permissions), m.Permissions)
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
	if m.UI.Mode != pluginsdk.RenderModeHybrid {
		t.Fatalf("expected hybrid UI mode, got %s", m.UI.Mode)
	}
	if m.UI.IframeEntry != "ui/panel.html" || strings.HasSuffix(strings.ToLower(m.UI.IframeEntry), "/index.html") {
		t.Fatalf("expected non-index.html iframe_entry (ui/panel.html) to avoid http.ServeFile 301 redirect, got %q", m.UI.IframeEntry)
	}
	if st, err := os.Stat(m.UI.IframeEntry); err != nil || st.IsDir() {
		t.Fatalf("iframe_entry file missing or directory: %q (%v)", m.UI.IframeEntry, err)
	}
}

func TestParseTorznabFeedAndErrorXML(t *testing.T) {
	feedXML := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <title>IPTorrents</title>
    <item>
      <title>Inception.2010.2160p.UHD.BluRay.x265-GROUP</title>
      <guid>https://ipt.example/details?id=901</guid>
      <comments>https://ipt.example/details?id=901</comments>
      <pubDate>Thu, 15 Jun 2026 12:34:56 +0000</pubDate>
      <size>21474836480</size>
      <description>Inception 4K HDR</description>
      <category>2040</category>
      <enclosure url="http://127.0.0.1:9117/dl/ipt/901.torrent" length="21474836480" type="application/x-bittorrent" />
      <torznab:attr name="seeders" value="88" />
      <torznab:attr name="peers" value="100" />
      <torznab:attr name="grabs" value="412" />
      <torznab:attr name="imdbid" value="1375666" />
      <torznab:attr name="downloadvolumefactor" value="0" />
      <torznab:attr name="uploadvolumefactor" value="2" />
    </item>
  </channel>
</rss>`
	items, err := ParseTorznabFeedXML(strings.NewReader(feedXML), "Jackett索引器-IPTorrents", "iptorrents", false)
	if err != nil {
		t.Fatalf("ParseTorznabFeedXML failed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	it := items[0]
	if it.Seeders != 88 || it.Peers != 12 || it.Grabs != 412 {
		t.Fatalf("unexpected peer math: seeders=%d peers=%d grabs=%d", it.Seeders, it.Peers, it.Grabs)
	}
	if it.IMDBID != "tt1375666" || it.DownloadVolumeFactor != 0 || it.UploadVolumeFactor != 2 {
		t.Fatalf("unexpected imdb/promo: imdb=%s dl=%.1f ul=%.1f", it.IMDBID, it.DownloadVolumeFactor, it.UploadVolumeFactor)
	}
	if it.Category != "movie" {
		t.Fatalf("expected category movie, got %s", it.Category)
	}

	errXML := `<?xml version="1.0" encoding="UTF-8"?><error code="100" description="Invalid API Key" />`
	_, feedErr := ParseTorznabFeedXML(strings.NewReader(errXML), "test", "test", false)
	if feedErr == nil || !strings.Contains(feedErr.Error(), "Invalid API Key") {
		t.Fatalf("expected TorznabError, got: %v", feedErr)
	}
}

func newMockJackettServer(t *testing.T, expectedKey string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != expectedKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`<error code="100" description="Invalid API Key" />`))
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		tParam := r.URL.Query().Get("t")

		switch r.URL.Path {
		case "/api/v2.0/indexers/all/results/torznab/api":
			if tParam == "indexers" {
				_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<indexers>
  <indexer id="iptorrents" type="private" configured="true">
    <title>IPTorrents</title>
    <language>en-US</language>
    <caps><categories><category id="2000" name="Movies"><subcat id="2040" name="Movies/HD"/></category><category id="5000" name="TV"/></categories></caps>
  </indexer>
  <indexer id="torrentleech" type="semi-public" configured="true">
    <title>TorrentLeech</title>
    <language>en-US</language>
  </indexer>
  <indexer id="1337x" type="public" configured="true">
    <title>1337x</title>
    <caps><categories><category id="2000" name="Movies"/></categories></caps>
  </indexer>
  <indexer id="adultsite" type="private" configured="true">
    <title>AdultSite</title>
    <caps><categories><category id="6000" name="XXX"/><category id="6040" name="XXX/x264"/></categories></caps>
  </indexer>
  <indexer id="redacted" type="" configured="true">
    <title>Redacted</title>
    <caps><categories><category id="3000" name="Audio"/></categories></caps>
  </indexer>
</indexers>`))
				return
			}
		case "/api/v2.0/indexers/torrentleech/results/torznab/api":
			if tParam == "caps" {
				_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<caps><categories><category id="2000" name="Movies"/><category id="6000" name="XXX"/></categories></caps>`))
				return
			}
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel><item>
    <title>The.Matrix.1999.1080p.BluRay-TL</title>
    <enclosure url="http://127.0.0.1:9117/dl/tl/1.torrent" length="10737418240" />
    <torznab:attr name="seeders" value="25" />
    <torznab:attr name="peers" value="30" />
    <torznab:attr name="downloadvolumefactor" value="0" />
  </item></channel>
</rss>`))
			return
		case "/api/v2.0/indexers/iptorrents/results/torznab/api":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel><item>
    <title>The.Matrix.1999.2160p.UHD.BluRay-IPT</title>
    <enclosure url="http://127.0.0.1:9117/dl/ipt/2.torrent" length="32212254720" />
    <torznab:attr name="seeders" value="60" />
    <torznab:attr name="peers" value="65" />
    <torznab:attr name="imdbid" value="0133093" />
  </item></channel>
</rss>`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

func TestJackettSyncFilteringAndConcurrentSearch(t *testing.T) {
	const apiKey = "jackett-secret-token-77"
	srv := newMockJackettServer(t, apiKey)
	defer srv.Close()

	cli := NewJackettClient(srv.URL, apiKey, false)
	recs, stats, err := cli.FetchAndFilterIndexers(context.Background(), false)
	if err != nil {
		t.Fatalf("FetchAndFilterIndexers failed: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 indexers (iptorrents + torrentleech), got %d (%+v)", len(recs), recs)
	}
	if stats.FilteredPublic != 1 || stats.FilteredXXX != 1 || stats.FilteredMusic != 1 {
		t.Fatalf("unexpected filter stats: %+v", stats)
	}

	// Verify music_enabled = true retains Redacted (with empty type normalized to private)
	recsMusic, statsMusic, err := cli.FetchAndFilterIndexers(context.Background(), true)
	if err != nil {
		t.Fatalf("FetchAndFilterIndexers(music=true) failed: %v", err)
	}
	if len(recsMusic) != 3 || statsMusic.FilteredMusic != 0 {
		t.Fatalf("expected 3 indexers with music enabled, got %d stats=%+v", len(recsMusic), statsMusic)
	}

	// Concurrent Torznab search
	items, err := cli.Search(context.Background(), "The Matrix", recs, "movie", false, 0, false)
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 merged search items, got %d", len(items))
	}
}

func TestJackettOverlayExportAndPluginActions(t *testing.T) {
	const apiKey = "jackett-secret-abc999"
	srv := newMockJackettServer(t, apiKey)
	defer srv.Close()

	p := NewJackettPlugin()
	ctx := context.Background()
	_, err := p.Init(ctx, nil, pluginsdk.InitRequest{
		PluginID: "JackettIndexer",
		Config: map[string]any{
			"enabled": true,
			"host":    srv.URL,
			"api_key": apiKey,
		},
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer func() { _ = p.Stop(ctx) }()

	syncResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/sync",
		Role:   "admin",
	})
	if !strings.Contains(string(syncResp.Body), `"total":2`) {
		t.Fatalf("/sync failed: %s", string(syncResp.Body))
	}

	statusResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodGet,
		Action: "/status",
		Role:   "admin",
	})
	if strings.Contains(string(statusResp.Body), apiKey) {
		t.Fatalf("/status leaked raw apiKey")
	}

	// /rss-url guard
	userRSS := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodGet,
		Action: "/rss-url",
		Query:  map[string]string{"indexer_id": "iptorrents"},
		Role:   "user",
	})
	if userRSS.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for user /rss-url, got %d", userRSS.StatusCode)
	}
	adminRSS := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodGet,
		Action: "/rss-url",
		Query:  map[string]string{"indexer_id": "iptorrents"},
		Role:   "admin",
	})
	if !strings.Contains(string(adminRSS.Body), "/api/v2.0/indexers/iptorrents/results/torznab/api") {
		t.Fatalf("admin /rss-url failed: %s", string(adminRSS.Body))
	}

	// Export neo.sites.json + manifest.json SHA-256
	expResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodGet,
		Action: "/export-overlay",
		Role:   "admin",
	})
	var env struct {
		Success bool             `json:"success"`
		Data    HotOverlayExport `json:"data"`
	}
	if err := json.Unmarshal(expResp.Body, &env); err != nil || !env.Success {
		t.Fatalf("export-overlay failed: %v %s", err, string(expResp.Body))
	}
	sum := sha256.Sum256([]byte(env.Data.NeoSitesJSON))
	if env.Data.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha256 mismatch")
	}
	if !strings.Contains(env.Data.NeoSitesJSON, "jackett_indexer.iptorrents") || !strings.Contains(env.Data.NeoSitesJSON, "q={keyword}") {
		t.Fatalf("unexpected neo.sites.json: %s", env.Data.NeoSitesJSON)
	}

	// /trial-search, /workflow/search, /workflow/poll_rss, /mcp/search_torrents, /mcp/list_indexers
	trialResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/trial-search",
		Body:   []byte(`{"keyword":"tt0133093"}`),
		Role:   "admin",
	})
	if !strings.Contains(string(trialResp.Body), `"total":2`) {
		t.Fatalf("/trial-search failed: %s", string(trialResp.Body))
	}

	wfResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/workflow/poll_rss",
		Body:   []byte(`{"action_id":"poll_rss","params":{"indexer_id":"iptorrents","limit":5}}`),
	})
	if !strings.Contains(string(wfResp.Body), `"success":true`) {
		t.Fatalf("/workflow/poll_rss failed: %s", string(wfResp.Body))
	}

	mcpList := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/mcp/list_indexers",
		Body:   []byte(`{"privacy":"private"}`),
		Actor:  "alice",
		Role:   "user",
	})
	if !strings.Contains(string(mcpList.Body), `"count":1`) {
		t.Fatalf("/mcp/list_indexers failed: %s", string(mcpList.Body))
	}

	// Test ServeProxyHTTP /ping
	rec := httptest.NewRecorder()
	httpReq := httptest.NewRequest(http.MethodGet, "/ping", nil)
	httpReq.Header.Set(pluginsdk.HeaderRole, "user")
	p.ServeProxyHTTP(rec, httpReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "pong") {
		t.Fatalf("ServeProxyHTTP /ping failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Test UISchema
	schema, err := p.UISchema(ctx)
	if err != nil || schema.RenderMode != pluginsdk.RenderModeHybrid || len(schema.KPIs) != 4 {
		t.Fatalf("unexpected UISchema: err=%v schema=%+v", err, schema)
	}
}
