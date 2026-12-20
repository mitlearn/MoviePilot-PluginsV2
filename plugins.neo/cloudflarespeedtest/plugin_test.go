package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestValidation(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile failed: %v", err)
	}
	if m.ID != "CloudflareSpeedTest" {
		t.Fatalf("unexpected id: %s", m.ID)
	}
	if m.Version != "1.0.0" {
		t.Fatalf("unexpected version: %s", m.Version)
	}
	if len(m.SidebarNav) != 0 {
		t.Fatalf("expected no sidebar_nav, got %d", len(m.SidebarNav))
	}
	if len(m.Permissions) != 8 {
		t.Fatalf("expected 8 permissions, got %d (%v)", len(m.Permissions), m.Permissions)
	}
	if !m.HTTPProxy.Enabled || len(m.HTTPProxy.Routes) != 7 {
		t.Fatalf("unexpected http_proxy routes: %+v", m.HTTPProxy)
	}
	if m.HTTPProxy.Routes[0].Prefix != "/ping" || m.HTTPProxy.Routes[0].MinRole != "user" {
		t.Fatalf("first route must be /ping (min_role=user): %+v", m.HTTPProxy.Routes[0])
	}
	if len(m.MCPTools) != 2 || len(m.WorkflowActions) != 2 || len(m.Exports) != 3 || len(m.CronJobs) != 1 {
		t.Fatalf("unexpected extensions: mcp=%d wf=%d exports=%d cron=%d",
			len(m.MCPTools), len(m.WorkflowActions), len(m.Exports), len(m.CronJobs))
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
	rawPanel, err := os.ReadFile(m.UI.IframeEntry)
	if err != nil {
		t.Fatalf("read panel.html failed: %v", err)
	}
	panel := string(rawPanel)
	if strings.Contains(panel, `<script type="module">`) {
		t.Fatalf("panel.html must use classic <script> instead of inline type=\"module\" for sandbox/mobile compatibility")
	}
	if strings.Contains(panel, "{ signal }") {
		t.Fatalf("panel.html must not rely on addEventListener { signal } option for older mobile WebViews/Safari")
	}
	if !strings.Contains(panel, "typeof ResizeObserver !== 'undefined'") || !strings.Contains(panel, "applyHostTokens") {
		t.Fatalf("panel.html must guard ResizeObserver and sync host theme tokens")
	}
}

func TestSanitizeTextAndProxyMasking(t *testing.T) {
	raw := "proxy http://alice:s3cr3tPass@127.0.0.1:7890 and socks5h://bob:topSecret99@10.0.0.2:1080?token=xyz98765"
	got := SanitizeText(raw, "s3cr3tPass", "topSecret99")
	for _, secret := range []string{"s3cr3tPass", "topSecret99", "alice:", "bob:", "xyz98765"} {
		if strings.Contains(got, secret) {
			t.Fatalf("secret %q leaked in sanitized text: %s", secret, got)
		}
	}
	if !strings.Contains(got, "http://***:***@127.0.0.1:7890") {
		t.Fatalf("expected masked http proxy URL, got: %s", got)
	}
	if !strings.Contains(got, "socks5h://***:***@10.0.0.2:1080") {
		t.Fatalf("expected masked socks5h proxy URL, got: %s", got)
	}
	if masked := MaskProxyURL("http://user:pass@127.0.0.1:7890"); masked != "http://***:***@127.0.0.1:7890" {
		t.Fatalf("unexpected masked URL: %s", masked)
	}
}

