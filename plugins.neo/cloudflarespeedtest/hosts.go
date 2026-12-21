package main

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	hostsMarkerStart = "# >>> MoviePilot-Neo CloudflareSpeedTest START >>>"
	hostsMarkerEnd   = "# <<< MoviePilot-Neo CloudflareSpeedTest END <<<"
	origBackupName   = "hosts.orig.bak"
	prevBackupName   = "hosts.prev.bak"
)

var (
	reHostnameLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	hostsFileMu     sync.Mutex
)

// HostsEntry represents one managed IP -> domain line.
type HostsEntry struct {
	IP     string `json:"ip"`
	Family string `json:"family"`
	Domain string `json:"domain"`
}

// HostsStatus summarizes current managed /etc/hosts status, drift detection, Docker scope, and copy fallbacks.
type HostsStatus struct {
	Path                 string       `json:"path"`
	Writable             bool         `json:"writable"`
	Error                string       `json:"error"`
	InDocker             bool         `json:"in_docker"`
	ExternalHostsMounted bool         `json:"external_hosts_mounted"`
	ScopeNote            string       `json:"scope_note"`
	ManagedActive        bool         `json:"managed_active"`
	InSync               bool         `json:"in_sync"`
	MappedDomainCount    int          `json:"mapped_domain_count"`
	TargetDomainCount    int          `json:"target_domain_count"`
	ManagedBlockPreview  string       `json:"managed_block_preview"`
	CurrentManagedBlock  string       `json:"current_managed_block"`
	DockerExtraHosts     []string     `json:"docker_extra_hosts"`
	Entries              []HostsEntry `json:"entries"`
	LastAppliedAt        string       `json:"last_applied_at"`
	HasBackup            bool         `json:"has_backup"`
}

// DefaultHostsPath returns the platform default hosts file path.
func DefaultHostsPath() string {
	if runtime.GOOS == "windows" {
		sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		return filepath.Join(sysRoot, "System32", "drivers", "etc", "hosts")
	}
	return "/etc/hosts"
}

// ResolveHostsPath returns the custom hosts path or the OS default.
func ResolveHostsPath(custom string) string {
	s := strings.TrimSpace(custom)
	if s == "" {
		return DefaultHostsPath()
	}
	return filepath.Clean(s)
}

// ValidateHostsPath verifies a user-configured hosts_path override.
func ValidateHostsPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return "Hosts 文件路径不能包含控制字符"
	}
	cleaned := filepath.Clean(s)
	if !filepath.IsAbs(cleaned) {
		return "自定义 Hosts 路径必须为绝对路径"
	}
	if strings.Contains(s, "..") {
		return "Hosts 文件路径不允许包含 .."
	}
	return ""
}

// ExtractCanonicalHost resolves a canonical FQDN from a Neo site domain (or URL),
// preserving exact subdomains (including www.) and rejecting IPs or virtual indexer domains.
func ExtractCanonicalHost(raw string) (host string, valid bool, invalidReason string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false, "缺少域名"
	}
	if strings.ContainsAny(s, " \t\r\n#") {
		return "", false, "域名格式无效"
	}

	candidate := s
	if strings.Contains(candidate, "://") {
		u, err := url.Parse(candidate)
		if err != nil || strings.TrimSpace(u.Hostname()) == "" {
			return "", false, "域名格式无效"
		}
		candidate = u.Hostname()
	} else {
		if strings.Contains(candidate, "/") || strings.Contains(candidate, ":") {
			u, err := url.Parse("https://" + candidate)
			if err == nil && strings.TrimSpace(u.Hostname()) != "" {
				candidate = u.Hostname()
			}
		}
	}

	candidate = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(candidate), "."))
	if candidate == "" {
		return "", false, "缺少域名"
	}

	if _, err := netip.ParseAddr(candidate); err == nil {
		return "", false, "IP 地址不可写 Hosts"
	}

	if strings.HasPrefix(candidate, "prowlarr_indexer.") || strings.HasPrefix(candidate, "jackett_indexer.") {
		return "", false, "内部虚拟索引器域名"
	}

	if len(candidate) > 253 || !strings.Contains(candidate, ".") {
		return "", false, "域名格式无效"
	}

	labels := strings.Split(candidate, ".")
	for _, label := range labels {
		if !reHostnameLabel.MatchString(label) {
			return "", false, "域名格式无效"
		}
	}
	return candidate, true, ""
}

