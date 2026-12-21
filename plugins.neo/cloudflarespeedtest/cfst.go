package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	cfstBinaryName       = "cfst"
	cfstLegacyBinaryName = "CloudflareST"
	maxExecOutputBytes   = 64 << 10
	maxProbeConcurrency  = 6
)

var (
	reCFColo = regexp.MustCompile(`^[A-Za-z]{3}(,[A-Za-z]{3})*$`)

	allowedCFSTBoolFlags = map[string]bool{
		"-httping": true,
		"-dd":      true,
		"-allip":   true,
		"-debug":   true,
	}

	allowedCFSTValueFlags = map[string]bool{
		"-n":            true,
		"-t":            true,
		"-dn":           true,
		"-dt":           true,
		"-tp":           true,
		"-url":          true,
		"-httping-code": true,
		"-cfcolo":       true,
		"-tl":           true,
		"-tll":          true,
		"-tlr":          true,
		"-sl":           true,
	}

	forbiddenCFSTFlags = map[string]bool{
		"-f":     true,
		"-o":     true,
		"-p":     true,
		"-v":     true,
		"-h":     true,
		"-help":  true,
		"--help": true,
	}

	allowedArchiveFiles = map[string]bool{
		"cfst":             true,
		"cfst.exe":         true,
		"CloudflareST":     true,
		"CloudflareST.exe": true,
		"ip.txt":           true,
		"ipv6.txt":         true,
	}
)

// NormalizeIPMode normalizes ip_mode to ipv4, ipv6, or dual.
func NormalizeIPMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ipv6":
		return "ipv6"
	case "dual", "both":
		return "dual"
	default:
		return "ipv4"
	}
}

// SpeedResult represents one ranked candidate IP row parsed from cfst result.csv.
type SpeedResult struct {
	Rank      int     `json:"rank"`
	IP        string  `json:"ip"`
	Family    string  `json:"family"`
	Sent      int     `json:"sent"`
	Received  int     `json:"received"`
	LossRate  float64 `json:"loss_rate"`
	LatencyMS float64 `json:"latency_ms"`
	SpeedMBS  float64 `json:"speed_mbs"`
	Colo      string  `json:"colo"`
	Active    bool    `json:"active"`
}

// BinaryMeta persists installed binary metadata in plugin KV storage.
type BinaryMeta struct {
	Version        string `json:"version"`
	LatestVersion  string `json:"latest_version"`
	SHA256Verified bool   `json:"sha256_verified"`
	InstalledAt    string `json:"installed_at"`
	LastError      string `json:"last_error"`
}

// BinaryStatus is exposed in /status and /binary responses.
type BinaryStatus struct {
	Name            string `json:"name"`
	Installed       bool   `json:"installed"`
	Version         string `json:"version"`
	LatestVersion   string `json:"latest_version"`
	UpdateAvailable bool   `json:"update_available"`
	BinaryPath      string `json:"binary_path"`
	DataDir         string `json:"data_dir"`
	OSArch          string `json:"os_arch"`
	AssetName       string `json:"asset_name"`
	SHA256Verified  bool   `json:"sha256_verified"`
	IPv4Lines       int    `json:"ip_v4_lines"`
	IPv6Lines       int    `json:"ip_v6_lines"`
	Error           string `json:"error"`
}

// PlatformAsset maps GOOS/GOARCH to the matching XIU2/CloudflareSpeedTest release asset.
type PlatformAsset struct {
	OSArch           string
	AssetName        string
	ArchiveType      string // "tar.gz" or "zip"
	BinaryName       string
	LegacyBinaryName string
}