func TestSystemProxyAutoResolutionAndDownloadFallback(t *testing.T) {
	t.Setenv("GITHUB_PROXY", "https://ghfast.top/")
	t.Setenv("MP_GITHUB_PROXY", "")
	t.Setenv("PROXY_HOST", "http://alice:superSecretPwd@127.0.0.1:7890")
	t.Setenv("MP_PROXY_HOST", "")

	rp := ResolveProxy(context.Background(), nil)
	if rp.Diagnostics.Mode != "auto" {
		t.Fatalf("expected auto mode, got %q", rp.Diagnostics.Mode)
	}
	if rp.Diagnostics.GitHubProxySource != "env" || rp.Diagnostics.EffectiveGitHubProxy != "https://ghfast.top" {
		t.Fatalf("unexpected github proxy diagnostics: %+v", rp.Diagnostics)
	}
	if rp.Diagnostics.ProxyHostSource != "env" || rp.Diagnostics.EffectiveProxyHostMasked != "http://***:***@127.0.0.1:7890" {
		t.Fatalf("unexpected proxy host diagnostics: %+v", rp.Diagnostics)
	}
	if strings.Contains(rp.Diagnostics.DownloadRouteSummary, "superSecretPwd") || strings.Contains(rp.Diagnostics.APIRouteSummary, "superSecretPwd") {
		t.Fatalf("proxy password leaked in route summaries: %+v", rp.Diagnostics)
	}

	attempts := BuildDownloadAttempts(rp, "https://github.com/XIU2/CloudflareSpeedTest/releases/download/v2.3.5/cfst_linux_amd64.tar.gz")
	if len(attempts) != 3 || attempts[0].label != "github_proxy" || attempts[1].label != "http_proxy" || attempts[2].label != "direct" {
		t.Fatalf("unexpected automatic download fallback order: %+v", attempts)
	}
	if !strings.HasPrefix(attempts[0].url, "https://ghfast.top/https://github.com/") {
		t.Fatalf("unexpected mirror attempt URL: %s", attempts[0].url)
	}
}

func TestPlatformAssetMapping(t *testing.T) {
	cases := []struct {
		goos, goarch, arm string
		wantAsset         string
		wantArchive       string
		wantBin           string
	}{
		{"linux", "amd64", "", "cfst_linux_amd64.tar.gz", "tar.gz", "cfst"},
		{"linux", "arm64", "", "cfst_linux_arm64.tar.gz", "tar.gz", "cfst"},
		{"linux", "arm", "armv7", "cfst_linux_armv7.tar.gz", "tar.gz", "cfst"},
		{"linux", "arm", "6", "cfst_linux_armv6.tar.gz", "tar.gz", "cfst"},
		{"darwin", "arm64", "", "cfst_darwin_arm64.zip", "zip", "cfst"},
		{"windows", "amd64", "", "cfst_windows_amd64.zip", "zip", "cfst.exe"},
	}
	for _, tc := range cases {
		got, err := ResolvePlatformAsset(tc.goos, tc.goarch, tc.arm)
		if err != nil {
			t.Fatalf("ResolvePlatformAsset(%s,%s,%s) failed: %v", tc.goos, tc.goarch, tc.arm, err)
		}
		if got.AssetName != tc.wantAsset || got.ArchiveType != tc.wantArchive || got.BinaryName != tc.wantBin {
			t.Fatalf("unexpected asset for %s/%s: %+v", tc.goos, tc.goarch, got)
		}
	}
}

func TestGitHubProxyFormatAndEnvStripping(t *testing.T) {
	u1 := FormatGitHubProxyURL("https://ghfast.top/", "https://github.com/XIU2/CloudflareSpeedTest/releases/download/v2.3.5/cfst_linux_amd64.tar.gz")
	u2 := FormatGitHubProxyURL("https://ghfast.top", "https://github.com/XIU2/CloudflareSpeedTest/releases/download/v2.3.5/cfst_linux_amd64.tar.gz")
	want := "https://ghfast.top/https://github.com/XIU2/CloudflareSpeedTest/releases/download/v2.3.5/cfst_linux_amd64.tar.gz"
	if u1 != want || u2 != want {
		t.Fatalf("unexpected mirror URLs: %q vs %q", u1, u2)
	}

	env := SanitizedCommandEnv([]string{
		"PATH=/usr/bin",
		"HTTP_PROXY=http://127.0.0.1:7890",
		"https_proxy=http://127.0.0.1:7890",
		"ALL_PROXY=socks5://127.0.0.1:7891",
		"PROXY_HOST=http://127.0.0.1:7890",
		"GITHUB_TOKEN=ghp_supersecret1234567890",
		"GITHUB_KEY=ghp_anothersecret1234567890",
		"HOME=/root",
	})
	for _, e := range env {
		upper := strings.ToUpper(e)
		if strings.Contains(upper, "PROXY") || strings.Contains(upper, "GITHUB_TOKEN") || strings.Contains(upper, "GITHUB_KEY") {
			t.Fatalf("proxy or github secret env var was not stripped: %s", e)
		}
	}
	if len(env) != 2 {
		t.Fatalf("expected 2 surviving env vars, got %d: %v", len(env), env)
	}
}