// ParseExtraDomains parses extra_domains from []string, []any, or delimiter-separated string.
func ParseExtraDomains(raw any) (valid []string, invalid []string) {
	var tokens []string
	switch v := raw.(type) {
	case nil:
		return []string{}, []string{}
	case string:
		tokens = splitDomainString(v)
	case []string:
		for _, item := range v {
			tokens = append(tokens, splitDomainString(item)...)
		}
	case []any:
		for _, item := range v {
			tokens = append(tokens, splitDomainString(toStringAny(item))...)
		}
	default:
		tokens = splitDomainString(toStringAny(v))
	}

	seenValid := make(map[string]bool)
	seenInvalid := make(map[string]bool)
	valid = make([]string, 0, len(tokens))
	invalid = make([]string, 0)

	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" || strings.HasPrefix(tok, "#") {
			continue
		}
		host, ok, _ := ExtractCanonicalHost(tok)
		if ok {
			if !seenValid[host] {
				seenValid[host] = true
				valid = append(valid, host)
			}
		} else {
			if !seenInvalid[tok] {
				seenInvalid[tok] = true
				invalid = append(invalid, tok)
			}
		}
	}
	return valid, invalid
}

func splitDomainString(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';' || r == ' ' || r == '\t'
	})
}

// ValidateIPForFamily validates an IP literal against "ipv4" or "ipv6".
func ValidateIPForFamily(raw, family string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", false
	}
	addr = addr.Unmap()
	switch family {
	case "ipv4":
		if addr.Is4() {
			return addr.String(), true
		}
	case "ipv6":
		if addr.Is6() {
			return addr.String(), true
		}
	}
	return "", false
}

// EffectiveApplyIPs determines which IPv4 and/or IPv6 should be written under ipMode.
func EffectiveApplyIPs(ipMode, ipv4, ipv6 string) (outV4 string, outV6 string) {
	v4, _ := ValidateIPForFamily(ipv4, "ipv4")
	v6, _ := ValidateIPForFamily(ipv6, "ipv6")
	switch NormalizeIPMode(ipMode) {
	case "ipv6":
		return "", v6
	case "dual":
		return v4, v6
	default:
		return v4, ""
	}
}

// BuildManagedEntries builds canonical HostsEntry rows and docker extra_hosts strings.
func BuildManagedEntries(ipMode, ipv4, ipv6 string, domains []string) ([]HostsEntry, []string) {
	useV4, useV6 := EffectiveApplyIPs(ipMode, ipv4, ipv6)
	cleanDomains := dedupeValidDomains(domains)

	entries := make([]HostsEntry, 0, len(cleanDomains)*2)
	extraHosts := make([]string, 0, len(cleanDomains)*2)
	for _, dom := range cleanDomains {
		if useV4 != "" {
			entries = append(entries, HostsEntry{IP: useV4, Family: "ipv4", Domain: dom})
			extraHosts = append(extraHosts, dom+":"+useV4)
		}
		if useV6 != "" {
			entries = append(entries, HostsEntry{IP: useV6, Family: "ipv6", Domain: dom})
			extraHosts = append(extraHosts, dom+":"+useV6)
		}
	}
	return entries, extraHosts
}

// BuildManagedBlock generates the exact locked 1:1 managed block text.
func BuildManagedBlock(ipMode, ipv4, ipv6 string, domains []string, timestamp string) string {
	entries, _ := BuildManagedEntries(ipMode, ipv4, ipv6, domains)
	if len(entries) == 0 {
		return ""
	}
	cleanDomains := dedupeValidDomains(domains)
	if strings.TrimSpace(timestamp) == "" {
		timestamp = time.Now().Format("2006-01-02 15:04:05")
	}
	var b strings.Builder
	b.WriteString(hostsMarkerStart)
	b.WriteByte('\n')
	b.WriteString(fmt.Sprintf("# Updated: %s | Mode: %s | Domains: %d\n", timestamp, NormalizeIPMode(ipMode), len(cleanDomains)))
	for _, e := range entries {
		b.WriteString(e.IP)
		b.WriteByte(' ')
		b.WriteString(e.Domain)
		b.WriteByte('\n')
	}
	b.WriteString(hostsMarkerEnd)
	return b.String()
}