// DetectLinuxARMVariant inspects /proc/cpuinfo on Linux/arm to distinguish armv7/armv6/armv5.
func DetectLinuxARMVariant() string {
	if runtime.GOOS != "linux" || runtime.GOARCH != "arm" {
		return ""
	}
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return "armv7"
	}
	lower := strings.ToLower(string(raw))
	switch {
	case strings.Contains(lower, "armv7") || strings.Contains(lower, "v7l"):
		return "armv7"
	case strings.Contains(lower, "armv6") || strings.Contains(lower, "v6l"):
		return "armv6"
	case strings.Contains(lower, "armv5") || strings.Contains(lower, "v5t"):
		return "armv5"
	default:
		return "armv7"
	}
}

// ResolvePlatformAsset maps target OS/arch to XIU2/CloudflareSpeedTest v2.3+ asset metadata.
func ResolvePlatformAsset(goos, goarch, armVariant string) (PlatformAsset, error) {
	osKey := strings.ToLower(strings.TrimSpace(goos))
	archKey := strings.ToLower(strings.TrimSpace(goarch))

	switch osKey {
	case "linux":
		switch archKey {
		case "amd64":
			return PlatformAsset{
				OSArch:           "linux/amd64",
				AssetName:        "cfst_linux_amd64.tar.gz",
				ArchiveType:      "tar.gz",
				BinaryName:       cfstBinaryName,
				LegacyBinaryName: cfstLegacyBinaryName,
			}, nil
		case "arm64":
			return PlatformAsset{
				OSArch:           "linux/arm64",
				AssetName:        "cfst_linux_arm64.tar.gz",
				ArchiveType:      "tar.gz",
				BinaryName:       cfstBinaryName,
				LegacyBinaryName: cfstLegacyBinaryName,
			}, nil
		case "arm":
			v := strings.ToLower(strings.TrimSpace(armVariant))
			switch v {
			case "5", "v5", "armv5":
				v = "armv5"
			case "6", "v6", "armv6":
				v = "armv6"
			default:
				v = "armv7"
			}
			return PlatformAsset{
				OSArch:           "linux/arm/" + strings.TrimPrefix(v, "arm"),
				AssetName:        "cfst_linux_" + v + ".tar.gz",
				ArchiveType:      "tar.gz",
				BinaryName:       cfstBinaryName,
				LegacyBinaryName: cfstLegacyBinaryName,
			}, nil
		case "386":
			return PlatformAsset{
				OSArch:           "linux/386",
				AssetName:        "cfst_linux_386.tar.gz",
				ArchiveType:      "tar.gz",
				BinaryName:       cfstBinaryName,
				LegacyBinaryName: cfstLegacyBinaryName,
			}, nil
		}
	case "darwin":
		switch archKey {
		case "arm64":
			return PlatformAsset{
				OSArch:           "darwin/arm64",
				AssetName:        "cfst_darwin_arm64.zip",
				ArchiveType:      "zip",
				BinaryName:       cfstBinaryName,
				LegacyBinaryName: cfstLegacyBinaryName,
			}, nil
		case "amd64":
			return PlatformAsset{
				OSArch:           "darwin/amd64",
				AssetName:        "cfst_darwin_amd64.zip",
				ArchiveType:      "zip",
				BinaryName:       cfstBinaryName,
				LegacyBinaryName: cfstLegacyBinaryName,
			}, nil
		}
	case "windows":
		switch archKey {
		case "amd64":
			return PlatformAsset{
				OSArch:           "windows/amd64",
				AssetName:        "cfst_windows_amd64.zip",
				ArchiveType:      "zip",
				BinaryName:       cfstBinaryName + ".exe",
				LegacyBinaryName: cfstLegacyBinaryName + ".exe",
			}, nil
		case "arm64":
			return PlatformAsset{
				OSArch:           "windows/arm64",
				AssetName:        "cfst_windows_arm64.zip",
				ArchiveType:      "zip",
				BinaryName:       cfstBinaryName + ".exe",
				LegacyBinaryName: cfstLegacyBinaryName + ".exe",
			}, nil
		case "386":
			return PlatformAsset{
				OSArch:           "windows/386",
				AssetName:        "cfst_windows_386.zip",
				ArchiveType:      "zip",
				BinaryName:       cfstBinaryName + ".exe",
				LegacyBinaryName: cfstLegacyBinaryName + ".exe",
			}, nil
		}
	}
	return PlatformAsset{}, fmt.Errorf("暂不支持的系统架构: %s/%s", osKey, archKey)
}

