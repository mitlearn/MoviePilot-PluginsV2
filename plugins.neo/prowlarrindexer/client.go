package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	domainPrefix      = "prowlarr_indexer."
	defaultPluginName = "Prowlarr索引器"
	maxResponseBytes  = 16 << 20
)

var (
	reSensitiveQuery  = regexp.MustCompile(`(?i)([?&](?:apikey|api_key|x-api-key|passkey|authkey|token|secret)=)([^&\s"']+)`)
	reSensitiveKeyVal = regexp.MustCompile(`(?i)(['"]?(?:apikey|api_key|x-api-key)['"]?\s*[:=]\s*['"]?)([^'"\s,;}\]]+)`)
	reUserInfoURL     = regexp.MustCompile(`(?i)((?:https?|socks5h?)://)([^:@\s/]+):([^@\s/]+)@`)
	reBareUserInfo    = regexp.MustCompile(`(^|[\s"'=])([^:@\s/"']+):([^@\s/"']+)@([A-Za-z0-9._\-\[\]:]+)`)
	reIMDBID          = regexp.MustCompile(`^tt\d{7,}$`)
)

// SanitizeURL masks apikey/api_key/X-Api-Key, URL userinfo, and raw secret strings in logs and errors.
func SanitizeURL(raw string, secrets ...string) string {
	if raw == "" {
		return ""
	}
	out := reSensitiveQuery.ReplaceAllString(raw, "${1}***")
	out = reSensitiveKeyVal.ReplaceAllString(out, "${1}***")
	out = reUserInfoURL.ReplaceAllString(out, "${1}***:***@")
	out = reBareUserInfo.ReplaceAllString(out, "${1}***:***@${4}")
	for _, sec := range secrets {
		s := strings.TrimSpace(sec)
		if len(s) < 4 {
			continue
		}
		out = strings.ReplaceAll(out, s, "***")
		if esc := url.QueryEscape(s); esc != "" && esc != s {
			out = strings.ReplaceAll(out, esc, "***")
		}
	}
	return out
}

// ValidateHost checks that host is a valid http:// or https:// base URL.
func ValidateHost(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "缺少服务器地址"
	}
	u, err := url.Parse(h)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return "服务器地址必须以 http:// 或 https:// 开头"
	}
	return ""
}

// IsIMDBID checks whether s matches tt followed by at least 7 digits.
func IsIMDBID(s string) bool {
	return reIMDBID.MatchString(strings.TrimSpace(s))
}

// FormatIMDBID normalizes an IMDb ID into tt-prefixed lowercase string.
func FormatIMDBID(raw any) string {
	if raw == nil {
		return ""
	}
	var s string
	switch v := raw.(type) {
	case string:
		s = strings.TrimSpace(v)
	case float64:
		if v > 0 {
			s = strconv.FormatInt(int64(v), 10)
		}
	case int:
		if v > 0 {
			s = strconv.Itoa(v)
		}
	case int64:
		if v > 0 {
			s = strconv.FormatInt(v, 10)
		}
	default:
		s = strings.TrimSpace(fmt.Sprint(raw))
	}
	if s == "" || s == "0" || s == "<nil>" {
		return ""
	}
	if !strings.HasPrefix(strings.ToLower(s), "tt") {
		if _, err := strconv.Atoi(s); err == nil {
			for len(s) < 7 {
				s = "0" + s
			}
			return "tt" + s
		}
		return "tt" + s
	}
	return strings.ToLower(s)
}

// IsEnglishKeyword reports whether keyword is primarily ASCII/English rather than CJK.
func IsEnglishKeyword(keyword string) bool {
	cleaned := strings.TrimSpace(keyword)
	if cleaned == "" {
		return false
	}
	var total, ascii, cjk int
	for _, r := range cleaned {
		switch r {
		case '.', ',', '!', '?', ';', ':', '(', ')', '[', ']', '{', '}', ' ', '\t', '-', '_':
			continue
		}
		total++
		if r < 128 {
			ascii++
		}
		if (r >= 0x4e00 && r <= 0x9fff) ||
			(r >= 0x3040 && r <= 0x309f) ||
			(r >= 0x30a0 && r <= 0x30ff) ||
			(r >= 0xac00 && r <= 0xd7af) {
			cjk++
		}
	}
	if total == 0 {
		return true
	}
	if cjk > 0 && float64(cjk)/float64(total) > 0.3 {
		return false
	}
	return float64(ascii)/float64(total) > 0.5
}