func dedupeValidDomains(domains []string) []string {
	seen := make(map[string]bool, len(domains))
	out := make([]string, 0, len(domains))
	for _, raw := range domains {
		h, ok, _ := ExtractCanonicalHost(raw)
		if ok && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

// ParseManagedBlock extracts the existing managed block text and parsed IP->domain entries from hosts content.
func ParseManagedBlock(content string) (found bool, blockText string, entries []HostsEntry, byDomainV4 map[string]string, byDomainV6 map[string]string) {
	byDomainV4 = make(map[string]string)
	byDomainV6 = make(map[string]string)
	entries = []HostsEntry{}

	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")

	startIdx := -1
	endIdx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if startIdx == -1 && trimmed == hostsMarkerStart {
			startIdx = i
			continue
		}
		if startIdx != -1 && trimmed == hostsMarkerEnd {
			endIdx = i
			break
		}
	}
	if startIdx == -1 || endIdx == -1 || endIdx <= startIdx {
		return false, "", entries, byDomainV4, byDomainV6
	}

	blockLines := lines[startIdx : endIdx+1]
	blockText = strings.Join(blockLines, "\n")

	for _, rawLine := range lines[startIdx+1 : endIdx] {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		addr, err := netip.ParseAddr(fields[0])
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		family := "ipv4"
		if addr.Is6() {
			family = "ipv6"
		}
		ipStr := addr.String()
		for _, tok := range fields[1:] {
			h, ok, _ := ExtractCanonicalHost(tok)
			if !ok {
				continue
			}
			entries = append(entries, HostsEntry{IP: ipStr, Family: family, Domain: h})
			if family == "ipv4" {
				byDomainV4[h] = ipStr
			} else {
				byDomainV6[h] = ipStr
			}
		}
	}
	return true, blockText, entries, byDomainV4, byDomainV6
}

// CheckHostsWritable probes whether hostsPath can be opened for writing without modifying its content.
func CheckHostsWritable(hostsPath string) (bool, string) {
	info, err := os.Stat(hostsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			dir := filepath.Dir(hostsPath)
			f, cerr := os.CreateTemp(dir, ".mp-cfst-probe-*")
			if cerr != nil {
				return false, formatHostsPermError(hostsPath, cerr)
			}
			name := f.Name()
			_ = f.Close()
			_ = os.Remove(name)
			return true, ""
		}
		return false, formatHostsPermError(hostsPath, err)
	}
	if info.IsDir() {
		return false, fmt.Sprintf("路径 %s 是目录而非文件", hostsPath)
	}
	f, err := os.OpenFile(hostsPath, os.O_RDWR, 0)
	if err != nil {
		return false, formatHostsPermError(hostsPath, err)
	}
	_ = f.Close()
	return true, ""
}

func formatHostsPermError(hostsPath string, err error) string {
	return fmt.Sprintf("无法写入 %s (%s)。若在 Docker 容器中运行，请确认容器内 /etc/hosts 具备写权限（或非 :ro 只读挂载），也可使用「复制 Hosts / Docker extra_hosts」方案。", hostsPath, err.Error())
}

// isRunningInContainer detects whether the plugin process is running inside Docker/Podman/Kubernetes.
func isRunningInContainer() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	if raw, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		low := strings.ToLower(string(raw))
		for _, tok := range []string{"docker", "containerd", "kubepods", "podman", "lxc"} {
			if strings.Contains(low, tok) {
				return true
			}
		}
	}
	return false
}

// parseDockerHostsMountInfo parses Linux /proc/self/mountinfo to determine whether targetPath
// is Docker's auto-generated per-container hosts file or an externally bind-mounted hosts file.
func parseDockerHostsMountInfo(mountInfoText, targetPath string) (found bool, externalMounted bool) {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return false, false
	}
	want := filepath.ToSlash(filepath.Clean(trimmed))
	for _, line := range strings.Split(strings.ReplaceAll(mountInfoText, "\r\n", "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mountPoint := strings.ReplaceAll(fields[4], `\040`, " ")
		if filepath.ToSlash(filepath.Clean(mountPoint)) != want {
			continue
		}
		found = true
		rootPath := strings.ToLower(strings.ReplaceAll(fields[3], `\040`, " "))
		isInternalContainerHosts := strings.Contains(rootPath, "/containers/") ||
			strings.Contains(rootPath, "/sandboxes/") ||
			strings.Contains(rootPath, "/kubelet/pods/") ||
			strings.Contains(rootPath, "/var/lib/docker/") ||
			strings.Contains(rootPath, "/var/lib/containerd/") ||
			strings.Contains(rootPath, "/var/lib/containers/") ||
			strings.Contains(rootPath, "/docker/containers/")
		externalMounted = !isInternalContainerHosts
	}
	return found, externalMounted
}