// ResolvePluginDataDir selects the first writable persistent directory for cfst binary and backups.
func ResolvePluginDataDir(reqDataDir, reqTempDir string) string {
	candidates := make([]string, 0, 6)
	if s := strings.TrimSpace(reqDataDir); s != "" {
		candidates = append(candidates, s)
	}
	if s := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDataDir)); s != "" {
		candidates = append(candidates, s)
	}
	if exeDir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); exeDir != "" {
		candidates = append(candidates, filepath.Join(exeDir, "data"))
	}
	if s := strings.TrimSpace(reqTempDir); s != "" {
		candidates = append(candidates, filepath.Join(s, "cfst-data"))
	}
	if s := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginTempDir)); s != "" {
		candidates = append(candidates, filepath.Join(s, "cfst-data"))
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheDir) != "" {
		candidates = append(candidates, filepath.Join(cacheDir, "mp-neo-cloudflarespeedtest"))
	}
	candidates = append(candidates, filepath.Join(os.TempDir(), "mp-neo-cloudflarespeedtest"))

	for _, dir := range candidates {
		if ensureWritableDir(dir) {
			return filepath.Clean(dir)
		}
	}
	return filepath.Join(os.TempDir(), "mp-neo-cloudflarespeedtest")
}

func ensureWritableDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".mp-cfst-dirprobe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// FindInstalledCFSTBinary locates cfst (or legacy CloudflareST) executable inside dataDir, dataDir/bin, or system PATH.
func FindInstalledCFSTBinary(dataDir string, asset PlatformAsset) (binPath string, binName string) {
	candidates := make([]string, 0, 2)
	if asset.BinaryName != "" {
		candidates = append(candidates, asset.BinaryName)
	}
	if asset.LegacyBinaryName != "" && asset.LegacyBinaryName != asset.BinaryName {
		candidates = append(candidates, asset.LegacyBinaryName)
	}
	if strings.TrimSpace(dataDir) != "" {
		for _, dir := range []string{dataDir, filepath.Join(dataDir, "bin")} {
			for _, candidate := range candidates {
				p := filepath.Join(dir, candidate)
				if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Size() > 0 {
					return p, candidate
				}
			}
		}
	}
	for _, candidate := range candidates {
		if p, err := exec.LookPath(candidate); err == nil && strings.TrimSpace(p) != "" {
			if info, statErr := os.Stat(p); statErr == nil && !info.IsDir() && info.Size() > 0 {
				return p, candidate
			}
		}
	}
	return "", asset.BinaryName
}

// ResolveIPListFile locates ip.txt or ipv6.txt in dataDir, dataDir/bin, or alongside the installed binary.
func ResolveIPListFile(dataDir, binPath, fileName string) string {
	dirs := make([]string, 0, 3)
	if strings.TrimSpace(dataDir) != "" {
		dirs = append(dirs, dataDir, filepath.Join(dataDir, "bin"))
	}
	if strings.TrimSpace(binPath) != "" {
		dirs = append(dirs, filepath.Dir(binPath))
	}
	seen := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		clean := filepath.Clean(dir)
		if clean == "" || clean == "." || seen[clean] {
			continue
		}
		seen[clean] = true
		p := filepath.Join(clean, fileName)
		if CountNonEmptyIPFileLines(p) > 0 {
			return p
		}
	}
	if strings.TrimSpace(dataDir) != "" {
		return filepath.Join(dataDir, fileName)
	}
	return fileName
}

// CountNonEmptyIPFileLines counts non-empty, non-comment CIDR lines in ip.txt or ipv6.txt.
func CountNonEmptyIPFileLines(filePath string) int {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		count++
	}
	return count
}

