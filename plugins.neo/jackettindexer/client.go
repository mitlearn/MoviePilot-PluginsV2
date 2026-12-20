package main

import (
	"bytes"
	"context"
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
	domainPrefix      = "jackett_indexer."
	defaultPluginName = "Jackett索引器"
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

// ValidateHost validates http:// or https:// base URL.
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

// IsIMDBID checks whether s matches tt followed by 7+ digits.
func IsIMDBID(s string) bool {
	return reIMDBID.MatchString(strings.TrimSpace(s))
}

// FormatIMDBID normalizes IMDb ID to tt-prefixed lowercase format.
func FormatIMDBID(raw any) string {
	if raw == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(raw))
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

// IndexerRecord holds sanitized metadata for one synced Jackett indexer.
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

// TorrentItem represents one normalized Torznab search result.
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

// JackettClient communicates directly with a LAN/self-hosted Jackett instance via Torznab XML endpoints.
type JackettClient struct {
	host   string
	apiKey string
	http   *http.Client
}

// NewJackettClient constructs a direct net/http client for Jackett (never routed via /host/v1/net/fetch).
func NewJackettClient(host, apiKey string, useProxy bool) *JackettClient {
	tr := &http.Transport{
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     60 * time.Second,
	}
	if useProxy {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return &JackettClient{
		host:   strings.TrimRight(strings.TrimSpace(host), "/"),
		apiKey: strings.TrimSpace(apiKey),
		http: &http.Client{
			Transport: tr,
			Timeout:   45 * time.Second,
		},
	}
}

func (c *JackettClient) doGET(ctx context.Context, rawURL string, timeout time.Duration) (int, []byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("构造请求失败: %s", SanitizeURL(err.Error(), c.apiKey))
	}
	req.Header.Set("Accept", "application/xml, text/xml, application/rss+xml")

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s", SanitizeURL(err.Error(), c.apiKey))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxXMLBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("%s", SanitizeURL(err.Error(), c.apiKey))
	}
	return resp.StatusCode, body, nil
}

// TestConnection tests Jackett Torznab API authentication and configured indexer count.
func (c *JackettClient) TestConnection(ctx context.Context) (ok bool, msg string, latencyMS int64, indexerCount int) {
	if errMsg := ValidateHost(c.host); errMsg != "" {
		return false, errMsg, 0, 0
	}
	if c.apiKey == "" {
		return false, "缺少 API 密钥", 0, 0
	}
	started := time.Now()
	list, err := c.fetchConfiguredIndexers(ctx)
	latencyMS = time.Since(started).Milliseconds()
	if err != nil {
		return false, "连接失败：" + SanitizeURL(err.Error(), c.apiKey), latencyMS, 0
	}
	return true, fmt.Sprintf("连接成功 (Jackett，已配置 %d 个索引器)", len(list)), latencyMS, len(list)
}

func (c *JackettClient) fetchConfiguredIndexers(ctx context.Context) ([]RawJackettIndexer, error) {
	q := url.Values{}
	q.Set("apikey", c.apiKey)
	q.Set("t", "indexers")
	q.Set("configured", "true")
	u := fmt.Sprintf("%s/api/v2.0/indexers/all/results/torznab/api?%s", c.host, q.Encode())

	statusCode, body, err := c.doGET(ctx, u, 30*time.Second)
	if err != nil {
		return nil, fmt.Errorf("请求 Jackett 失败: %s", SanitizeURL(err.Error(), c.apiKey))
	}
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return nil, fmt.Errorf("认证失败：API 密钥无效 (HTTP %d)", statusCode)
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", statusCode)
	}
	return ParseIndexersXML(bytes.NewReader(body))
}

func (c *JackettClient) fetchIndexerCaps(ctx context.Context, indexerID string) ([]TorznabCategory, error) {
	q := url.Values{}
	q.Set("apikey", c.apiKey)
	q.Set("t", "caps")
	u := fmt.Sprintf("%s/api/v2.0/indexers/%s/results/torznab/api?%s", c.host, url.PathEscape(indexerID), q.Encode())

	statusCode, body, err := c.doGET(ctx, u, 15*time.Second)
	if err != nil {
		return nil, err
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", statusCode)
	}
	return ParseCapsXML(bytes.NewReader(body))
}

