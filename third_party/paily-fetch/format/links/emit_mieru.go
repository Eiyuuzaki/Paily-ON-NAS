package links

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// emitMieru generates a mierus:// link for a mieru proxy node.
// Format: mierus://username:password@host?profile=<name>&port=<n>&protocol=<TCP|UDP>[&multiplexing=...]
//
// Notes:
// - One mierus:// URL describes a single server.
// - If the clash map has "port-range" it is used as the port value; otherwise "port" is used.
// - The profile name is taken from the clash "name" field (which is the profileName set during parsing).
func emitMieru(clash map[string]any, name string) (string, bool) {
	server, ok := validateServer(lStr(clash, "server"))
	username := lStr(clash, "username")
	password := lStr(clash, "password")
	if !ok || username == "" || password == "" {
		return "", false
	}

	q := url.Values{}

	// Profile name: the clash "name" field carries the profile name during parsing.
	// Use the resolved output name as profile.
	q.Set("profile", name)

	// Port or port-range
	portRange := lStr(clash, "port-range")
	if portRange != "" {
		normalized := make([]string, 0, len(strings.Split(portRange, ",")))
		for _, raw := range strings.Split(portRange, ",") {
			part := strings.TrimSpace(raw)
			bounds := strings.Split(part, "-")
			if len(bounds) < 1 || len(bounds) > 2 {
				return "", false
			}
			low, err := strconv.Atoi(bounds[0])
			if err != nil || low < 1 || low > 65535 {
				return "", false
			}
			if len(bounds) == 2 {
				high, err := strconv.Atoi(bounds[1])
				if err != nil || high < 1 || high > 65535 || low > high {
					return "", false
				}
				normalized = append(normalized, strconv.Itoa(low)+"-"+strconv.Itoa(high))
			} else {
				normalized = append(normalized, strconv.Itoa(low))
			}
		}
		q.Set("port", strings.Join(normalized, ","))
	} else if port := lInt(clash, "port"); port > 0 {
		q.Set("port", fmt.Sprintf("%d", port))
	} else {
		return "", false
	}

	// Protocol (transport)
	transport := strings.ToUpper(strings.TrimSpace(lStr(clash, "transport")))
	if transport == "" {
		transport = "TCP"
	} else if transport != "TCP" && transport != "UDP" {
		return "", false
	}
	q.Set("protocol", transport)

	// Optional params
	if mux := lStr(clash, "multiplexing"); mux != "" {
		q.Set("multiplexing", mux)
	}
	if hm := lStr(clash, "handshake-mode"); hm != "" {
		q.Set("handshake-mode", hm)
	}
	if tp := lStr(clash, "traffic-pattern"); tp != "" {
		q.Set("traffic-pattern", tp)
	}

	// The authority needs brackets; the query carries the port separately.
	host := server
	if strings.ContainsRune(host, ':') {
		host = "[" + host + "]"
	}

	link := fmt.Sprintf("mierus://%s@%s?%s",
		url.UserPassword(username, password).String(),
		host,
		q.Encode(),
	)
	return link, true
}