// DetectDockerHostsEnv detects container runtime and whether hostsPath is an external host bind mount.
func DetectDockerHostsEnv(hostsPath string) (inDocker bool, externalMounted bool, scopeNote string) {
	inDocker = isRunningInContainer()
	if !inDocker {
		return false, false, ""
	}
	resolved := ResolveHostsPath(hostsPath)
	if raw, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		if found, ext := parseDockerHostsMountInfo(string(raw), resolved); found {
			externalMounted = ext
		}
	}
	if externalMounted {
		return true, true, "已检测到外部挂载的 hosts 文件，写入后将同步对容器及挂载宿主机生效。"
	}
	if resolved != "/etc/hosts" {
		return true, false, fmt.Sprintf("当前运行于 Docker 容器内，自定义 Hosts 目标路径为 %s（非系统 /etc/hosts）；请确保该路径已挂载或被外部 DNS/宿主机读取。", resolved)
	}
	return true, false, "当前运行于 Docker 容器内且未挂载外部宿主机 hosts：优选 IP 优先写入容器内部 /etc/hosts 立即对 MoviePilot 生效（容器重启后插件启动将自动回写）；如需同步至宿主机或其他容器，请挂载宿主机 hosts 或使用 Docker extra_hosts。"
}

// InspectHosts inspects hostsPath, computes sync drift vs target domains & active IPs, and generates copy previews.
func InspectHosts(hostsPath, dataDir, ipMode, ipv4, ipv6 string, targetDomains []string, lastAppliedAt string) (HostsStatus, map[string]string, map[string]string) {
	resolvedPath := ResolveHostsPath(hostsPath)
	writable, writeErr := CheckHostsWritable(resolvedPath)
	inDocker, externalMounted, scopeNote := DetectDockerHostsEnv(resolvedPath)

	rawBytes, readErr := os.ReadFile(resolvedPath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) && writeErr == "" {
		writeErr = fmt.Sprintf("读取 %s 失败: %s", resolvedPath, readErr.Error())
	}

	found, currentBlock, currentEntries, byV4, byV6 := ParseManagedBlock(string(rawBytes))

	cleanTargets := dedupeValidDomains(targetDomains)
	expectedEntries, dockerExtra := BuildManagedEntries(ipMode, ipv4, ipv6, cleanTargets)
	previewBlock := BuildManagedBlock(ipMode, ipv4, ipv6, cleanTargets, lastAppliedAt)

	mappedSet := make(map[string]bool)
	for _, e := range currentEntries {
		mappedSet[e.Domain] = true
	}

	inSync := computeHostsInSync(found, currentEntries, expectedEntries)

	hasBackup := false
	if dataDir != "" {
		if _, err := os.Stat(filepath.Join(dataDir, prevBackupName)); err == nil {
			hasBackup = true
		} else if _, err := os.Stat(filepath.Join(dataDir, origBackupName)); err == nil {
			hasBackup = true
		}
	}

	status := HostsStatus{
		Path:                 resolvedPath,
		Writable:             writable,
		Error:                writeErr,
		InDocker:             inDocker,
		ExternalHostsMounted: externalMounted,
		ScopeNote:            scopeNote,
		ManagedActive:        found && len(currentEntries) > 0,
		InSync:               inSync,
		MappedDomainCount:    len(mappedSet),
		TargetDomainCount:    len(cleanTargets),
		ManagedBlockPreview:  previewBlock,
		CurrentManagedBlock:  currentBlock,
		DockerExtraHosts:     dockerExtra,
		Entries:              currentEntries,
		LastAppliedAt:        lastAppliedAt,
		HasBackup:            hasBackup,
	}
	return status, byV4, byV6
}

func computeHostsInSync(managedFound bool, currentEntries, expectedEntries []HostsEntry) bool {
	if len(expectedEntries) == 0 {
		return !managedFound || len(currentEntries) == 0
	}
	if !managedFound || len(currentEntries) != len(expectedEntries) {
		return false
	}
	curKeys := make([]string, len(currentEntries))
	for i, e := range currentEntries {
		curKeys[i] = e.Family + "|" + e.Domain + "|" + e.IP
	}
	expKeys := make([]string, len(expectedEntries))
	for i, e := range expectedEntries {
		expKeys[i] = e.Family + "|" + e.Domain + "|" + e.IP
	}
	sort.Strings(curKeys)
	sort.Strings(expKeys)
	for i := range curKeys {
		if curKeys[i] != expKeys[i] {
			return false
		}
	}
	return true
}