// FetchAndFilterIndexers fetches configured Jackett indexers, resolves missing caps concurrently (max 6),
// and filters out public, pure-XXX (6000-only), and (when disabled) music-only indexers.
func (c *JackettClient) FetchAndFilterIndexers(ctx context.Context, musicEnabled bool) ([]IndexerRecord, SyncStats, error) {
	rawList, err := c.fetchConfiguredIndexers(ctx)
	if err != nil {
		return nil, SyncStats{}, err
	}

	resolved := make([]RawJackettIndexer, len(rawList))
	copy(resolved, rawList)

	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i := range resolved {
		if len(resolved[i].Categories) > 0 {
			continue
		}
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			cats, cerr := c.fetchIndexerCaps(ctx, resolved[idx].ID)
			if cerr == nil && len(cats) > 0 {
				resolved[idx].Categories = cats
			}
		}(i)
	}
	wg.Wait()

	var stats SyncStats
	kept := make([]IndexerRecord, 0, len(resolved))
	for _, raw := range resolved {
		rec, skipReason := buildJackettIndexerRecord(raw, c.host, musicEnabled)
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

func normalizeJackettPrivacy(raw string) (string, bool) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", "private":
		return "private", true
	case "semi-public", "semipublic", "semi-private", "semiprivate", "semi_private":
		return "semiprivate", true
	default:
		return p, false
	}
}

