package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	defaultCFSTLatestAPIURL = "https://api.github.com/repos/XIU2/CloudflareSpeedTest/releases/latest"
	defaultCFSTDownloadBase = "https://github.com/XIU2/CloudflareSpeedTest/releases/download"
	defaultCFSTVersion      = "v2.3.5"
	maxArchiveBytes         = 64 << 20 // 64 MiB hard cap for release archive download
	maxAPIResponseBytes     = 4 << 20  // 4 MiB cap for GitHub release JSON
)

var (
	reSensitiveQuery  = regexp.MustCompile(`(?i)([?&](?:apikey|api_key|x-api-key|passkey|authkey|token|secret|password|passwd|pwd)=)([^&\s"']+)`)
	reSensitiveKeyVal = regexp.MustCompile(`(?i)(['"]?(?:apikey|api_key|x-api-key|authorization|proxy-authorization|password|token|secret)['"]?\s*[:=]\s*['"]?)([^'"\s,;}\]]+)`)
	reBearerToken     = regexp.MustCompile(`(?i)\b(Bearer\s+)([A-Za-z0-9._\-]+)`)
	reGitHubToken     = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{16,}|github_pat_[A-Za-z0-9_]{16,})\b`)
	reUserInfoURL     = regexp.MustCompile(`(?i)((?:https?|socks5h?)://)([^:@\s/]+):([^@\s/]+)@`)
	reUserOnlyURL     = regexp.MustCompile(`(?i)((?:https?|socks5h?)://)([^:@\s/]+)@`)
	reBareUserInfo    = regexp.MustCompile(`(^|[\s"'=])([^:@\s/"']+):([^@\s/"']+)@([A-Za-z0-9._\-\[\]:]+)`)
)

// SanitizeText scrubs URL proxy credentials (http/https/socks5/socks5h), tokens, and explicit secret literals.
func SanitizeText(raw string, secrets ...string) string {
	if raw == "" {
		return ""
	}
	out := reSensitiveQuery.ReplaceAllString(raw, "${1}***")
	out = reSensitiveKeyVal.ReplaceAllString(out, "${1}***")
	out = reBearerToken.ReplaceAllString(out, "${1}***")
	out = reGitHubToken.ReplaceAllString(out, "***")
	out = reUserInfoURL.ReplaceAllString(out, "${1}***:***@")
	out = reUserOnlyURL.ReplaceAllString(out, "${1}***@")
	out = reBareUserInfo.ReplaceAllString(out, "${1}***:***@${4}")
	for _, sec := range secrets {
		s := strings.TrimSpace(sec)
		if len(s) < 4 {
			continue
		}
		out = strings.ReplaceAll(out, s, "***")
		if u, err := url.Parse(s); err == nil && u.User != nil {
			if user := u.User.Username(); len(user) >= 3 {
				out = strings.ReplaceAll(out, user+":", "***:")
			}
			if pass, ok := u.User.Password(); ok && len(pass) >= 3 {
				out = strings.ReplaceAll(out, pass, "***")
			}
		}
		if esc := url.QueryEscape(s); esc != "" && esc != s {
			out = strings.ReplaceAll(out, esc, "***")
		}
	}
	return out
}

// MaskProxyURL returns a display-safe URL with embedded userinfo replaced by ***.
func MaskProxyURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return SanitizeText(s)
	}
	if u.User == nil {
		return SanitizeText(s)
	}
	_, hasPass := u.User.Password()
	var b strings.Builder
	b.WriteString(strings.ToLower(u.Scheme))
	b.WriteString("://")
	if hasPass {
		b.WriteString("***:***@")
	} else {
		b.WriteString("***@")
	}
	b.WriteString(u.Host)
	if u.Path != "" {
		b.WriteString(u.Path)
	}
	if u.RawQuery != "" {
		b.WriteString("?")
		b.WriteString(SanitizeText(u.RawQuery))
	}
	return b.String()
}

// ValidateHTTPURL checks that raw is a valid http:// or https:// URL.
func ValidateHTTPURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "地址格式无效，必须包含有效主机名"
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "地址必须以 http:// 或 https:// 开头"
	}
	return ""
}

// ValidateProxyURL checks that raw is a valid http://, https://, socks5://, or socks5h:// proxy URL.
func ValidateProxyURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "代理地址格式无效，必须包含有效主机与端口"
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
		return ""
	default:
		return "代理地址仅支持 http://、https://、socks5:// 或 socks5h://"
	}
}