// ComputeSiteHostsStatus classifies a single site's hosts sync state ("synced" | "stale" | "unmapped" | "invalid").
func ComputeSiteHostsStatus(host string, hostValid, selected bool, ipMode, activeV4, activeV6 string, appliedV4, appliedV6 string) string {
	if !hostValid || host == "" {
		return "invalid"
	}
	if !selected {
		return "unmapped"
	}
	expV4, expV6 := EffectiveApplyIPs(ipMode, activeV4, activeV6)
	if expV4 == "" && expV6 == "" {
		return "unmapped"
	}
	v4Match := expV4 == appliedV4
	v6Match := expV6 == appliedV6
	if v4Match && v6Match {
		return "synced"
	}
	return "stale"
}

// ApplyManagedHosts updates the isolated managed block inside hostsPath with backup and Docker-safe write fallback.
func ApplyManagedHosts(hostsPath, dataDir, ipMode, ipv4, ipv6 string, domains []string) (string, error) {
	resolvedPath := ResolveHostsPath(hostsPath)
	useV4, useV6 := EffectiveApplyIPs(ipMode, ipv4, ipv6)
	if useV4 == "" && useV6 == "" {
		return "", fmt.Errorf("缺少有效的优选 IP 地址，请先执行测速或指定有效 IP")
	}
	cleanDomains := dedupeValidDomains(domains)
	if len(cleanDomains) == 0 {
		return "", fmt.Errorf("未选择任何有效加速站点或自定义域名")
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	expectedEntries, _ := BuildManagedEntries(ipMode, useV4, useV6, cleanDomains)
	block := BuildManagedBlock(ipMode, useV4, useV6, cleanDomains, nowStr)

	hostsFileMu.Lock()
	defer hostsFileMu.Unlock()

	rawBytes, err := os.ReadFile(resolvedPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("读取 %s 失败: %w", resolvedPath, err)
	}
	if err == nil && dataDir != "" {
		saveHostsBackups(dataDir, rawBytes)
	}

	nextContent := spliceManagedBlock(string(rawBytes), block)
	if werr := writeHostsFileResilient(resolvedPath, []byte(nextContent)); werr != nil {
		return "", fmt.Errorf("%s", formatHostsPermError(resolvedPath, werr))
	}
	// Readback verification ensures the exact managed entries actually persisted inside Docker /etc/hosts.
	verifyBytes, verr := os.ReadFile(resolvedPath)
	if verr != nil {
		return "", fmt.Errorf("写入 %s 后回读校验失败: %w", resolvedPath, verr)
	}
	if ok, _, entries, _, _ := ParseManagedBlock(string(verifyBytes)); !computeHostsInSync(ok, entries, expectedEntries) {
		return "", fmt.Errorf("写入 %s 后回读校验失败：未检测到一致的托管区块，请检查容器挂载策略", resolvedPath)
	}
	return nowStr, nil
}

// ClearManagedHosts removes only the plugin's START..END managed block while preserving all other hosts entries.
func ClearManagedHosts(hostsPath, dataDir string) error {
	resolvedPath := ResolveHostsPath(hostsPath)

	hostsFileMu.Lock()
	defer hostsFileMu.Unlock()

	rawBytes, err := os.ReadFile(resolvedPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("读取 %s 失败: %w", resolvedPath, err)
	}
	found, _, _, _, _ := ParseManagedBlock(string(rawBytes))
	if !found {
		return nil
	}
	if dataDir != "" {
		saveHostsBackups(dataDir, rawBytes)
	}
	nextContent := spliceManagedBlock(string(rawBytes), "")
	if werr := writeHostsFileResilient(resolvedPath, []byte(nextContent)); werr != nil {
		return fmt.Errorf("%s", formatHostsPermError(resolvedPath, werr))
	}
	return nil
}

// RestoreHostsBackup restores the previous (or original) hosts backup from dataDir.
func RestoreHostsBackup(hostsPath, dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("插件数据目录不可用，无法定位备份文件")
	}
	resolvedPath := ResolveHostsPath(hostsPath)

	hostsFileMu.Lock()
	defer hostsFileMu.Unlock()

	var backupFile string
	for _, candidate := range []string{prevBackupName, origBackupName} {
		p := filepath.Join(dataDir, candidate)
		if _, err := os.Stat(p); err == nil {
			backupFile = p
			break
		}
	}
	if backupFile == "" {
		return "", fmt.Errorf("未找到可用的 Hosts 备份文件")
	}
	backupBytes, err := os.ReadFile(backupFile)
	if err != nil {
		return "", fmt.Errorf("读取备份文件失败: %w", err)
	}
	if werr := writeHostsFileResilient(resolvedPath, backupBytes); werr != nil {
		return "", fmt.Errorf("%s", formatHostsPermError(resolvedPath, werr))
	}
	return filepath.Base(backupFile), nil
}