// CategoryEntry represents one Torznab category entry.
type CategoryEntry struct {
	ID   int    `json:"id"`
	Cat  string `json:"cat"`
	Desc string `json:"desc"`
}

// IndexerRecord holds sanitized metadata for one synced Prowlarr indexer.
type IndexerRecord struct {
	ID          string                     `json:"id"`
	IndexerID   string                     `json:"indexer_id"`
	Name        string                     `json:"name"`
	SiteName    string                     `json:"site_name"`
	Domain      string                     `json:"domain"`
	URL         string                     `json:"url"`
	Language    string                     `json:"language"`
	Public      bool                       `json:"public"`
	Privacy     string                     `json:"privacy"`
	Categories  []string                   `json:"categories"`
	CategoryMap map[string][]CategoryEntry `json:"category"`
	HasRSS      bool                       `json:"has_rss"`
}

// SyncStats summarizes the last indexer sync operation.
type SyncStats struct {
	Total          int    `json:"total"`
	FilteredPublic int    `json:"filtered_public"`
	FilteredXXX    int    `json:"filtered_xxx"`
	FilteredMusic  int    `json:"filtered_music"`
	FilteredEmpty  int    `json:"filtered_empty"`
	LastUpdate     string `json:"last_update,omitempty"`
}

// NeoLexInfo holds media recognition details returned by NeoLex v2.
type NeoLexInfo struct {
	Title        string `json:"title,omitempty"`
	EnTitle      string `json:"en_title,omitempty"`
	Year         string `json:"year,omitempty"`
	Type         string `json:"type,omitempty"`
	Season       *int   `json:"season,omitempty"`
	Episode      *int   `json:"episode,omitempty"`
	Resolution   string `json:"resolution,omitempty"`
	VideoCodec   string `json:"video_codec,omitempty"`
	AudioCodec   string `json:"audio_codec,omitempty"`
	ReleaseGroup string `json:"release_group,omitempty"`
	TMDBID       int    `json:"tmdb_id,omitempty"`
	IMDBID       string `json:"imdb_id,omitempty"`
}

// TorrentItem represents one normalized torrent search result.
type TorrentItem struct {
	Title                string      `json:"title"`
	Description          string      `json:"description"`
	Enclosure            string      `json:"enclosure"`
	PageURL              string      `json:"page_url"`
	Size                 int64       `json:"size"`
	Seeders              int         `json:"seeders"`
	Peers                int         `json:"peers"`
	Grabs                int         `json:"grabs"`
	PubDate              string      `json:"pubdate"`
	IMDBID               string      `json:"imdbid"`
	DownloadVolumeFactor float64     `json:"downloadvolumefactor"`
	UploadVolumeFactor   float64     `json:"uploadvolumefactor"`
	SiteName             string      `json:"site_name"`
	IndexerID            string      `json:"indexer_id,omitempty"`
	Category             string      `json:"category,omitempty"`
	NeoLex               *NeoLexInfo `json:"neolex,omitempty"`
}

type rawProwlarrCategory struct {
	ID            int                    `json:"id"`
	Name          string                 `json:"name"`
	SubCategories []rawProwlarrCategory  `json:"subCategories"`
}

type rawProwlarrCapabilities struct {
	Categories []rawProwlarrCategory `json:"categories"`
}

type rawProwlarrIndexer struct {
	ID           int                     `json:"id"`
	Name         string                  `json:"name"`
	Enable       bool                    `json:"enable"`
	Privacy      string                  `json:"privacy"`
	Capabilities *rawProwlarrCapabilities `json:"capabilities"`
}

type rawProwlarrSearchItem struct {
	Title        string `json:"title"`
	SortTitle    string `json:"sortTitle"`
	DownloadURL  string `json:"downloadUrl"`
	MagnetURL    string `json:"magnetUrl"`
	InfoURL      string `json:"infoUrl"`
	GUID         string `json:"guid"`
	Size         int64  `json:"size"`
	Seeders      int    `json:"seeders"`
	Leechers     int    `json:"leechers"`
	Grabs        int    `json:"grabs"`
	PublishDate  string `json:"publishDate"`
	IMDBID       any    `json:"imdbId"`
	IndexerID    int    `json:"indexerId"`
	Indexer      string `json:"indexer"`
	IndexerFlags any    `json:"indexerFlags"`
	Categories   []any  `json:"categories"`
}

// ProwlarrClient communicates directly with a LAN/self-hosted Prowlarr instance over net/http.
type ProwlarrClient struct {
	host   string
	apiKey string
	http   *http.Client
}