// InspectBinary inspects dataDir (and system PATH) for installed cfst binary and IP list files.
func InspectBinary(dataDir string, meta BinaryMeta, asset PlatformAsset) BinaryStatus {
	binPath, binName := FindInstalledCFSTBinary(dataDir, asset)
	installed := binPath != ""
	updateAvail := false
	if meta.LatestVersion != "" && meta.Version != "" && meta.LatestVersion != meta.Version {
		updateAvail = true
	}
	return BinaryStatus{
		Name:            strings.TrimSuffix(binName, ".exe"),
		Installed:       installed,
		Version:         meta.Version,
		LatestVersion:   meta.LatestVersion,
		UpdateAvailable: updateAvail,
		BinaryPath:      binPath,
		DataDir:         dataDir,
		OSArch:          asset.OSArch,
		AssetName:       asset.AssetName,
		SHA256Verified:  meta.SHA256Verified,
		IPv4Lines:       CountNonEmptyIPFileLines(ResolveIPListFile(dataDir, binPath, "ip.txt")),
		IPv6Lines:       CountNonEmptyIPFileLines(ResolveIPListFile(dataDir, binPath, "ipv6.txt")),
		Error:           meta.LastError,
	}
}

// validateArchiveEntryPath blocks ZipSlip/TarSlip traversal and filters to allowlisted basenames.
func validateArchiveEntryPath(rawName string) (baseName string, allowed bool, err error) {
	if strings.ContainsRune(rawName, '\x00') {
		return "", false, fmt.Errorf("压缩包包含非法路径字符")
	}
	slash := strings.ReplaceAll(rawName, "\\", "/")
	if strings.HasPrefix(slash, "/") || (len(slash) >= 2 && slash[1] == ':') {
		return "", false, fmt.Errorf("压缩包包含非法绝对路径: %s", rawName)
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", false, fmt.Errorf("压缩包包含路径穿越条目: %s", rawName)
		}
	}
	cleaned := path.Clean(slash)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false, fmt.Errorf("压缩包包含非法路径: %s", rawName)
	}
	base := path.Base(cleaned)
	if !allowedArchiveFiles[base] {
		return "", false, nil
	}
	return base, true, nil
}

// ExtractCFSTArchive extracts allowlisted CFST files from .tar.gz or .zip into stagingDir
// using pure Go stdlib with path-traversal, symlink, and size-cap guards.
func ExtractCFSTArchive(archivePath, archiveType, stagingDir string) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(archiveType)) {
	case "tar.gz", "tgz":
		return extractTarGz(archivePath, stagingDir)
	case "zip":
		return extractZip(archivePath, stagingDir)
	default:
		return nil, fmt.Errorf("不支持的压缩包格式: %s", archiveType)
	}
}

func extractTarGz(archivePath, stagingDir string) ([]string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("解压 gzip 失败: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	extracted := make([]string, 0, 4)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取 tar 条目失败: %w", err)
		}

		// Reject symlinks/hardlinks/devices outright for safety.
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink ||
			hdr.Typeflag == tar.TypeChar || hdr.Typeflag == tar.TypeBlock || hdr.Typeflag == tar.TypeFifo {
			return nil, fmt.Errorf("压缩包包含被禁止的链接或设备条目: %s", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}

		base, ok, verr := validateArchiveEntryPath(hdr.Name)
		if verr != nil {
			return nil, verr
		}
		if !ok {
			continue
		}
		if hdr.Size > maxArchiveBytes {
			return nil, fmt.Errorf("压缩包条目 %s 超出大小上限", base)
		}

		dstPath := filepath.Join(stagingDir, base)
		mode := os.FileMode(0o644)
		if isExecutableName(base) {
			mode = 0o755
		}
		if err := writeLimitedFile(dstPath, tr, maxArchiveBytes, mode); err != nil {
			return nil, err
		}
		extracted = append(extracted, base)
	}

	return extracted, nil
}