func saveHostsBackups(dataDir string, raw []byte) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return
	}
	origPath := filepath.Join(dataDir, origBackupName)
	if _, err := os.Stat(origPath); errors.Is(err, os.ErrNotExist) {
		_ = os.WriteFile(origPath, raw, 0o600)
	}
	prevPath := filepath.Join(dataDir, prevBackupName)
	_ = os.WriteFile(prevPath, raw, 0o600)
}

func spliceManagedBlock(existing string, newBlock string) string {
	eol := "\n"
	if strings.Contains(existing, "\r\n") {
		eol = "\r\n"
	}

	norm := strings.ReplaceAll(existing, "\r\n", "\n")
	lines := strings.Split(norm, "\n")

	// Strip existing managed block (if present) and any duplicate blocks defensively.
	cleaned := make([]string, 0, len(lines))
	inBlock := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inBlock && trimmed == hostsMarkerStart {
			inBlock = true
			continue
		}
		if inBlock {
			if trimmed == hostsMarkerEnd {
				inBlock = false
			}
			continue
		}
		cleaned = append(cleaned, line)
	}

	// Trim trailing empty lines so appending/removing stays neat.
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}

	var outLines []string
	outLines = append(outLines, cleaned...)
	if strings.TrimSpace(newBlock) != "" {
		if len(outLines) > 0 {
			outLines = append(outLines, "")
		}
		outLines = append(outLines, strings.Split(strings.ReplaceAll(newBlock, "\r\n", "\n"), "\n")...)
	}

	if len(outLines) == 0 {
		return ""
	}
	return strings.Join(outLines, eol) + eol
}

// writeHostsFileResilient guarantees reliable writes for both normal files and Docker bind-mounted /etc/hosts:
// tries atomic temp-file + rename when not a Docker /etc/hosts bind mount, and falls back to in-place
// O_WRONLY + Truncate(0) + Seek(0,0) + Write + Sync (which works even when /etc is RO or rename returns EBUSY/EXDEV).
func writeHostsFileResilient(targetPath string, data []byte) error {
	mode := os.FileMode(0o644)
	exists := false
	if info, err := os.Stat(targetPath); err == nil {
		mode = info.Mode().Perm()
		exists = true
	}

	// Inside Docker, /etc/hosts is a single-file bind mount where os.Rename always fails with EBUSY.
	// Jump straight to in-place write for existing Docker /etc/hosts to avoid leaving stray temp probes in /etc.
	skipAtomicRename := exists && isRunningInContainer() && filepath.Clean(targetPath) == "/etc/hosts"
	if !skipAtomicRename {
		dir := filepath.Dir(targetPath)
		tmp, tmpErr := os.CreateTemp(dir, ".mp-cfst-hosts-*")
		if tmpErr == nil {
			tmpName := tmp.Name()
			_, wErr := tmp.Write(data)
			sErr := tmp.Sync()
			cErr := tmp.Close()
			if wErr == nil && sErr == nil && cErr == nil {
				_ = os.Chmod(tmpName, mode)
				if rErr := os.Rename(tmpName, targetPath); rErr == nil {
					return nil
				}
			}
			_ = os.Remove(tmpName)
		}
	}

	// In-place write: prefer opening existing file with O_WRONLY (no O_CREATE) for read-only parent dirs / Docker mounts.
	var (
		f   *os.File
		err error
	)
	if exists {
		f, err = os.OpenFile(targetPath, os.O_WRONLY, mode)
	}
	if !exists || err != nil {
		f, err = os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
	} else {
		if err := f.Truncate(0); err != nil {
			_ = f.Close()
			return err
		}
		if _, err := f.Seek(0, 0); err != nil {
			_ = f.Close()
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