// NewProwlarrClient constructs a direct net/http client for Prowlarr (never routed through Neo /host/v1/net/fetch).
func NewProwlarrClient(host, apiKey string, useProxy bool) *ProwlarrClient {
	tr := &http.Transport{
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     60 * time.Second,
	}
	if useProxy {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return &ProwlarrClient{
		host:   strings.TrimRight(strings.TrimSpace(host), "/"),
		apiKey: strings.TrimSpace(apiKey),
		http: &http.Client{
			Transport: tr,
			Timeout:   45 * time.Second,
		},
	}
}

func (c *ProwlarrClient) doGET(ctx context.Context, rawURL string, timeout time.Duration) (int, []byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("构造请求失败: %s", SanitizeURL(err.Error(), c.apiKey))
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s", SanitizeURL(err.Error(), c.apiKey))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("%s", SanitizeURL(err.Error(), c.apiKey))
	}
	return resp.StatusCode, body, nil
}

// TestConnection tests /api/v1/system/status and enabled indexer count.
func (c *ProwlarrClient) TestConnection(ctx context.Context) (ok bool, msg string, latencyMS int64, indexerCount int, version string) {
	if errMsg := ValidateHost(c.host); errMsg != "" {
		return false, errMsg, 0, 0, ""
	}
	if c.apiKey == "" {
		return false, "缺少 API 密钥", 0, 0, ""
	}
	started := time.Now()
	statusCode, body, err := c.doGET(ctx, c.host+"/api/v1/system/status", 15*time.Second)
	latencyMS = time.Since(started).Milliseconds()
	if err != nil {
		return false, "连接失败：" + SanitizeURL(err.Error(), c.apiKey), latencyMS, 0, ""
	}
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return false, fmt.Sprintf("认证失败：API 密钥无效 (HTTP %d)", statusCode), latencyMS, 0, ""
	}
	if statusCode != http.StatusOK {
		return false, fmt.Sprintf("连接失败：HTTP %d", statusCode), latencyMS, 0, ""
	}
	var sys struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(body, &sys) == nil {
		version = strings.TrimSpace(sys.Version)
	}
	indexers, idxErr := c.fetchRawIndexers(ctx)
	if idxErr == nil {
		for _, idx := range indexers {
			if idx.Enable {
				indexerCount++
			}
		}
	}
	verPart := ""
	if version != "" {
		verPart = " v" + version
	}
	return true, fmt.Sprintf("连接成功 (Prowlarr%s，已启用 %d 个索引器)", verPart, indexerCount), latencyMS, indexerCount, version
}

func (c *ProwlarrClient) fetchRawIndexers(ctx context.Context) ([]rawProwlarrIndexer, error) {
	statusCode, body, err := c.doGET(ctx, c.host+"/api/v1/indexer", 30*time.Second)
	if err != nil {
		return nil, fmt.Errorf("获取索引器列表失败: %s", SanitizeURL(err.Error(), c.apiKey))
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("获取索引器列表失败: HTTP %d", statusCode)
	}
	var list []rawProwlarrIndexer
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("解析索引器列表失败: %v", err)
	}
	return list, nil
}