func extractZip(archivePath, stagingDir string) ([]string, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, fmt.Errorf("打开 zip 压缩包失败: %w", err)
	}
	defer zr.Close()

	extracted := make([]string, 0, 4)
	for _, zf := range zr.File {
		if zf.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("压缩包包含被禁止的符号链接条目: %s", zf.Name)
		}
		if zf.FileInfo().IsDir() {
			continue
		}
		base, ok, verr := validateArchiveEntryPath(zf.Name)
		if verr != nil {
			return nil, verr
		}
		if !ok {
			continue
		}
		if zf.UncompressedSize64 > uint64(maxArchiveBytes) {
			return nil, fmt.Errorf("压缩包条目 %s 超出大小上限", base)
		}

		rc, err := zf.Open()
		if err != nil {
			return nil, err
		}
		dstPath := filepath.Join(stagingDir, base)
		mode := os.FileMode(0o644)
		if isExecutableName(base) {
			mode = 0o755
		}
		werr := writeLimitedFile(dstPath, rc, maxArchiveBytes, mode)
		_ = rc.Close()
		if werr != nil {
			return nil, werr
		}
		extracted = append(extracted, base)
	}

	return extracted, nil
}

func isExecutableName(base string) bool {
	return base == "cfst" || base == "cfst.exe" || base == "CloudflareST" || base == "CloudflareST.exe"
}

func writeLimitedFile(dstPath string, src io.Reader, limit int64, mode os.FileMode) error {
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(src, limit+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return closeErr
	}
	if n > limit {
		_ = os.Remove(dstPath)
		return fmt.Errorf("解压文件超过 %d MiB 大小限制", limit>>20)
	}
	return os.Chmod(dstPath, mode)
}

// InstallCFSTFromArchive stages extraction in a temp directory and swaps files atomically into dataDir,
// ensuring an interrupted upgrade never destroys an existing working binary.
func InstallCFSTFromArchive(archivePath, archiveType, dataDir string, asset PlatformAsset) (string, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return "", fmt.Errorf("创建数据目录失败: %w", err)
	}
	stagingDir, err := os.MkdirTemp(dataDir, ".cfst-stage-*")
	if err != nil {
		return "", fmt.Errorf("创建解压暂存目录失败: %w", err)
	}
	defer os.RemoveAll(stagingDir)

	extracted, err := ExtractCFSTArchive(archivePath, archiveType, stagingDir)
	if err != nil {
		return "", err
	}

	var stagedBinName string
	for _, name := range extracted {
		if name == asset.BinaryName {
			stagedBinName = name
			break
		}
	}
	if stagedBinName == "" {
		for _, name := range extracted {
			if name == asset.LegacyBinaryName || isExecutableName(name) {
				stagedBinName = name
				break
			}
		}
	}
	if stagedBinName == "" {
		return "", fmt.Errorf("压缩包内未找到可执行文件 (%s)", asset.BinaryName)
	}

	// Swap extracted files into dataDir atomically (Windows requires removing destination before Rename).
	for _, name := range extracted {
		src := filepath.Join(stagingDir, name)
		dst := filepath.Join(dataDir, name)
		if err := replaceFileSafe(src, dst); err != nil {
			return "", fmt.Errorf("安装文件 %s 失败: %w", name, err)
		}
		if isExecutableName(name) {
			_ = os.Chmod(dst, 0o755)
		}
	}
	return filepath.Join(dataDir, stagedBinName), nil
}

func replaceFileSafe(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Windows or cross-file fallback: keep old file aside so rollback is possible if rename fails.
	backup := dst + ".old"
	hadOld := false
	if _, err := os.Stat(dst); err == nil {
		_ = os.Remove(backup)
		if err := os.Rename(dst, backup); err == nil {
			hadOld = true
		}
	}
	if err := os.Rename(src, dst); err != nil {
		if hadOld {
			_ = os.Rename(backup, dst)
		}
		return err
	}
	if hadOld {
		_ = os.Remove(backup)
	}
	return nil
}