func TestGitHubTokenAuthFallbackAndZeroMirrorLeak(t *testing.T) {
	const testToken = "ghp_ExampleSecretToken1234567890abcdef"
	t.Setenv("GITHUB_TOKEN", testToken)
	t.Setenv("GITHUB_PROXY", "")
	t.Setenv("MP_GITHUB_PROXY", "")
	t.Setenv("PROXY_HOST", "")
	t.Setenv("MP_PROXY_HOST", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("all_proxy", "")

	// 1. ResolveProxy exposes only boolean flag, never raw token; SanitizeText scrubs token patterns.
	rp := ResolveProxy(context.Background(), nil)
	if !rp.Diagnostics.GitHubTokenConfigured {
		t.Fatalf("expected GitHubTokenConfigured=true")
	}
	diagJSON, _ := json.Marshal(rp.Diagnostics)
	if strings.Contains(string(diagJSON), testToken) {
		t.Fatalf("raw github token leaked into ProxyDiagnostics: %s", string(diagJSON))
	}
	if !strings.Contains(rp.Diagnostics.APIRouteSummary, "GitHub Key") {
		t.Fatalf("expected GitHub Key note in APIRouteSummary, got %q", rp.Diagnostics.APIRouteSummary)
	}
	cleaned := SanitizeText("failed with Authorization: Bearer "+testToken+" and raw "+testToken, envProxySecrets()...)
	if strings.Contains(cleaned, testToken) || strings.Contains(cleaned, "ExampleSecretToken") {
		t.Fatalf("github token not scrubbed from log text: %s", cleaned)
	}

	// 2. Authenticated GitHub API call succeeds when token accepted.
	var sawAuthHeader string
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuthHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2.3.5","assets":[]}`))
	}))
	defer authSrv.Close()

	rel, route, err := FetchLatestCFSTRelease(context.Background(), nil, rp, authSrv.URL)
	if err != nil {
		t.Fatalf("authenticated FetchLatestCFSTRelease failed: %v", err)
	}
	if rel.TagName != "v2.3.5" || route != "direct+github_token" || sawAuthHeader != "Bearer "+testToken {
		t.Fatalf("unexpected auth fetch result: rel=%+v route=%q auth=%q", rel, route, sawAuthHeader)
	}

	// 3. Expired/invalid token (401) automatically falls back to anonymous request.
	fallbackCalls := 0
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls++
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2.3.5","assets":[]}`))
	}))
	defer fallbackSrv.Close()

	rel2, route2, err2 := FetchLatestCFSTRelease(context.Background(), nil, rp, fallbackSrv.URL)
	if err2 != nil || rel2.TagName != "v2.3.5" || route2 != "direct" || fallbackCalls != 2 {
		t.Fatalf("expected 401 -> anonymous fallback, got rel=%+v route=%q calls=%d err=%v", rel2, route2, fallbackCalls, err2)
	}

	// 4. Mirror fallback (github_proxy) must NEVER receive Authorization header.
	var mirrorSawAuth string
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorSawAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2.3.5","assets":[]}`))
	}))
	defer mirrorSrv.Close()

	failDirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer failDirectSrv.Close()

	rpMirror := rp
	rpMirror.EffectiveGitHubProxy = mirrorSrv.URL
	rel3, route3, err3 := FetchLatestCFSTRelease(context.Background(), nil, rpMirror, failDirectSrv.URL)
	if err3 != nil || rel3.TagName != "v2.3.5" || route3 != "github_proxy" {
		t.Fatalf("mirror fallback failed: rel=%+v route=%q err=%v", rel3, route3, err3)
	}
	if mirrorSawAuth != "" {
		t.Fatalf("SECURITY VIOLATION: GitHub token leaked to github_proxy mirror: %q", mirrorSawAuth)
	}
}

func TestAdditionalArgsAllowlistAndInjectionRejection(t *testing.T) {
	okArgs, err := ParseAdditionalArgs(`-tll 10 -httping-code 200 -cfcolo HKG,NRT -debug`)
	if err != nil {
		t.Fatalf("expected valid additional_args to pass, got: %v", err)
	}
	if len(okArgs) != 7 {
		t.Fatalf("unexpected parsed args: %v", okArgs)
	}

	badInputs := []string{
		"-f /etc/passwd",
		"-o=/tmp/evil.csv",
		"-p 10",
		"-dd; rm -rf /",
		"-tll 10 | cat /etc/shadow",
		"-url http://example.com/$(whoami)",
		"-cfcolo INVALID123",
		"--unknown-flag 1",
	}
	for _, bad := range badInputs {
		if _, err := ParseAdditionalArgs(bad); err == nil {
			t.Fatalf("expected ParseAdditionalArgs(%q) to be rejected", bad)
		}
	}
}