// FormatGitHubProxyURL prefixes targetURL with mirrorPrefix while handling trailing slashes cleanly.
func FormatGitHubProxyURL(mirrorPrefix, targetURL string) string {
	mirror := strings.TrimSpace(mirrorPrefix)
	target := strings.TrimSpace(targetURL)
	if mirror == "" || target == "" {
		return target
	}
	if strings.HasPrefix(target, mirror) {
		return target
	}
	return strings.TrimRight(mirror, "/") + "/" + strings.TrimLeft(target, "/")
}

// ProxyDiagnostics holds sanitized proxy routing diagnostics exposed to UI and MCP.
type ProxyDiagnostics struct {
	Mode                     string `json:"mode"`
	NeoHostProxyEnabled      bool   `json:"neo_host_proxy_enabled"`
	GitHubTokenConfigured    bool   `json:"github_token_configured"`
	EffectiveGitHubProxy     string `json:"effective_github_proxy"`
	GitHubProxySource        string `json:"github_proxy_source"`
	EffectiveProxyHostMasked string `json:"effective_proxy_host_masked"`
	ProxyHostSource          string `json:"proxy_host_source"`
	APIRouteSummary          string `json:"api_route_summary"`
	DownloadRouteSummary     string `json:"download_route_summary"`
}

// ResolvedProxy keeps internal unmasked proxy URLs and optional GitHub API token alongside sanitized diagnostics.
type ResolvedProxy struct {
	EffectiveGitHubProxy string
	EffectiveProxyHost   string
	EffectiveGitHubToken string
	Diagnostics          ProxyDiagnostics
}

// readSystemGitHubToken returns an optional GitHub personal access token / API key from system environment variables.
func readSystemGitHubToken() string {
	for _, envKey := range []string{
		"GITHUB_TOKEN", "MP_GITHUB_TOKEN",
		"GITHUB_KEY", "MP_GITHUB_KEY",
		"GITHUB_API_KEY",
	} {
		v := strings.TrimSpace(os.Getenv(envKey))
		if v == "" {
			continue
		}
		lower := strings.ToLower(v)
		if strings.HasPrefix(lower, "bearer ") {
			v = strings.TrimSpace(v[7:])
		} else if strings.HasPrefix(lower, "token ") {
			v = strings.TrimSpace(v[6:])
		}
		if v != "" {
			return v
		}
	}
	return ""
}

// readSystemProxyEnv returns the active system GitHub mirror and HTTP/SOCKS proxy from environment variables.
func readSystemProxyEnv() (ghProxy string, ghSource string, proxyHost string, proxySource string) {
	ghSource = "none"
	for _, envKey := range []string{"GITHUB_PROXY", "MP_GITHUB_PROXY"} {
		if v := strings.TrimRight(strings.TrimSpace(os.Getenv(envKey)), "/"); v != "" {
			ghProxy = v
			ghSource = "env"
			break
		}
	}
	proxySource = "none"
	for _, envKey := range []string{
		"PROXY_HOST", "MP_PROXY_HOST",
		"HTTPS_PROXY", "https_proxy",
		"HTTP_PROXY", "http_proxy",
		"ALL_PROXY", "all_proxy",
	} {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			proxyHost = v
			proxySource = "env"
			break
		}
	}
	return ghProxy, ghSource, proxyHost, proxySource
}

// envProxySecrets returns raw env proxy URLs and GitHub token so SanitizeText scrubs secrets in all logs.
func envProxySecrets() []string {
	ghProxy, _, proxyHost, _ := readSystemProxyEnv()
	ghToken := readSystemGitHubToken()
	var out []string
	if proxyHost != "" {
		out = append(out, proxyHost)
	}
	if ghProxy != "" {
		out = append(out, ghProxy)
	}
	if ghToken != "" {
		out = append(out, ghToken)
	}
	return out
}

// ResolveProxy unconditionally resolves Neo global proxy state and system environment proxy/token settings.
func ResolveProxy(ctx context.Context, host *pluginsdk.HostClient) ResolvedProxy {
	return ResolveProxyWithFallback(ctx, host, "", "")
}