func buildJackettIndexerRecord(raw RawJackettIndexer, host string, musicEnabled bool) (*IndexerRecord, string) {
	privacy, allowed := normalizeJackettPrivacy(raw.Type)
	if !allowed {
		return nil, "public"
	}
	if len(raw.Categories) == 0 {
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

	for _, c := range raw.Categories {
		if c.ID <= 0 {
			continue
		}
		top := (c.ID / 1000) * 1000
		topLevels[top] = true
		entry := CategoryEntry{ID: c.ID, Cat: c.Name, Desc: c.Name}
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

	title := strings.TrimSpace(raw.Title)
	if title == "" {
		title = raw.ID
	}
	siteName := defaultPluginName + "-" + title
	dom := domainPrefix + strings.ToLower(strings.TrimSpace(raw.ID))
	return &IndexerRecord{
		ID:          siteName,
		IndexerID:   raw.ID,
		Name:        title,
		SiteName:    siteName,
		Domain:      dom,
		URL:         fmt.Sprintf("%s/api/v2.0/indexers/%s/results/torznab/", strings.TrimRight(host, "/"), url.PathEscape(raw.ID)),
		Language:    nonEmptyStr(raw.Language, "en"),
		Public:      false,
		Privacy:     privacy,
		Categories:  catNames,
		CategoryMap: cleanedMap,
		HasRSS:      true,
	}, ""
}

// SearchCategories returns Torznab top-level category IDs.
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

// Search queries target Jackett indexers concurrently (bounded by sem := make(chan struct{}, 6)).
func (c *JackettClient) Search(ctx context.Context, keyword string, targets []IndexerRecord, mtype string, musicEnabled bool, page int, isBrowse bool) ([]TorrentItem, error) {
	if len(targets) == 0 {
		return []TorrentItem{}, nil
	}
	cats := SearchCategories(mtype, musicEnabled)
	if strings.EqualFold(strings.TrimSpace(mtype), "music") && len(cats) == 0 {
		return []TorrentItem{}, nil
	}
	catStrs := make([]string, len(cats))
	for i, cat := range cats {
		catStrs[i] = strconv.Itoa(cat)
	}
	catCSV := strings.Join(catStrs, ",")

	kw := strings.TrimSpace(keyword)
	isIMDB := IsIMDBID(kw)
	type queryVariant struct {
		t      string
		imdbID string
		q      string
	}
	var variants []queryVariant
	if isBrowse || kw == "" {
		variants = []queryVariant{{t: "rss"}}
	} else if isIMDB {
		imdbNum := strings.TrimPrefix(strings.ToLower(kw), "tt")
		mt := strings.ToLower(strings.TrimSpace(mtype))
		switch mt {
		case "movie", "电影":
			variants = []queryVariant{{t: "movie", imdbID: imdbNum}}
		case "tv", "电视剧", "剧集":
			variants = []queryVariant{{t: "tvsearch", imdbID: imdbNum}}
		default:
			variants = []queryVariant{
				{t: "movie", imdbID: imdbNum},
				{t: "tvsearch", imdbID: imdbNum},
			}
		}
	} else {
		variants = []queryVariant{{t: "search", q: kw}}
	}

	offset := 0
	if page > 0 {
		offset = page * 100
	}

	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var allItems []TorrentItem
	var firstErr error

	for _, tgt := range targets {
		wg.Add(1)
		go func(idx IndexerRecord) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			seenEnc := make(map[string]bool)
			var localItems []TorrentItem
			for _, v := range variants {
				params := url.Values{}
				params.Set("apikey", c.apiKey)
				params.Set("t", v.t)
				params.Set("limit", "100")
				if offset > 0 {
					params.Set("offset", strconv.Itoa(offset))
				}
				if catCSV != "" {
					params.Set("cat", catCSV)
				}
				if v.imdbID != "" {
					params.Set("imdbid", v.imdbID)
				} else if v.t == "search" {
					params.Set("q", v.q)
				}
				endpoint := fmt.Sprintf("%s/api/v2.0/indexers/%s/results/torznab/api?%s",
					c.host, url.PathEscape(idx.IndexerID), params.Encode())
				statusCode, body, err := c.doGET(ctx, endpoint, 60*time.Second)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					continue
				}
				if statusCode != http.StatusOK {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("索引器 %s 返回 HTTP %d", idx.Name, statusCode)
					}
					mu.Unlock()
					continue
				}
				parsed, perr := ParseTorznabFeedXML(bytes.NewReader(body), idx.SiteName, idx.IndexerID, musicEnabled)
				if perr != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = perr
					}
					mu.Unlock()
					continue
				}
				for _, item := range parsed {
					if seenEnc[item.Enclosure] {
						continue
					}
					seenEnc[item.Enclosure] = true
					localItems = append(localItems, item)
				}
			}

			if len(localItems) > 0 {
				mu.Lock()
				allItems = append(allItems, localItems...)
				mu.Unlock()
			}
		}(tgt)
	}
	wg.Wait()

	if len(allItems) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return allItems, nil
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

// BuildRSSURL builds the Jackett Torznab RSS URL for clipboard copy.
func BuildRSSURL(host, apiKey, indexerID string, cats []string, musicEnabled bool) string {
	base := strings.TrimRight(strings.TrimSpace(host), "/")
	catCSV := categoryParamCSV(cats, musicEnabled)
	q := url.Values{}
	q.Set("apikey", strings.TrimSpace(apiKey))
	q.Set("t", "rss")
	q.Set("cat", catCSV)
	q.Set("limit", "30")
	return fmt.Sprintf("%s/api/v2.0/indexers/%s/results/torznab/api?%s", base, url.PathEscape(strings.TrimSpace(indexerID)), q.Encode())
}

// BuildRSSSearchURL builds the Torznab rss_search_url template for Neo neo.sites.json hot overlay.
func BuildRSSSearchURL(host, apiKey, indexerID string, cats []string, musicEnabled bool) string {
	base := strings.TrimRight(strings.TrimSpace(host), "/")
	catCSV := categoryParamCSV(cats, musicEnabled)
	return fmt.Sprintf(
		"%s/api/v2.0/indexers/%s/results/torznab/api?t=search&apikey=%s&cat=%s&q={keyword}",
		base,
		url.PathEscape(strings.TrimSpace(indexerID)),
		url.QueryEscape(strings.TrimSpace(apiKey)),
		url.QueryEscape(catCSV),
	)
}

func nonEmptyStr(s, fallback string) string {
	if strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return fallback
}