func TestParseResultCSVAndBOM(t *testing.T) {
	csvData := "\xEF\xBB\xBFIP 地址,已发送,已接收,丢包率,平均延迟,下载速度(MB/s),地区码\n" +
		"104.16.132.229,4,4,0.00,38.42,14.25,HKG\n" +
		"172.64.155.12,4,3,0.25,52.10,0.00,\n" +
		"not-an-ip,4,4,0.00,10.00,5.00,LAX\n"

	rows, err := ParseResultCSV([]byte(csvData), "ipv4", "104.16.132.229")
	if err != nil {
		t.Fatalf("ParseResultCSV failed: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 valid ipv4 rows, got %d (%+v)", len(rows), rows)
	}
	if rows[0].IP != "104.16.132.229" || !rows[0].Active || rows[0].Colo != "HKG" || rows[0].SpeedMBS != 14.25 {
		t.Fatalf("unexpected row[0]: %+v", rows[0])
	}
	if rows[1].IP != "172.64.155.12" || rows[1].Active || rows[1].LossRate != 0.25 {
		t.Fatalf("unexpected row[1]: %+v", rows[1])
	}

	// 6-column IPv6 TCPing output (no colo column)
	v6CSV := "IP 地址,已发送,已接收,丢包率,平均延迟,下载速度(MB/s)\n2606:4700::6810:84e5,4,4,0.00,45.50,12.10\n"
	v6Rows, err := ParseResultCSV([]byte(v6CSV), "ipv6", "")
	if err != nil || len(v6Rows) != 1 || v6Rows[0].Family != "ipv6" {
		t.Fatalf("unexpected ipv6 parse: err=%v rows=%+v", err, v6Rows)
	}
}

