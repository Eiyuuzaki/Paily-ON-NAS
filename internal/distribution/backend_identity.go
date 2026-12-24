package distribution

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

// entryBackendIdentity keeps transport routes separate on a shared dial host.
// Credentials are deliberately absent: another login is not another backend.
func entryBackendIdentity(e *cache.NodeCacheEntry) string {
	if e == nil || e.ProxyNode == nil {
		return ""
	}
	m := e.ProxyNode.ClashMap()
	network, _ := m["network"].(string)
	servername, _ := m["servername"].(string)
	sni, _ := m["sni"].(string)
	ws, _ := m["ws-opts"].(map[string]any)
	wsPath, _ := ws["path"].(string)
	upgrade, _ := ws["v2ray-http-upgrade"].(bool)
	grpc, _ := m["grpc-opts"].(map[string]any)
	service, _ := grpc["grpc-service-name"].(string)
	xhttp, _ := m["xhttp-opts"].(map[string]any)
	xPath, _ := xhttp["path"].(string)
	xHost, _ := xhttp["host"].(string)
	path, _ := m["path"].(string)

	// F1-3: h2 and HTTP routes also distinguish backends on a shared host.
	h2, _ := m["h2-opts"].(map[string]any)
	h2Path, _ := h2["path"].(string)
	http, _ := m["http-opts"].(map[string]any)
	httpMethod, _ := http["method"].(string)

	// Labels and separators keep adjacent transport fields from aliasing.
	// Both SNI spellings are backend identity: protocols read different
	// fields (vless servername, trojan/hysteria sni), so entries sharing
	// one field but differing in the other are different backends and
	// must not merge even when a caller forgets to add SNI itself.
	return strings.Join([]string{
		"network:" + network,
		"servername:" + strings.ToLower(strings.TrimSpace(servername)),
		"sni:" + strings.ToLower(strings.TrimSpace(sni)),
		"ws:" + wsPath,
		"wsupgrade:" + strconv.FormatBool(upgrade),
		"wshost:" + strings.ToLower(backendHost(ws["headers"])),
		"grpc:" + service,
		"xhttp:" + xPath,
		"xhost:" + strings.ToLower(xHost),
		"path:" + path,
		"h2path:" + h2Path,
		"h2host:" + backendHostList(h2["host"]),
		"httpmethod:" + strings.ToUpper(httpMethod),
		"httppath:" + backendListIdentity(backendStringList(http["path"])),
		"httphost:" + backendHTTPHost(http["headers"]),
	}, "\x00")
}

// backendHost accepts both header map shapes without depending on whether the
// parser has normalized the source's header values.
func backendHost(headers any) string {
	values := make([]string, 0)
	switch h := headers.(type) {
	case map[string]any:
		for key, value := range h {
			if strings.EqualFold(key, "host") {
				values = append(values, backendStringList(value)...)
			}
		}
	case map[string]string:
		for key, value := range h {
			if strings.EqualFold(key, "host") && value != "" {
				values = append(values, value)
			}
		}
	}
	values = normalizedBackendHosts(values)
	if len(values) == 0 {
		return ""
	}
	if len(values) == 1 {
		return values[0]
	}
	return backendListIdentity(values)
}

// backendStringList accepts the string-or-list shapes clash configs use
// for host/path fields without depending on parser normalization.
func backendStringList(v any) []string {
	switch list := v.(type) {
	case string:
		if strings.TrimSpace(list) == "" {
			return nil
		}
		return []string{list}
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// backendListIdentity encodes list boundaries unambiguously; a comma join
// would alias ["/a,/b"] with ["/a", "/b"].
func backendListIdentity(values []string) string {
	if values == nil {
		values = []string{}
	}
	encoded, _ := json.Marshal(values)
	return string(encoded)
}

func backendHostList(v any) string {
	// F1-3: normalization must not sort or rewrite a config-owned slice.
	hosts := append([]string(nil), backendStringList(v)...)
	return backendListIdentity(normalizedBackendHosts(hosts))
}

func normalizedBackendHosts(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, host := range hosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if host != "" {
			out = append(out, host)
		}
	}
	sort.Strings(out)
	if len(out) < 2 {
		return out
	}
	deduped := out[:1]
	for _, host := range out[1:] {
		if host != deduped[len(deduped)-1] {
			deduped = append(deduped, host)
		}
	}
	return deduped
}

// backendHTTPHost extracts the Host header values from http-opts headers,
// tolerating both map shapes and string-or-list values.
func backendHTTPHost(headers any) string {
	values := make([]string, 0)
	switch h := headers.(type) {
	case map[string]any:
		for key, value := range h {
			if strings.EqualFold(key, "host") {
				values = append(values, backendStringList(value)...)
			}
		}
	case map[string]string:
		for key, value := range h {
			if strings.EqualFold(key, "host") {
				values = append(values, value)
			}
		}
	case map[string][]string:
		for key, value := range h {
			if strings.EqualFold(key, "host") {
				values = append(values, value...)
			}
		}
	}
	return backendListIdentity(normalizedBackendHosts(values))
}