func (c *ProwlarrClient) fetchIndexerDetail(ctx context.Context, id int) (*rawProwlarrIndexer, error) {
	u := fmt.Sprintf("%s/api/v1/indexer/%d", c.host, id)
	statusCode, body, err := c.doGET(ctx, u, 15*time.Second)
	if err != nil {
		return nil, err
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", statusCode)
	}
	var detail rawProwlarrIndexer
	if err := json.Unmarshal(body, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

// FetchAndFilterIndexers pulls enabled indexers, resolves missing capabilities concurrently (max 6),
// and filters out public, pure-XXX (6000-only), and (when disabled) music-only indexers.
func (c *ProwlarrClient) FetchAndFilterIndexers(ctx context.Context, musicEnabled bool) ([]IndexerRecord, SyncStats, error) {
	rawList, err := c.fetchRawIndexers(ctx)
	if err != nil {
		return nil, SyncStats{}, err
	}

	enabled := make([]rawProwlarrIndexer, 0, len(rawList))
	for _, item := range rawList {
		if item.Enable && item.ID > 0 {
			enabled = append(enabled, item)
		}
	}

	details := make([]*rawProwlarrIndexer, len(enabled))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i, item := range enabled {
		if item.Capabilities != nil && len(item.Capabilities.Categories) > 0 {
			cp := item
			details[i] = &cp
			continue
		}
		wg.Add(1)
		go func(idx int, id int, fallback rawProwlarrIndexer) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			d, derr := c.fetchIndexerDetail(ctx, id)
			if derr == nil && d != nil {
				details[idx] = d
			} else {
				cp := fallback
				details[idx] = &cp
			}
		}(i, item.ID, item)
	}
	wg.Wait()

	var stats SyncStats
	kept := make([]IndexerRecord, 0, len(enabled))
	for i, base := range enabled {
		src := details[i]
		if src == nil {
			src = &base
		}
		rec, skipReason := buildProwlarrIndexerRecord(base, src, c.host, musicEnabled)
		switch skipReason {
		case "public":
			stats.FilteredPublic++
		case "xxx":
			stats.FilteredXXX++
		case "music":
			stats.FilteredMusic++
		case "empty":
			stats.FilteredEmpty++
		case "":
			if rec != nil {
				kept = append(kept, *rec)
			}
		}
	}
	sort.Slice(kept, func(i, j int) bool {
		return kept[i].Name < kept[j].Name
	})
	stats.Total = len(kept)
	stats.LastUpdate = time.Now().Format("2006-01-02 15:04:05")
	return kept, stats, nil
}

func normalizePrivacy(raw string) (string, bool) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", "private":
		return "private", true
	case "semiprivate", "semi-private", "semi_private":
		return "semiprivate", true
	default:
		return p, false
	}
}

func flattenProwlarrCategories(caps *rawProwlarrCapabilities) []rawProwlarrCategory {
	if caps == nil {
		return nil
	}
	var out []rawProwlarrCategory
	for _, cat := range caps.Categories {
		out = append(out, cat)
		for _, sub := range cat.SubCategories {
			out = append(out, sub)
		}
	}
	return out
}

func buildProwlarrIndexerRecord(base rawProwlarrIndexer, detail *rawProwlarrIndexer, host string, musicEnabled bool) (*IndexerRecord, string) {
	privacy, allowedPrivacy := normalizePrivacy(base.Privacy)
	if !allowedPrivacy {
		return nil, "public"
	}

	cats := flattenProwlarrCategories(detail.Capabilities)
	if len(cats) == 0 {
		return nil, "empty"
	}

	catMap := map[string][]CategoryEntry{
		"movie": {},
		"tv":    {},
		"music": {},
	}
	seenIDs := map[string]map[int]bool{
		"movie": {},
		"tv":    {},
		"music": {},
	}
	topLevels := make(map[int]bool)

	for _, c := range cats {
		if c.ID <= 0 {
			continue
		}
		top := (c.ID / 1000) * 1000
		topLevels[top] = true
		name := strings.TrimSpace(c.Name)
		if name == "" {
			name = fmt.Sprintf("Category %d", c.ID)
		}
		entry := CategoryEntry{ID: c.ID, Cat: name, Desc: name}
		switch top {
		case 2000:
			if !seenIDs["movie"][c.ID] {
				seenIDs["movie"][c.ID] = true
				catMap["movie"] = append(catMap["movie"], entry)
			}
		case 5000:
			if !seenIDs["tv"][c.ID] {
				seenIDs["tv"][c.ID] = true
				catMap["tv"] = append(catMap["tv"], entry)
			}
		case 3000:
			if musicEnabled && !seenIDs["music"][c.ID] {
				seenIDs["music"][c.ID] = true
				catMap["music"] = append(catMap["music"], entry)
			}
		}
	}

	hasXXX := topLevels[6000]
	hasOther := false
	for tl := range topLevels {
		if tl != 6000 {
			hasOther = true
			break
		}
	}
	if hasXXX && !hasOther {
		return nil, "xxx"
	}
	if !musicEnabled && topLevels[3000] && len(catMap["movie"]) == 0 && len(catMap["tv"]) == 0 {
		return nil, "music"
	}

	cleanedMap := make(map[string][]CategoryEntry)
	var catNames []string
	for _, key := range []string{"movie", "tv", "music"} {
		if len(catMap[key]) > 0 {
			cleanedMap[key] = catMap[key]
			catNames = append(catNames, key)
		}
	}
	if len(catNames) == 0 {
		return nil, "empty"
	}

	title := strings.TrimSpace(base.Name)
	if title == "" {
		title = strconv.Itoa(base.ID)
	}
	idStr := strconv.Itoa(base.ID)
	siteName := defaultPluginName + "-" + title
	return &IndexerRecord{
		ID:          siteName,
		IndexerID:   idStr,
		Name:        title,
		SiteName:    siteName,
		Domain:      domainPrefix + idStr,
		URL:         fmt.Sprintf("%s/api/v1/indexer/%d", strings.TrimRight(host, "/"), base.ID),
		Language:    "en",
		Public:      false,
		Privacy:     privacy,
		Categories:  catNames,
		CategoryMap: cleanedMap,
		HasRSS:      true,
	}, ""
}