// ParseAdditionalArgs validates and tokenizes optional extra cfst CLI flags under a strict allowlist.
func ParseAdditionalArgs(raw string) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if strings.ContainsAny(s, ";|&`$><\r\n\x00") {
		return nil, fmt.Errorf("高级参数包含不允许的 Shell 控制字符")
	}

	tokens, err := splitSimpleArgs(s)
	if err != nil {
		return nil, err
	}

	out := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		flagName := tok
		hasEqVal := false
		eqVal := ""
		if idx := strings.IndexByte(tok, '='); idx > 0 {
			flagName = tok[:idx]
			eqVal = tok[idx+1:]
			hasEqVal = true
		}

		if forbiddenCFSTFlags[flagName] {
			return nil, fmt.Errorf("安全策略禁止在高级参数中使用 %s（由插件受控管理）", flagName)
		}

		if allowedCFSTBoolFlags[flagName] {
			if hasEqVal {
				return nil, fmt.Errorf("开关参数 %s 不接受赋值形式", flagName)
			}
			out = append(out, flagName)
			continue
		}

		if allowedCFSTValueFlags[flagName] {
			var val string
			if hasEqVal {
				val = eqVal
			} else {
				if i+1 >= len(tokens) {
					return nil, fmt.Errorf("参数 %s 缺少取值", flagName)
				}
				i++
				val = tokens[i]
			}
			if strings.TrimSpace(val) == "" {
				return nil, fmt.Errorf("参数 %s 取值不能为空", flagName)
			}
			if flagName == "-url" {
				if msg := ValidateHTTPURL(val); msg != "" {
					return nil, fmt.Errorf("参数 -url 无效: %s", msg)
				}
			}
			if flagName == "-cfcolo" && !reCFColo.MatchString(val) {
				return nil, fmt.Errorf("参数 -cfcolo 必须为逗号分隔的 3 字母机场代码（如 HKG,NRT,SIN）")
			}
			out = append(out, flagName, val)
			continue
		}

		return nil, fmt.Errorf("高级参数包含未授权的标志或参数: %s", tok)
	}
	return out, nil
}

func splitSimpleArgs(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	var quote rune
	inToken := false

	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inToken = true
		case r == ' ' || r == '\t':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("高级参数存在未闭合引号")
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}

// BuildCFSTArgs assembles safe, non-shell command arguments for exec.CommandContext.
func BuildCFSTArgs(cfg PluginConfig, ipFilePath, outCSVPath string) ([]string, error) {
	args := make([]string, 0, 28)

	if cfg.TestThreads > 0 {
		args = append(args, "-n", strconv.Itoa(cfg.TestThreads))
	}
	if cfg.PingTimes > 0 {
		args = append(args, "-t", strconv.Itoa(cfg.PingTimes))
	}
	if cfg.DownloadCount > 0 {
		args = append(args, "-dn", strconv.Itoa(cfg.DownloadCount))
	}
	if cfg.DownloadTime > 0 {
		args = append(args, "-dt", strconv.Itoa(cfg.DownloadTime))
	}
	if cfg.TestPort > 0 {
		args = append(args, "-tp", strconv.Itoa(cfg.TestPort))
	}
	if cfg.MaxLatencyMS > 0 {
		args = append(args, "-tl", strconv.Itoa(cfg.MaxLatencyMS))
	}
	if cfg.MaxLossRate >= 0 && cfg.MaxLossRate <= 1 {
		args = append(args, "-tlr", strconv.FormatFloat(cfg.MaxLossRate, 'f', 2, 64))
	}
	if cfg.MinSpeedMBS > 0 {
		args = append(args, "-sl", strconv.FormatFloat(cfg.MinSpeedMBS, 'f', 2, 64))
	}
	if strings.TrimSpace(cfg.TestURL) != "" {
		args = append(args, "-url", strings.TrimSpace(cfg.TestURL))
	}
	if cfg.HTTPing {
		args = append(args, "-httping")
	}
	if strings.TrimSpace(cfg.CFColo) != "" {
		args = append(args, "-cfcolo", strings.ToUpper(strings.TrimSpace(cfg.CFColo)))
	}
	if cfg.DisableDownload {
		args = append(args, "-dd")
	}
	if cfg.AllIP {
		args = append(args, "-allip")
	}

	extra, err := ParseAdditionalArgs(cfg.AdditionalArgs)
	if err != nil {
		return nil, err
	}
	args = append(args, extra...)

	// Always enforce non-interactive output (-p 0) and plugin-controlled -f / -o at the tail.
	args = append(args, "-p", "0", "-f", ipFilePath, "-o", outCSVPath)
	return args, nil
}