// ResolveProxyWithFallback resolves Neo global proxy state, system env vars, and optional plugin-level
// download fallback URLs (needed when Neo's process env whitelist strips GITHUB_PROXY / PROXY_HOST).
func ResolveProxyWithFallback(ctx context.Context, host *pluginsdk.HostClient, fallbackGHProxy, fallbackProxyHost string) ResolvedProxy {
	neoHostProxy := false
	if host != nil {
		optCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if opts, err := host.GetMetadataOptions(optCtx); err == nil && opts != nil {
			neoHostProxy = opts.ProxyEnabled
		}
		cancel()
	}

	ghProxy, ghSource, proxyHost, proxySource := readSystemProxyEnv()
	if ghProxy == "" {
		if fb := strings.TrimRight(strings.TrimSpace(fallbackGHProxy), "/"); fb != "" && ValidateHTTPURL(fb) == "" {
			ghProxy = fb
			ghSource = "plugin_fallback"
		}
	}
	if proxyHost == "" {
		if fb := strings.TrimSpace(fallbackProxyHost); fb != "" && ValidateProxyURL(fb) == "" {
			proxyHost = fb
			proxySource = "plugin_fallback"
		}
	}
	ghToken := readSystemGitHubToken()

	diag := ProxyDiagnostics{
		Mode:                     "auto",
		NeoHostProxyEnabled:      neoHostProxy,
		GitHubTokenConfigured:    ghToken != "",
		EffectiveGitHubProxy:     MaskProxyURL(ghProxy),
		GitHubProxySource:        ghSource,
		EffectiveProxyHostMasked: MaskProxyURL(proxyHost),
		ProxyHostSource:          proxySource,
	}

	switch {
	case neoHostProxy:
		diag.APIRouteSummary = "Neo 全局代理 (NetFetch)"
	case proxyHost != "":
		diag.APIRouteSummary = "下载代理 (" + diag.EffectiveProxyHostMasked + ")"
	case ghProxy != "":
		diag.APIRouteSummary = "直连 / GitHub 加速回退"
	default:
		diag.APIRouteSummary = "直连 GitHub API"
	}
	if ghToken != "" {
		diag.APIRouteSummary += " · GitHub Key 认证"
	}

	switch {
	case ghProxy != "" && proxyHost != "":
		diag.DownloadRouteSummary = "GitHub 加速 (" + diag.EffectiveGitHubProxy + ") -> 代理回退"
	case ghProxy != "":
		diag.DownloadRouteSummary = "GitHub 加速 (" + diag.EffectiveGitHubProxy + ")"
	case proxyHost != "":
		diag.DownloadRouteSummary = "下载代理 (" + diag.EffectiveProxyHostMasked + ")"
	case neoHostProxy:
		diag.DownloadRouteSummary = "直连 GitHub（Neo 不透传代理给子进程，超时可填加速兜底）"
	default:
		diag.DownloadRouteSummary = "直连 GitHub Release"
	}

	return ResolvedProxy{
		EffectiveGitHubProxy: ghProxy,
		EffectiveProxyHost:   proxyHost,
		EffectiveGitHubToken: ghToken,
		Diagnostics:          diag,
	}
}

// BuildHTTPClient creates a net/http.Client with explicit proxy (supporting http/https/socks5/socks5h via stdlib) or direct transport.
// Disables HTTP/2 multiplexing to prevent intermittent "http2: timeout awaiting response headers" stalls on GitHub CDN / proxies.
func BuildHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	tr := &http.Transport{
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       45 * time.Second,
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: 45 * time.Second,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		Proxy:                 nil,
	}
	p := strings.TrimSpace(proxyURL)
	if p != "" {
		u, err := url.Parse(p)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("无效代理地址: %s", SanitizeText(p))
		}
		tr.Proxy = http.ProxyURL(u)
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}, nil
}

// GitHubAsset mirrors the fields we inspect from GitHub Releases API assets.
type GitHubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
	Size               int64  `json:"size"`
}

// GitHubRelease holds parsed metadata from /repos/XIU2/CloudflareSpeedTest/releases/latest.
type GitHubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []GitHubAsset `json:"assets"`
}

// FindAsset returns the matching asset entry by exact filename.
func (r *GitHubRelease) FindAsset(name string) *GitHubAsset {
	if r == nil {
		return nil
	}
	for i := range r.Assets {
		if r.Assets[i].Name == name {
			return &r.Assets[i]
		}
	}
	return nil
}

// ExtractSHA256Digest normalizes GitHub's "sha256:<hex>" digest into lowercase 64-char hex.
func ExtractSHA256Digest(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	lower = strings.TrimPrefix(lower, "sha256:")
	if len(lower) != 64 {
		return ""
	}
	for _, r := range lower {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return ""
		}
	}
	return lower
}