// SearchCategories returns Torznab top-level category IDs for mtype and musicEnabled.
func SearchCategories(mtype string, musicEnabled bool) []int {
	switch strings.ToLower(strings.TrimSpace(mtype)) {
	case "movie", "电影":
		return []int{2000}
	case "tv", "电视剧", "剧集":
		return []int{5000}
	case "music", "音乐":
		if musicEnabled {
			return []int{3000}
		}
		return nil
	default:
		if musicEnabled {
			return []int{2000, 5000, 3000}
		}
		return []int{2000, 5000}
	}
}

// Search executes a batched /api/v1/search request across target indexer IDs.
func (c *ProwlarrClient) Search(ctx context.Context, keyword string, indexerIDs []int, mtype string, musicEnabled bool, page int, isBrowse bool) ([]TorrentItem, error) {
	if len(indexerIDs) == 0 {
		return nil, nil
	}
	cats := SearchCategories(mtype, musicEnabled)
	if strings.EqualFold(strings.TrimSpace(mtype), "music") && len(cats) == 0 {
		return nil, nil
	}

	perIndexer := 100
	limit := min(perIndexer*len(indexerIDs), 1000)
	offset := 0
	if page > 0 {
		offset = page * perIndexer
	}

	q := url.Values{}
	for _, id := range indexerIDs {
		q.Add("indexerIds", strconv.Itoa(id))
	}
	q.Set("type", "search")
	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", strconv.Itoa(offset))

	kw := strings.TrimSpace(keyword)
	if isBrowse || kw == "" {
		q.Set("query", "")
	} else if IsIMDBID(kw) {
		q.Set("imdbId", strings.TrimPrefix(strings.ToLower(kw), "tt"))
	} else {
		q.Set("query", kw)
	}
	for _, cat := range cats {
		q.Add("categories", strconv.Itoa(cat))
	}

	searchURL := c.host + "/api/v1/search?" + q.Encode()
	statusCode, body, err := c.doGET(ctx, searchURL, 60*time.Second)
	if err != nil {
		return nil, fmt.Errorf("搜索请求失败: %s", SanitizeURL(err.Error(), c.apiKey))
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("Prowlarr 搜索返回 HTTP %d", statusCode)
	}

	var rawItems []rawProwlarrSearchItem
	if err := json.Unmarshal(body, &rawItems); err != nil {
		var errObj map[string]any
		if json.Unmarshal(body, &errObj) == nil {
			if msg, _ := errObj["message"].(string); msg != "" {
				return nil, fmt.Errorf("%s", SanitizeURL(msg, c.apiKey))
			}
		}
		return nil, fmt.Errorf("解析搜索响应失败: %v", err)
	}

	items := make([]TorrentItem, 0, len(rawItems))
	for _, raw := range rawItems {
		if parsed, ok := parseProwlarrSearchItem(raw, musicEnabled); ok {
			items = append(items, parsed)
		}
	}
	return items, nil
}

func parseProwlarrSearchItem(raw rawProwlarrSearchItem, musicEnabled bool) (TorrentItem, bool) {
	title := strings.TrimSpace(raw.Title)
	if title == "" {
		return TorrentItem{}, false
	}
	enclosure := strings.TrimSpace(raw.DownloadURL)
	if enclosure == "" {
		enclosure = strings.TrimSpace(raw.MagnetURL)
	}
	if enclosure == "" {
		return TorrentItem{}, false
	}

	dlFactor, ulFactor := parseIndexerFlags(raw.IndexerFlags)
	pageURL := strings.TrimSpace(raw.InfoURL)
	if pageURL == "" {
		pageURL = strings.TrimSpace(raw.GUID)
	}
	siteName := strings.TrimSpace(raw.Indexer)
	if siteName != "" && !strings.HasPrefix(siteName, defaultPluginName+"-") {
		siteName = defaultPluginName + "-" + siteName
	}

	var idxIDStr string
	if raw.IndexerID > 0 {
		idxIDStr = strconv.Itoa(raw.IndexerID)
	}

	return TorrentItem{
		Title:                title,
		Description:          strings.TrimSpace(raw.SortTitle),
		Enclosure:            enclosure,
		PageURL:              pageURL,
		Size:                 raw.Size,
		Seeders:              raw.Seeders,
		Peers:                raw.Leechers,
		Grabs:                raw.Grabs,
		PubDate:              parsePublishDate(raw.PublishDate),
		IMDBID:               FormatIMDBID(raw.IMDBID),
		DownloadVolumeFactor: dlFactor,
		UploadVolumeFactor:   ulFactor,
		SiteName:             siteName,
		IndexerID:            idxIDStr,
		Category:             resolveTorrentCategory(raw.Categories, musicEnabled),
	}, true
}