func makeTestTarGz(t *testing.T, files map[string]string, addSymlink bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if addSymlink {
		if err := tw.WriteHeader(&tar.Header{
			Name:     "evil_link",
			Typeflag: tar.TypeSymlink,
			Linkname: "/etc/passwd",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestArchiveExtractionDownloadAndZipSlipGuards(t *testing.T) {
	dir := t.TempDir()
	asset := PlatformAsset{
		OSArch:           "linux/amd64",
		AssetName:        "cfst_linux_amd64.tar.gz",
		ArchiveType:      "tar.gz",
		BinaryName:       "cfst",
		LegacyBinaryName: "CloudflareST",
	}

	// 1. Valid tar.gz + SHA-256 verification through local HTTP server
	goodTar := makeTestTarGz(t, map[string]string{
		"cfst":     "#!/bin/sh\necho ok\n",
		"ip.txt":   "104.16.0.0/13\n172.64.0.0/13\n",
		"ipv6.txt": "2606:4700::/32\n",
		"README":   "ignored file",
	}, false)
	sum := sha256.Sum256(goodTar)
	digest := "sha256:" + hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(goodTar)
	}))
	defer srv.Close()

	dstArchive := filepath.Join(dir, "dl.tar.gz")
	rp := ResolvedProxy{Diagnostics: ProxyDiagnostics{Mode: "direct"}}
	route, verified, err := DownloadArchiveWithFallback(context.Background(), rp, srv.URL+"/cfst.tar.gz", dstArchive, digest)
	if err != nil || route != "direct" || !verified {
		t.Fatalf("DownloadArchiveWithFallback failed: route=%s verified=%v err=%v", route, verified, err)
	}

	binPath, err := InstallCFSTFromArchive(dstArchive, "tar.gz", dir, asset)
	if err != nil {
		t.Fatalf("InstallCFSTFromArchive failed: %v", err)
	}
	if filepath.Base(binPath) != "cfst" {
		t.Fatalf("unexpected installed bin: %s", binPath)
	}
	if CountNonEmptyIPFileLines(filepath.Join(dir, "ip.txt")) != 2 {
		t.Fatalf("expected 2 lines in ip.txt")
	}
	if _, err := os.Stat(filepath.Join(dir, "README")); !os.IsNotExist(err) {
		t.Fatalf("non-allowlisted README should not have been extracted")
	}

	// 2. Bad SHA-256 rejected
	if _, _, err := DownloadArchiveWithFallback(context.Background(), rp, srv.URL+"/cfst.tar.gz", dstArchive, "sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}

	// 3. ZipSlip path traversal rejected while preserving existing cfst binary
	badZip := makeTestZip(t, map[string]string{"../cfst": "pwned"})
	badZipPath := filepath.Join(dir, "bad.zip")
	_ = os.WriteFile(badZipPath, badZip, 0o600)
	if _, err := InstallCFSTFromArchive(badZipPath, "zip", dir, asset); err == nil {
		t.Fatalf("expected ZipSlip traversal to be rejected")
	}
	if gotBin, _ := os.ReadFile(binPath); !strings.Contains(string(gotBin), "echo ok") {
		t.Fatalf("existing working binary was corrupted on failed install")
	}

	// 4. Tar symlink rejected
	symTar := makeTestTarGz(t, map[string]string{"cfst": "ok"}, true)
	symTarPath := filepath.Join(dir, "sym.tar.gz")
	_ = os.WriteFile(symTarPath, symTar, 0o600)
	if _, err := InstallCFSTFromArchive(symTarPath, "tar.gz", dir, asset); err == nil {
		t.Fatalf("expected symlink tar entry to be rejected")
	}
}

func TestCanonicalHostAndExtraDomains(t *testing.T) {
	if h, ok, _ := ExtractCanonicalHost("https://www.m-team.cc:443/browse"); !ok || h != "www.m-team.cc" {
		t.Fatalf("expected www. subdomain preserved, got h=%q ok=%v", h, ok)
	}
	if _, ok, reason := ExtractCanonicalHost("104.16.132.229"); ok || reason != "IP 地址不可写 Hosts" {
		t.Fatalf("expected IP rejected with clear reason, got ok=%v reason=%q", ok, reason)
	}
	if _, ok, reason := ExtractCanonicalHost("prowlarr_indexer.12"); ok || reason != "内部虚拟索引器域名" {
		t.Fatalf("expected virtual indexer rejected, got ok=%v reason=%q", ok, reason)
	}
	if _, ok, reason := ExtractCanonicalHost(""); ok || reason != "缺少域名" {
		t.Fatalf("expected empty domain rejected, got ok=%v reason=%q", ok, reason)
	}

	valid, invalid := ParseExtraDomains("api.themoviedb.org\npt.example.com, 1.2.3.4; bad domain")
	if len(valid) != 2 || valid[0] != "api.themoviedb.org" || valid[1] != "pt.example.com" {
		t.Fatalf("unexpected valid extra domains: %v", valid)
	}
	if len(invalid) < 2 {
		t.Fatalf("expected invalid domains reported, got: %v", invalid)
	}
}

func TestManagedHostsApplyClearRestoreAndSyncDrift(t *testing.T) {
	dir := t.TempDir()
	hostsFile := filepath.Join(dir, "hosts")
	origContent := "127.0.0.1 localhost\r\n192.168.1.5 nas.local\r\n"
	if err := os.WriteFile(hostsFile, []byte(origContent), 0o644); err != nil {
		t.Fatal(err)
	}

	domains := []string{"kp.m-team.cc", "api.themoviedb.org"}
	ts, err := ApplyManagedHosts(hostsFile, dir, "dual", "104.16.132.229", "2606:4700::6810:84e5", domains)
	if err != nil {
		t.Fatalf("ApplyManagedHosts failed: %v", err)
	}

	raw, _ := os.ReadFile(hostsFile)
	text := string(raw)
	if !strings.Contains(text, "192.168.1.5 nas.local") {
		t.Fatalf("unmanaged hosts line was lost:\n%s", text)
	}
	if !strings.Contains(text, hostsMarkerStart) || !strings.Contains(text, hostsMarkerEnd) {
		t.Fatalf("missing markers:\n%s", text)
	}
	if !strings.Contains(text, "104.16.132.229 kp.m-team.cc") || !strings.Contains(text, "2606:4700::6810:84e5 kp.m-team.cc") {
		t.Fatalf("missing dual-stack entries:\n%s", text)
	}
	if !strings.Contains(text, "\r\n") {
		t.Fatalf("expected CRLF preserved")
	}

	// Verify in_sync == true when matching
	st, byV4, byV6 := InspectHosts(hostsFile, dir, "dual", "104.16.132.229", "2606:4700::6810:84e5", domains, ts)
	if !st.ManagedActive || !st.InSync || !st.HasBackup || len(st.DockerExtraHosts) != 4 {
		t.Fatalf("unexpected synced hosts status: %+v", st)
	}
	if byV4["kp.m-team.cc"] != "104.16.132.229" || byV6["kp.m-team.cc"] != "2606:4700::6810:84e5" {
		t.Fatalf("unexpected parsed domain maps: v4=%v v6=%v", byV4, byV6)
	}

	// Verify drift detection when IP changes
	stDrift, _, _ := InspectHosts(hostsFile, dir, "dual", "172.64.155.12", "2606:4700::6810:84e5", domains, ts)
	if stDrift.InSync {
		t.Fatalf("expected in_sync=false after active IP changed")
	}

	// Clear removes only managed block
	if err := ClearManagedHosts(hostsFile, dir); err != nil {
		t.Fatalf("ClearManagedHosts failed: %v", err)
	}
	afterClear, _ := os.ReadFile(hostsFile)
	if strings.Contains(string(afterClear), hostsMarkerStart) || !strings.Contains(string(afterClear), "192.168.1.5 nas.local") {
		t.Fatalf("unexpected hosts after clear:\n%s", string(afterClear))
	}

	// Restore brings back previous backup
	backupName, err := RestoreHostsBackup(hostsFile, dir)
	if err != nil || backupName == "" {
		t.Fatalf("RestoreHostsBackup failed: %v", err)
	}
	afterRestore, _ := os.ReadFile(hostsFile)
	if !strings.Contains(string(afterRestore), "104.16.132.229 kp.m-team.cc") {
		t.Fatalf("restore did not recover managed hosts:\n%s", string(afterRestore))
	}
}

func TestPluginEndToEndRoutesSecurityAndSpeedtest(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	hostsFile := filepath.Join(dataDir, "test_hosts")
	if err := os.WriteFile(hostsFile, []byte("127.0.0.1 localhost\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PROXY_HOST", "http://admin:superSecretPwd@127.0.0.1:7890")
	t.Setenv("GITHUB_PROXY", "https://ghfast.top")

	releaseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2.3.5","assets":[]}`))
	}))
	defer releaseSrv.Close()

	p := NewCFSTPlugin()
	p.releaseAPIURL = releaseSrv.URL
	p.binaryMeta.Version = "v2.3.5"
	// Pre-populate fake binary & ip files so offline speedtest runs without network
	_ = os.WriteFile(filepath.Join(dataDir, p.asset.BinaryName), []byte("stub-binary"), 0o755)
	_ = os.WriteFile(filepath.Join(dataDir, "ip.txt"), []byte("104.16.0.0/13\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dataDir, "ipv6.txt"), []byte("2606:4700::/32\n"), 0o644)

	p.siteListFn = func(_ context.Context) ([]pluginsdk.SiteSummary, error) {
		return []pluginsdk.SiteSummary{
			{ID: 1, Name: "M-Team", Domain: "kp.m-team.cc", Enabled: true, RSS: true},
			{ID: 2, Name: "ProwlarrVirtual", Domain: "prowlarr_indexer.12", Enabled: true},
		}, nil
	}
	p.probeFn = func(_ context.Context, targets []SiteBindingItem) []SiteProbeResult {
		out := make([]SiteProbeResult, len(targets))
		for i, s := range targets {
			out[i] = SiteProbeResult{
				SiteID:       s.ID,
				Host:         s.Host,
				IsCloudflare: s.Host == "kp.m-team.cc",
				ServerHeader: "cloudflare",
				StatusCode:   200,
				CheckedAt:    "2026-12-20 08:00:00",
			}
		}
		return out
	}

	var notifiedTitle string
	p.notifyFn = func(_ context.Context, title, _ string) error {
		notifiedTitle = title
		return nil
	}

	p.runBinaryFn = func(_ context.Context, _ string, _ string, args []string, _ time.Duration) (string, error) {
		var outPath, inPath string
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "-o" {
				outPath = args[i+1]
			}
			if args[i] == "-f" {
				inPath = args[i+1]
			}
		}
		if strings.HasSuffix(inPath, "ipv6.txt") {
			_ = os.WriteFile(outPath, []byte("IP 地址,已发送,已接收,丢包率,平均延迟,下载速度(MB/s),地区码\n2606:4700::6810:84e5,4,4,0.00,41.2,11.5,NRT\n"), 0o644)
		} else {
			_ = os.WriteFile(outPath, []byte("IP 地址,已发送,已接收,丢包率,平均延迟,下载速度(MB/s),地区码\n104.16.132.229,4,4,0.00,35.4,15.8,HKG\n172.64.155.12,4,4,0.00,48.1,10.2,SIN\n"), 0o644)
		}
		return "ok", nil
	}

	initResp, err := p.Init(ctx, nil, pluginsdk.InitRequest{
		PluginID: pluginID,
		DataDir:  dataDir,
		Config: map[string]any{
			"enabled":            true,
			"hosts_path":         hostsFile,
			"ip_mode":            "dual",
			"auto_update_hosts":  true,
			"proxy_mode":         "direct", // legacy key silently ignored
			"auto_update_binary": false,    // legacy key silently ignored
			"selected_site_ids":  []int64{1, 999}, // 999 tests orphan detection
			"extra_domains":      []string{"api.themoviedb.org"},
		},
	})
	if err != nil || !initResp.OK || !initResp.Enabled {
		t.Fatalf("Init failed: err=%v resp=%+v", err, initResp)
	}

	// 1. ServeProxyHTTP /ping
	rec := httptest.NewRecorder()
	httpReq := httptest.NewRequest(http.MethodGet, "/ping", nil)
	httpReq.Header.Set(pluginsdk.HeaderRole, "user")
	p.ServeProxyHTTP(rec, httpReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "pong") {
		t.Fatalf("ServeProxyHTTP /ping failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. GET /config MUST mask inherited system proxy credentials and follow system auto mode
	cfgResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/config", Role: "admin"})
	if strings.Contains(string(cfgResp.Body), "superSecretPwd") {
		t.Fatalf("/config leaked plaintext system proxy password!")
	}
	if !strings.Contains(string(cfgResp.Body), `"effective_proxy_host_masked":"http://***:***@127.0.0.1:7890"`) || !strings.Contains(string(cfgResp.Body), `"proxy_host_source":"env"`) {
		t.Fatalf("/config missing masked system proxy diagnostics: %s", string(cfgResp.Body))
	}

	// 3. GET /sites & POST /sites/probe
	sitesResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/sites", Role: "admin"})
	if !strings.Contains(string(sitesResp.Body), `"invalid_reason":"内部虚拟索引器域名"`) || !strings.Contains(string(sitesResp.Body), `"orphaned_site_ids":[999]`) {
		t.Fatalf("/sites missing expected diagnostics: %s", string(sitesResp.Body))
	}
	probeResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/sites/probe", Body: []byte(`{}`), Role: "admin"})
	if !strings.Contains(string(probeResp.Body), `"cloudflare_count":1`) {
		t.Fatalf("/sites/probe failed: %s", string(probeResp.Body))
	}

	// 4. POST /sites/bindings with invalid extra domain reported
	bindResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/sites/bindings",
		Body:   []byte(`{"selected_site_ids":[1],"extra_domains":"api.themoviedb.org\n1.2.3.4"}`),
		Role:   "admin",
	})
	if !strings.Contains(string(bindResp.Body), `"invalid_extra_domains":["1.2.3.4"]`) {
		t.Fatalf("/sites/bindings missing invalid_extra_domains: %s", string(bindResp.Body))
	}

	// 5. Synchronous dual-stack speedtest -> auto-writes hosts + notifies!
	runResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/speedtest/run",
		Body:   []byte(`{"async":false}`),
		Role:   "admin",
	})
	if !strings.Contains(string(runResp.Body), `"best_ipv4":"104.16.132.229"`) || !strings.Contains(string(runResp.Body), `"best_ipv6":"2606:4700::6810:84e5"`) || !strings.Contains(string(runResp.Body), `"hosts_applied":true`) {
		t.Fatalf("/speedtest/run unexpected body: %s", string(runResp.Body))
	}
	if notifiedTitle == "" {
		t.Fatalf("expected notification on IP change")
	}

	// 6. GET /status verifies no secret leak, synced hosts, and history
	statusResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/status", Role: "admin"})
	if strings.Contains(string(statusResp.Body), "superSecretPwd") {
		t.Fatalf("/status leaked proxy password!")
	}
	if !strings.Contains(string(statusResp.Body), `"in_sync":true`) || !strings.Contains(string(statusResp.Body), `"primary_ip":"104.16.132.229"`) {
		t.Fatalf("/status missing synced state: %s", string(statusResp.Body))
	}

	// 7. POST /hosts/apply picking second IPv4 preserves IPv6
	applyResp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/hosts/apply",
		Body:   []byte(`{"ipv4":"172.64.155.12"}`),
		Role:   "admin",
	})
	if !strings.Contains(string(applyResp.Body), `"ipv4":"172.64.155.12"`) || !strings.Contains(string(applyResp.Body), `"ipv6":"2606:4700::6810:84e5"`) {
		t.Fatalf("/hosts/apply clobbered ipv6 or failed: %s", string(applyResp.Body))
	}

	// 7b. Cross-family apply (applying IPv6 while ip_mode=ipv4 with existing IPv4) promotes ip_mode=dual and keeps hosts.in_sync=true
	_ = p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/config",
		Body:   []byte(`{"ip_mode":"ipv4"}`),
		Role:   "admin",
	})
	crossApply := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/hosts/apply",
		Body:   []byte(`{"ipv6":"2606:4700::1"}`),
		Role:   "admin",
	})
	if !strings.Contains(string(crossApply.Body), `"success":true`) || !strings.Contains(string(crossApply.Body), `"in_sync":true`) {
		t.Fatalf("cross-family /hosts/apply failed: %s", string(crossApply.Body))
	}
	postCrossStatus := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/status", Role: "admin"})
	if !strings.Contains(string(postCrossStatus.Body), `"ip_mode":"dual"`) || !strings.Contains(string(postCrossStatus.Body), `"in_sync":true`) || !strings.Contains(string(postCrossStatus.Body), `"ipv6":"2606:4700::1"`) {
		t.Fatalf("post cross-family /status expected ip_mode=dual & in_sync=true, got: %s", string(postCrossStatus.Body))
	}

	// 8. Read-only hosts apply failure STILL returns preview & docker_extra_hosts in data
	roDir := filepath.Join(dataDir, "readonly_dir_as_hosts")
	_ = os.MkdirAll(roDir, 0o755)
	_ = p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: http.MethodPost,
		Action: "/config",
		Body:   []byte(`{"hosts_path":` + jsonQuote(roDir) + `}`),
		Role:   "admin",
	})
	failApply := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/hosts/apply", Body: []byte(`{}`), Role: "admin"})
	if !strings.Contains(string(failApply.Body), `"success":false`) || !strings.Contains(string(failApply.Body), `"docker_extra_hosts"`) || !strings.Contains(string(failApply.Body), `"managed_block_preview"`) {
		t.Fatalf("failed /hosts/apply must still return preview + docker_extra_hosts: %s", string(failApply.Body))
	}

	// 9. MCP, Workflow, UISchema, RuntimeStatus, Stop
	mcpStatus := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/mcp/get_cfst_status", Actor: "agent", Role: "user"})
	if !strings.Contains(string(mcpStatus.Body), `"primary_ip":"172.64.155.12"`) {
		t.Fatalf("/mcp/get_cfst_status failed: %s", string(mcpStatus.Body))
	}
	mcpRes := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/mcp/list_cfst_results", Body: []byte(`{"family":"ipv4","limit":1}`), Actor: "agent"})
	if !strings.Contains(string(mcpRes.Body), `"count":1`) {
		t.Fatalf("/mcp/list_cfst_results failed: %s", string(mcpRes.Body))
	}
	schema, err := p.UISchema(ctx)
	if err != nil || schema.RenderMode != pluginsdk.RenderModeHybrid || len(schema.KPIs) != 4 || len(schema.Tabs) != 3 {
		t.Fatalf("unexpected UISchema: err=%v schema=%+v", err, schema)
	}
	if en, _, jobs := p.RuntimeStatus(ctx); !en || len(jobs) != 1 {
		t.Fatalf("unexpected RuntimeStatus: en=%v jobs=%+v", en, jobs)
	}
	if err := p.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
