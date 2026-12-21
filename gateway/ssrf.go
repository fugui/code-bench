package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"code-bench/models"
)

var (
	moduleKeyRegex = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

	// LookupIPFunc 可在单元测试中替换，用于确定性模拟 DNS 解析结果。
	LookupIPFunc = net.LookupIP

	// ReservedModuleKeys 门户保留路径黑名单（ADR-04 4.3.3）
	ReservedModuleKeys = map[string]struct{}{
		"api":          {},
		"admin":        {},
		"docs":         {},
		"feedback":     {},
		"uploads":      {},
		"oauth2":       {},
		"assets":       {},
		"modelgate":    {},
		"login":        {},
		"logout":       {},
		"health":       {},
		"version":      {},
		"static":       {},
		"public":       {},
		"favicon.svg":  {},
		"version.json": {},
	}

	// 无条件拦截的危险 IP 网段：云元数据/链路本地、未指定网段
	unconditionalBlockedPrefixes = mustParsePrefixes(
		"169.254.0.0/16",
		"fe80::/10",
		"0.0.0.0/8",
		"::/128",
	)
)

func mustParsePrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

// ValidateModuleKey 校验模块路由 key 格式及保留路径黑名单。
func ValidateModuleKey(key string) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return errors.New("模块 key 不能为空")
	}
	if !moduleKeyRegex.MatchString(clean) {
		return errors.New("模块 key 须以小写字母开头，仅含小写字母、数字、下划线或短横线，长度 2~32")
	}
	if _, reserved := ReservedModuleKeys[clean]; reserved {
		return fmt.Errorf("模块 key %q 为门户保留路径，禁止使用", clean)
	}
	return nil
}

// ValidateUpstreamURL 执行严格的 SSRF 安全校验，返回规范化的上游基准 URL。
func ValidateUpstreamURL(rawURL string, cfg models.GatewaySecurityConfig, isAdmin bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("上游 URL 不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("上游 URL 格式不合法: %w", err)
	}
	if u.User != nil {
		return nil, errors.New("上游 URL 禁止携带账号密码 (userinfo)")
	}

	scheme := strings.ToLower(u.Scheme)
	allowedScheme := false
	for _, s := range cfg.EffectiveAllowedSchemes() {
		if strings.ToLower(strings.TrimSpace(s)) == scheme {
			allowedScheme = true
			break
		}
	}
	if !allowedScheme {
		return nil, fmt.Errorf("不允许的上游协议 %q，仅支持 http/https", u.Scheme)
	}

	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, errors.New("上游 URL 缺少主机名")
	}
	hostLower := strings.ToLower(host)

	// 端口校验
	port := defaultPortForScheme(scheme)
	if portStr := u.Port(); portStr != "" {
		p, parseErr := strconv.Atoi(portStr)
		if parseErr != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("非法的上游端口 %q", portStr)
		}
		port = p
	}
	for _, blocked := range cfg.EffectiveBlockedPorts() {
		if port == blocked {
			return nil, fmt.Errorf("安全策略禁止访问目标端口 %d", port)
		}
	}

	// 可选 Host 白名单
	if len(cfg.AllowedHosts) > 0 && !matchesAllowedHost(hostLower, cfg.AllowedHosts) {
		return nil, fmt.Errorf("主机 %q 不在 gateway_security.allowed_hosts 白名单内", host)
	}

	// 非管理员禁止 localhost 域名
	denyLoopback := !isAdmin && cfg.ShouldDenyLoopbackForNonAdmin()
	if denyLoopback && (hostLower == "localhost" || strings.HasSuffix(hostLower, ".localhost")) {
		return nil, errors.New("安全策略禁止非管理员将回环地址作为服务端代理上游")
	}

	// 解析并校验目标 IP（涵盖字面 IP 与 DNS 解析结果，防御 DNS 重绑定与 IPv4-mapped IPv6 绕过）
	allowedCIDRs, err := parseAllowedCIDRs(cfg.AllowedCIDRs)
	if err != nil {
		return nil, fmt.Errorf("gateway_security.allowed_cidrs 配置非法: %w", err)
	}

	var addrs []netip.Addr
	if literal, parseErr := netip.ParseAddr(host); parseErr == nil {
		addrs = []netip.Addr{literal.Unmap()}
	} else {
		resolved, lookupErr := LookupIPFunc(host)
		if lookupErr != nil || len(resolved) == 0 {
			return nil, fmt.Errorf("无法解析上游主机 %q 的 IP 地址", host)
		}
		for _, ip := range resolved {
			if addr, ok := netip.AddrFromSlice(ip); ok {
				addrs = append(addrs, addr.Unmap())
			}
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("上游主机 %q 无有效 IP 地址", host)
		}
	}

	for _, addr := range addrs {
		if err := validateIPAddr(addr, denyLoopback, allowedCIDRs); err != nil {
			return nil, fmt.Errorf("上游地址 %s (%s) 被安全策略拦截: %w", host, addr.String(), err)
		}
	}

	return u, nil
}