func parseGitHubReleaseBody(body []byte) (*GitHubRelease, error) {
	var rel GitHubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, err
	}
	rel.TagName = strings.TrimSpace(rel.TagName)
	if rel.TagName == "" {
		return nil, fmt.Errorf("响应中缺少 tag_name")
	}
	return &rel, nil
}

type httpStatusError struct {
	code int
}

func (e httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.code)
}

func fetchReleaseViaHTTP(ctx context.Context, targetURL, proxyURL, githubToken string) (*GitHubRelease, error) {
	cli, err := BuildHTTPClient(proxyURL, 20*time.Second)
	if err != nil {
		return nil, err
	}
	defer cli.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "MoviePilot-Neo-CloudflareSpeedTest/1.0")
	if strings.TrimSpace(githubToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(githubToken))
	}

	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError{code: resp.StatusCode}
	}
	return parseGitHubReleaseBody(body)
}

// FetchLatestCFSTRelease retrieves the latest XIU2/CloudflareSpeedTest release metadata
// using optional system GitHub Key auth (auto-falling back to anonymous on 401/403 and
// never leaking the token to third-party github_proxy mirrors).
func FetchLatestCFSTRelease(ctx context.Context, host *pluginsdk.HostClient, rp ResolvedProxy, apiURL string) (*GitHubRelease, string, error) {
	if strings.TrimSpace(apiURL) == "" {
		apiURL = defaultCFSTLatestAPIURL
	}
	var errs []string
	secrets := []string{rp.EffectiveProxyHost, rp.EffectiveGitHubProxy, rp.EffectiveGitHubToken}

	tryNetFetchOnce := func(token string) (*GitHubRelease, bool) {
		headers := map[string]string{
			"Accept":               "application/vnd.github+json",
			"X-GitHub-Api-Version": "2022-11-28",
			"User-Agent":           "MoviePilot-Neo-CloudflareSpeedTest/1.0",
		}
		label := "neo_netfetch"
		if token != "" {
			headers["Authorization"] = "Bearer " + token
			label = "neo_netfetch+github_token"
		}
		netResp, err := host.NetFetch(ctx, pluginsdk.NetFetchRequest{
			Method:         http.MethodGet,
			URL:            apiURL,
			Headers:        headers,
			UseProxy:       true,
			TimeoutSeconds: 20,
		})
		if err != nil {
			errs = append(errs, label+": "+SanitizeText(err.Error(), secrets...))
			return nil, false
		}
		if netResp == nil || strings.TrimSpace(netResp.Body) == "" {
			errs = append(errs, label+": 空响应")
			return nil, false
		}
		rel, parseErr := parseGitHubReleaseBody([]byte(netResp.Body))
		if parseErr != nil {
			errs = append(errs, label+": "+SanitizeText(parseErr.Error(), secrets...))
			return nil, false
		}
		return rel, true
	}

	tryNetFetch := func() (*GitHubRelease, string, bool) {
		if host == nil || !rp.Diagnostics.NeoHostProxyEnabled {
			return nil, "", false
		}
		if rp.EffectiveGitHubToken != "" {
			if rel, ok := tryNetFetchOnce(rp.EffectiveGitHubToken); ok {
				return rel, "neo_netfetch+github_token", true
			}
		}
		if rel, ok := tryNetFetchOnce(""); ok {
			return rel, "neo_netfetch", true
		}
		return nil, "", false
	}

	tryHTTP := func(label, targetURL, proxyURL string, allowToken bool) (*GitHubRelease, string, bool) {
		if allowToken && rp.EffectiveGitHubToken != "" {
			rel, err := fetchReleaseViaHTTP(ctx, targetURL, proxyURL, rp.EffectiveGitHubToken)
			if err == nil {
				return rel, label + "+github_token", true
			}
			errs = append(errs, label+"+github_token: "+SanitizeText(err.Error(), secrets...))
			// If token failed with 401/403 (invalid/expired/insufficient scope), fall back to anonymous request.
			if stErr, ok := err.(httpStatusError); ok && (stErr.code == http.StatusUnauthorized || stErr.code == http.StatusForbidden) {
				relAnon, errAnon := fetchReleaseViaHTTP(ctx, targetURL, proxyURL, "")
				if errAnon == nil {
					return relAnon, label, true
				}
				errs = append(errs, label+": "+SanitizeText(errAnon.Error(), secrets...))
			}
			return nil, "", false
		}
		rel, err := fetchReleaseViaHTTP(ctx, targetURL, proxyURL, "")
		if err != nil {
			errs = append(errs, label+": "+SanitizeText(err.Error(), secrets...))
			return nil, "", false
		}
		return rel, label, true
	}

	if rel, route, ok := tryNetFetch(); ok {
		return rel, route, nil
	}
	if rp.EffectiveProxyHost != "" {
		if rel, route, ok := tryHTTP("http_proxy", apiURL, rp.EffectiveProxyHost, true); ok {
			return rel, route, nil
		}
	}
	if rel, route, ok := tryHTTP("direct", apiURL, "", true); ok {
		return rel, route, nil
	}
	if rp.EffectiveGitHubProxy != "" {
		// Security: NEVER send GitHub PAT / key to third-party github_proxy mirror servers.
		if rel, route, ok := tryHTTP("github_proxy", FormatGitHubProxyURL(rp.EffectiveGitHubProxy, apiURL), "", false); ok {
			return rel, route, nil
		}
	}

	return nil, "", fmt.Errorf("获取最新版本失败 (%s)", strings.Join(errs, "; "))
}