func parseIndexerFlags(flags any) (dl float64, ul float64) {
	dl, ul = 1.0, 1.0
	switch v := flags.(type) {
	case []any:
		for _, item := range v {
			f := strings.ToLower(strings.TrimSpace(fmt.Sprint(item)))
			switch f {
			case "g_freeleech", "freeleech", "g_personalfreeleech", "personalfreeleech":
				dl = 0.0
			case "g_halfleech", "halfleech":
				if dl > 0.5 {
					dl = 0.5
				}
			case "g_doubleupload", "doubleupload":
				ul = 2.0
			}
		}
	case float64:
		mask := int(v)
		if (mask&1) != 0 || (mask&32) != 0 {
			dl = 0.0
		} else if (mask & 4) != 0 {
			dl = 0.5
		}
		if (mask & 8) != 0 {
			ul = 2.0
		}
	}
	return dl, ul
}

func resolveTorrentCategory(cats []any, musicEnabled bool) string {
	for _, raw := range cats {
		var catID int
		switch v := raw.(type) {
		case map[string]any:
			switch idVal := v["id"].(type) {
			case float64:
				catID = int(idVal)
			case int:
				catID = idVal
			}
		case float64:
			catID = int(v)
		case int:
			catID = v
		}
		if catID <= 0 {
			continue
		}
		switch (catID / 1000) * 1000 {
		case 2000:
			return "movie"
		case 5000:
			return "tv"
		case 3000:
			if musicEnabled {
				return "music"
			}
		}
	}
	return ""
}

func parsePublishDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		time.RFC1123Z,
		time.RFC1123,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Local().Format("2006-01-02 15:04:05")
		}
	}
	return s
}

func categoryParamCSV(cats []string, musicEnabled bool) string {
	var ids []string
	has := func(target string) bool {
		for _, c := range cats {
			if c == target {
				return true
			}
		}
		return false
	}
	if has("movie") {
		ids = append(ids, "2000")
	}
	if has("tv") {
		ids = append(ids, "5000")
	}
	if musicEnabled && has("music") {
		ids = append(ids, "3000")
	}
	if len(ids) == 0 {
		if musicEnabled {
			return "2000,5000,3000"
		}
		return "2000,5000"
	}
	return strings.Join(ids, ",")
}

// BuildRSSURL builds the on-demand Newznab/Torznab RSS URL for clipboard copy.
func BuildRSSURL(host, apiKey, indexerID string, cats []string, musicEnabled bool) string {
	base := strings.TrimRight(strings.TrimSpace(host), "/")
	catCSV := categoryParamCSV(cats, musicEnabled)
	q := url.Values{}
	q.Set("t", "search")
	q.Set("apikey", strings.TrimSpace(apiKey))
	q.Set("q", "")
	q.Set("cat", catCSV)
	q.Set("limit", "30")
	return fmt.Sprintf("%s/api/v1/indexer/%s/newznab?%s", base, url.PathEscape(strings.TrimSpace(indexerID)), q.Encode())
}

// BuildRSSSearchURL builds the Torznab rss_search_url template for Neo neo.sites.json hot overlay.
// Keeps {keyword} unescaped so Neo's search engine can substitute the query keyword cleanly.
func BuildRSSSearchURL(host, apiKey, indexerID string, cats []string, musicEnabled bool) string {
	base := strings.TrimRight(strings.TrimSpace(host), "/")
	catCSV := categoryParamCSV(cats, musicEnabled)
	return fmt.Sprintf(
		"%s/api/v1/indexer/%s/newznab?t=search&apikey=%s&cat=%s&q={keyword}",
		base,
		url.PathEscape(strings.TrimSpace(indexerID)),
		url.QueryEscape(strings.TrimSpace(apiKey)),
		url.QueryEscape(catCSV),
	)
}
