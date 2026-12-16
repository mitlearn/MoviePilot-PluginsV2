package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// SiteDefinition mirrors MoviePilot-Neo-Go internal/indexer.SiteDefinition for neo.sites.json.
type SiteDefinition struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Domain       string `json:"domain"`
	URL          string `json:"url"`
	Public       bool   `json:"public"`
	Language     string `json:"language,omitempty"`
	Encoding     string `json:"encoding,omitempty"`
	RSSSearchURL string `json:"rss_search_url,omitempty"`
}

// HotOverlayConfig matches <CONFIG_DIR>/sites/neo.sites.json.
type HotOverlayConfig struct {
	Version     string                     `json:"version"`
	Supplements map[string]*SiteDefinition `json:"supplements,omitempty"`
}

// HotManifest matches <CONFIG_DIR>/sites/manifest.json.
type HotManifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

// HotOverlayExport bundles neo.sites.json, SHA-256 verified manifest.json, and installation steps.
type HotOverlayExport struct {
	Version          string   `json:"version"`
	SHA256           string   `json:"sha256"`
	SiteCount        int      `json:"site_count"`
	SyncedCount      int      `json:"synced_count"`
	FilenameSites    string   `json:"filename_sites"`
	FilenameManifest string   `json:"filename_manifest"`
	NeoSitesJSON     string   `json:"neo_sites_json"`
	ManifestJSON     string   `json:"manifest_json"`
	Instructions     []string `json:"instructions"`
}

// NormalizeDomain matches internal/indexer.NormalizeDomain so site matching is consistent with Neo.
func NormalizeDomain(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		s = strings.ToLower(strings.TrimSpace(raw))
		return strings.TrimPrefix(s, "www.")
	}
	host := strings.ToLower(u.Hostname())
	return strings.TrimPrefix(host, "www.")
}

// DetectSyncedSites calls Neo host.ListSites (site:read) and indexes existing sites by normalized domain.
func DetectSyncedSites(ctx context.Context, host *pluginsdk.HostClient) map[string]pluginsdk.SiteSummary {
	out := make(map[string]pluginsdk.SiteSummary)
	if host == nil {
		return out
	}
	sites, err := host.ListSites(ctx)
	if err != nil {
		return out
	}
	for _, s := range sites {
		if dom := NormalizeDomain(s.Domain); dom != "" {
			out[dom] = s
		}
	}
	return out
}

// BuildHotOverlay generates valid neo.sites.json and manifest.json payloads for <CONFIG_DIR>/sites/.
func BuildHotOverlay(
	hostURL string,
	apiKey string,
	indexers []IndexerRecord,
	synced map[string]pluginsdk.SiteSummary,
	musicEnabled bool,
) (*HotOverlayExport, error) {
	baseHost := strings.TrimRight(strings.TrimSpace(hostURL), "/")
	supplements := make(map[string]*SiteDefinition, len(indexers))
	syncedCount := 0

	for _, idx := range indexers {
		dom := NormalizeDomain(idx.Domain)
		if dom == "" {
			continue
		}
		if _, ok := synced[dom]; ok {
			syncedCount++
		}
		siteURL := fmt.Sprintf("%s/api/v2.0/indexers/%s/results/torznab/", baseHost, url.PathEscape(idx.IndexerID))
		if baseHost == "" {
			siteURL = idx.URL
		}
		supplements[dom] = &SiteDefinition{
			ID:           dom,
			Name:         idx.SiteName,
			Domain:       dom,
			URL:          siteURL,
			Public:       true,
			Language:     "en",
			Encoding:     "UTF-8",
			RSSSearchURL: BuildRSSSearchURL(baseHost, apiKey, idx.IndexerID, idx.Categories, musicEnabled),
		}
	}

	overlay := HotOverlayConfig{
		Version:     "1.0.0",
		Supplements: supplements,
	}
	overlayBytes, err := json.MarshalIndent(overlay, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化 neo.sites.json 失败: %w", err)
	}
	overlayBytes = append(overlayBytes, '\n')

	sum := sha256.Sum256(overlayBytes)
	digest := hex.EncodeToString(sum[:])

	mf := HotManifest{
		Version: "1.0.0",
		Files: map[string]string{
			"neo.sites.json": digest,
		},
	}
	mfBytes, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化 manifest.json 失败: %w", err)
	}
	mfBytes = append(mfBytes, '\n')

	return &HotOverlayExport{
		Version:          "1.0.0",
		SHA256:           digest,
		SiteCount:        len(supplements),
		SyncedCount:      syncedCount,
		FilenameSites:    "neo.sites.json",
		FilenameManifest: "manifest.json",
		NeoSitesJSON:     string(overlayBytes),
		ManifestJSON:     string(mfBytes),
		Instructions: []string{
			"1. 将下方 neo.sites.json 与 manifest.json 放入宿主配置目录 <CONFIG_DIR>/sites/（BundleRegistry 自动校验 SHA-256 并热加载，无需重启容器）。",
			"2. 在 MoviePilot「站点管理」中按虚拟域名（如 jackett_indexer.<id>）添加或启用对应站点即可参与全局搜索与 RSS 订阅。",
		},
	}, nil
}