type downloadAttempt struct {
	label    string
	url      string
	proxyURL string
}

// BuildDownloadAttempts returns ordered automatic binary download attempts:
// system github_proxy -> system proxy_host -> direct GitHub Release.
func BuildDownloadAttempts(rp ResolvedProxy, releaseURL string) []downloadAttempt {
	var list []downloadAttempt
	if rp.EffectiveGitHubProxy != "" {
		list = append(list, downloadAttempt{
			label: "github_proxy",
			url:   FormatGitHubProxyURL(rp.EffectiveGitHubProxy, releaseURL),
		})
	}
	if rp.EffectiveProxyHost != "" {
		list = append(list, downloadAttempt{
			label:    "http_proxy",
			url:      releaseURL,
			proxyURL: rp.EffectiveProxyHost,
		})
	}
	list = append(list, downloadAttempt{
		label: "direct",
		url:   releaseURL,
	})
	return list
}

// DownloadArchiveWithFallback streams a binary archive (.tar.gz / .zip) using direct net/http
// (never through UTF-8 NetFetch), enforcing maxArchiveBytes and verifying SHA-256 when provided.
func DownloadArchiveWithFallback(
	ctx context.Context,
	rp ResolvedProxy,
	releaseURL string,
	dstPath string,
	expectedSHA256 string,
) (routeUsed string, shaVerified bool, err error) {
	attempts := BuildDownloadAttempts(rp, releaseURL)

	wantDigest := ExtractSHA256Digest(expectedSHA256)
	secrets := []string{rp.EffectiveProxyHost, rp.EffectiveGitHubProxy, rp.EffectiveGitHubToken}
	var errs []string

	for _, att := range attempts {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		verified, derr := downloadSingleArchive(ctx, att.url, att.proxyURL, dstPath, wantDigest)
		if derr == nil {
			return att.label, verified, nil
		}
		_ = os.Remove(dstPath)
		errs = append(errs, att.label+": "+SanitizeText(derr.Error(), secrets...))
	}

	return "", false, fmt.Errorf("下载 CFST 压缩包失败 (%s)", strings.Join(errs, "; "))
}

func downloadSingleArchive(ctx context.Context, targetURL, proxyURL, dstPath, wantSHA256 string) (bool, error) {
	cli, err := BuildHTTPClient(proxyURL, 120*time.Second)
	if err != nil {
		return false, err
	}
	defer cli.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", "MoviePilot-Neo-CloudflareSpeedTest/1.0")

	resp, err := cli.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return false, err
	}
	hasher := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(resp.Body, maxArchiveBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	if n == 0 {
		return false, fmt.Errorf("下载文件为空")
	}
	if n > maxArchiveBytes {
		return false, fmt.Errorf("压缩包超过大小上限 (%d MiB)", maxArchiveBytes>>20)
	}

	gotHex := hex.EncodeToString(hasher.Sum(nil))
	if wantSHA256 != "" {
		if !strings.EqualFold(gotHex, wantSHA256) {
			return false, fmt.Errorf("SHA-256 校验失败: got=%s want=%s", gotHex[:12], wantSHA256[:12])
		}
		return true, nil
	}
	return false, nil
}
