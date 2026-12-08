package web

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// validateOutboundURL rejects loopback, unspecified, and link-local / cloud
// metadata targets while permitting LAN private addresses (10/8, 172.16/12,
// 192.168/16) so self-hosted services like local Ollama or LAN webhooks work.
func validateOutboundURL(ctx context.Context, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("无效的地址: %w", err)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil
	}
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		lower == "metadata.google.internal" || lower == "metadata.internal" {
		return fmt.Errorf("出于安全限制，不允许访问本机回环或元数据地址 (%s)", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedOutboundIP(ip) {
			return fmt.Errorf("出于安全限制，不允许访问本机回环或元数据地址 (%s)", host)
		}
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err != nil {
		// Let the downstream HTTP client report DNS/network errors normally.
		return nil
	}
	for _, addr := range addrs {
		if isBlockedOutboundIP(addr.IP) {
			return fmt.Errorf("出于安全限制，目标域名解析到了禁止访问的回环或元数据地址 (%s)", addr.IP.String())
		}
	}
	return nil
}

var allowLoopbackForTest bool

func isBlockedOutboundIP(ip net.IP) bool {
	if allowLoopbackForTest && ip.IsLoopback() {
		return false
	}
	return ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast()
}
