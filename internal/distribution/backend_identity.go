package distribution

import (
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
	ws, _ := m["ws-opts"].(map[string]any)
	wsPath, _ := ws["path"].(string)
	grpc, _ := m["grpc-opts"].(map[string]any)
	service, _ := grpc["grpc-service-name"].(string)
	xhttp, _ := m["xhttp-opts"].(map[string]any)
	xPath, _ := xhttp["path"].(string)
	xHost, _ := xhttp["host"].(string)
	path, _ := m["path"].(string)

	// Labels and separators keep adjacent transport fields from aliasing.
	return strings.Join([]string{
		"network:" + network,
		"ws:" + wsPath,
		"wshost:" + strings.ToLower(backendHost(ws["headers"])),
		"grpc:" + service,
		"xhttp:" + xPath,
		"xhost:" + strings.ToLower(xHost),
		"path:" + path,
	}, "\x00")
}

// backendHost accepts both header map shapes without depending on whether the
// parser has normalized the source's header values.
func backendHost(headers any) string {
	switch h := headers.(type) {
	case map[string]any:
		for _, key := range []string{"Host", "host"} {
			if value, _ := h[key].(string); value != "" {
				return value
			}
		}
		for key, value := range h {
			if strings.EqualFold(key, "host") {
				if value, _ := value.(string); value != "" {
					return value
				}
			}
		}
	case map[string]string:
		for _, key := range []string{"Host", "host"} {
			if value := h[key]; value != "" {
				return value
			}
		}
		for key, value := range h {
			if strings.EqualFold(key, "host") && value != "" {
				return value
			}
		}
	}
	return ""
}