// SanitizedCommandEnv removes proxy env vars so cfst always benchmarks direct ISP -> Cloudflare routes.
func SanitizedCommandEnv(baseEnv []string) []string {
	out := make([]string, 0, len(baseEnv))
	for _, entry := range baseEnv {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(entry[:eq]))
		switch key {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "PROXY_HOST", "MP_PROXY_HOST",
			"GITHUB_PROXY", "MP_GITHUB_PROXY",
			"GITHUB_TOKEN", "MP_GITHUB_TOKEN", "GITHUB_KEY", "MP_GITHUB_KEY", "GITHUB_API_KEY":
			continue
		}
		out = append(out, entry)
	}
	return out
}

// ParseResultCSV parses XIU2/CloudflareSpeedTest result.csv (6 or 7+ columns, optional UTF-8 BOM).
func ParseResultCSV(raw []byte, expectedFamily string, activeIP string) ([]SpeedResult, error) {
	trimmed := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if len(bytes.TrimSpace(trimmed)) == 0 {
		return []SpeedResult{}, nil
	}

	r := csv.NewReader(bytes.NewReader(trimmed))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true

	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("解析测速 CSV 失败: %w", err)
	}

	results := make([]SpeedResult, 0, len(records))
	rank := 0
	for _, rec := range records {
		if len(rec) < 5 {
			continue
		}
		ipRaw := strings.TrimSpace(rec[0])
		addr, err := netip.ParseAddr(ipRaw)
		if err != nil {
			// Header row or malformed line
			continue
		}
		addr = addr.Unmap()
		family := "ipv4"
		if addr.Is6() {
			family = "ipv6"
		}
		if expectedFamily != "" && family != expectedFamily {
			continue
		}

		sent, _ := strconv.Atoi(strings.TrimSpace(rec[1]))
		received, _ := strconv.Atoi(strings.TrimSpace(rec[2]))
		loss, _ := strconv.ParseFloat(strings.TrimSpace(rec[3]), 64)
		latency, _ := strconv.ParseFloat(strings.TrimSpace(rec[4]), 64)
		var speed float64
		if len(rec) >= 6 {
			speed, _ = strconv.ParseFloat(strings.TrimSpace(rec[5]), 64)
		}
		colo := ""
		if len(rec) >= 7 {
			colo = strings.TrimSpace(rec[6])
		}

		rank++
		ipStr := addr.String()
		results = append(results, SpeedResult{
			Rank:      rank,
			IP:        ipStr,
			Family:    family,
			Sent:      sent,
			Received:  received,
			LossRate:  loss,
			LatencyMS: latency,
			SpeedMBS:  speed,
			Colo:      colo,
			Active:    activeIP != "" && ipStr == activeIP,
		})
	}
	return results, nil
}