func defaultPortForScheme(scheme string) int {
	if scheme == "https" {
		return 443
	}
	return 80
}

func matchesAllowedHost(hostLower string, allowedHosts []string) bool {
	for _, raw := range allowedHosts {
		pattern := strings.ToLower(strings.TrimSpace(raw))
		if pattern == "" {
			continue
		}
		if strings.HasPrefix(pattern, "*.") {
			suffix := pattern[1:] // ".corp.internal"
			if strings.HasSuffix(hostLower, suffix) && len(hostLower) > len(suffix) {
				return true
			}
		} else if hostLower == pattern {
			return true
		}
	}
	return false
}

func parseAllowedCIDRs(cidrs []string) ([]netip.Prefix, error) {
	if len(cidrs) == 0 {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, raw := range cidrs {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		p, err := netip.ParsePrefix(clean)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q: %w", clean, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func validateIPAddr(addr netip.Addr, denyLoopback bool, allowedCIDRs []netip.Prefix) error {
	addr = addr.Unmap()
	for _, prefix := range unconditionalBlockedPrefixes {
		if prefix.Contains(addr) {
			return fmt.Errorf("禁止访问保留/云元数据网段 %s", prefix.String())
		}
	}
	if addr.IsMulticast() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return errors.New("禁止访问链路本地、未指定或组播地址")
	}
	if denyLoopback && addr.IsLoopback() {
		return errors.New("禁止非管理员访问回环地址 (127.0.0.0/8, ::1)")
	}
	if len(allowedCIDRs) > 0 {
		matched := false
		for _, prefix := range allowedCIDRs {
			if prefix.Contains(addr) {
				matched = true
				break
			}
		}
		if !matched {
			return errors.New("目标 IP 不在 gateway_security.allowed_cidrs 允许网段内")
		}
	}
	return nil
}

// NewSafeHTTPClient 创建用于健康探测的安全 HTTP 客户端：
// 短超时、禁用不安全重定向（每跳重跑 SSRF 校验）、拨号前二次校验解析 IP。
func NewSafeHTTPClient(cfg models.GatewaySecurityConfig, isAdmin bool, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	denyLoopback := !isAdmin && cfg.ShouldDenyLoopbackForNonAdmin()
	allowedCIDRs, _ := parseAllowedCIDRs(cfg.AllowedCIDRs)

	dialer := &net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, portStr, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			port, err := strconv.Atoi(portStr)
			if err != nil {
				return nil, err
			}
			for _, blocked := range cfg.EffectiveBlockedPorts() {
				if port == blocked {
					return nil, fmt.Errorf("安全策略禁止连接端口 %d", port)
				}
			}
			var addrs []netip.Addr
			if literal, parseErr := netip.ParseAddr(host); parseErr == nil {
				addrs = []netip.Addr{literal.Unmap()}
			} else {
				resolved, lookupErr := LookupIPFunc(host)
				if lookupErr != nil || len(resolved) == 0 {
					return nil, fmt.Errorf("无法解析主机 %q", host)
				}
				for _, ip := range resolved {
					if a, ok := netip.AddrFromSlice(ip); ok {
						addrs = append(addrs, a.Unmap())
					}
				}
			}
			var safeAddr netip.Addr
			found := false
			for _, addr := range addrs {
				if err := validateIPAddr(addr, denyLoopback, allowedCIDRs); err != nil {
					return nil, err
				}
				if !found {
					safeAddr = addr
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("主机 %q 无合法可连接 IP", host)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(safeAddr.String(), portStr))
		},
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("重定向次数超过安全上限")
			}
			if _, err := ValidateUpstreamURL(req.URL.String(), cfg, isAdmin); err != nil {
				return fmt.Errorf("重定向目标被安全策略拦截: %w", err)
			}
			return nil
		},
	}
}