type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	cap int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() < b.cap {
		remain := b.cap - b.buf.Len()
		if len(p) > remain {
			_, _ = b.buf.Write(p[:remain])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// RunCFSTBinary executes cfst directly via exec.CommandContext (no shell) with bounded output and timeout.
func RunCFSTBinary(ctx context.Context, binPath, workDir string, args []string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, binPath, args...)
	cmd.Dir = workDir
	cmd.Env = SanitizedCommandEnv(os.Environ())
	out := &boundedBuffer{cap: maxExecOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = out

	err := cmd.Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return out.String(), fmt.Errorf("测速执行超时（%d 秒），可尝试开启「仅测延迟 (-dd)」或调大超时时间", int(timeout.Seconds()))
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return out.String(), context.Canceled
	}
	if err != nil {
		return out.String(), fmt.Errorf("执行 cfst 失败: %w", err)
	}
	return out.String(), nil
}

// SiteProbeResult holds one site's Cloudflare header probe outcome.
type SiteProbeResult struct {
	SiteID       int64  `json:"site_id"`
	Host         string `json:"host"`
	IsCloudflare bool   `json:"is_cloudflare"`
	ServerHeader string `json:"server_header"`
	StatusCode   int    `json:"status_code"`
	CheckedAt    string `json:"checked_at"`
	Error        string `json:"error,omitempty"`
}

// ProbeSitesCloudflare concurrently probes target site hosts (max 6, 5s timeout)
// to detect Cloudflare CDN via Server / CF-RAY response headers.
func ProbeSitesCloudflare(ctx context.Context, targets []SiteBindingItem) []SiteProbeResult {
	results := make([]SiteProbeResult, len(targets))
	if len(targets) == 0 {
		return results
	}

	cli, _ := BuildHTTPClient("", 5*time.Second)
	defer cli.CloseIdleConnections()
	cli.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return http.ErrUseLastResponse
		}
		return nil
	}

	sem := make(chan struct{}, maxProbeConcurrency)
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func(idx int, site SiteBindingItem) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = SiteProbeResult{
					SiteID:    site.ID,
					Host:      site.Host,
					CheckedAt: time.Now().Format("2006-01-02 15:04:05"),
					Error:     "探测已取消",
				}
				return
			}
			results[idx] = probeSingleSite(ctx, cli, site)
		}(i, target)
	}
	wg.Wait()
	return results
}

func probeSingleSite(ctx context.Context, cli *http.Client, site SiteBindingItem) SiteProbeResult {
	checkedAt := time.Now().Format("2006-01-02 15:04:05")
	res := SiteProbeResult{
		SiteID:    site.ID,
		Host:      site.Host,
		CheckedAt: checkedAt,
	}
	if !site.HostValid || site.Host == "" {
		res.Error = nonEmptyString(site.InvalidReason, "域名无效")
		return res
	}

	u := "https://" + site.Host + "/"
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(pCtx, http.MethodHead, u, nil)
	if err != nil {
		res.Error = SanitizeText(err.Error())
		return res
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MoviePilot-Neo-CFST/1.0)")

	resp, err := cli.Do(req)
	if err != nil {
		res.Error = SanitizeText(err.Error())
		return res
	}
	defer resp.Body.Close()

	// Fallback to lightweight GET if HEAD returns 405 Method Not Allowed without CF headers.
	if resp.StatusCode == http.StatusMethodNotAllowed &&
		resp.Header.Get("CF-RAY") == "" &&
		!strings.Contains(strings.ToLower(resp.Header.Get("Server")), "cloudflare") {
		_ = resp.Body.Close()
		getReq, gerr := http.NewRequestWithContext(pCtx, http.MethodGet, u, nil)
		if gerr == nil {
			getReq.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MoviePilot-Neo-CFST/1.0)")
			if getResp, derr := cli.Do(getReq); derr == nil {
				resp = getResp
				defer resp.Body.Close()
			}
		}
	}

	serverHdr := strings.TrimSpace(resp.Header.Get("Server"))
	cfRay := strings.TrimSpace(resp.Header.Get("CF-RAY"))
	isCF := strings.Contains(strings.ToLower(serverHdr), "cloudflare") || cfRay != ""

	res.StatusCode = resp.StatusCode
	res.ServerHeader = serverHdr
	res.IsCloudflare = isCF
	return res
}
