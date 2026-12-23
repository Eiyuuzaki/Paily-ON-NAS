package links

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// emitSOCKS generates a socks5:// link.
func emitSOCKS(clash map[string]any, name string) (string, bool) {
	// socks5:// cannot express TLS or Reality; emitting one would silently
	// downgrade the node's transport security. A non-TCP network field is
	// likewise inexpressible (socks5 has no transport layer).
	if lBool(clash, "tls") || len(lMap(clash, "reality-opts")) > 0 {
		return "", false
	}
	if network := lStr(clash, "network"); network != "" && network != "tcp" {
		return "", false
	}
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	if server == "" || port == 0 {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	userpart := ""
	if user := lStr(clash, "username"); user != "" {
		pass := lStr(clash, "password")
		if pass != "" {
			userpart = url.UserPassword(user, pass).String() + "@"
		} else {
			userpart = url.User(user).String() + "@"
		}
	} else if pass := lStr(clash, "password"); pass != "" {
		userpart = url.UserPassword("", pass).String() + "@"
	}

	link := fmt.Sprintf("socks5://%s%s#%s",
		userpart,
		authority,
		fragment(name),
	)
	return link, true
}

// emitHTTP generates an http:// or https:// link.
func emitHTTP(clash map[string]any, name string) (string, bool) {
	// An https:// link cannot express Reality, skip-cert-verify, or an
	// SNI different from the dial host. Emitting one anyway would ship
	// a node that silently connects with weaker (or wrong) security
	// than its source configuration (B08-S1).
	if len(lMap(clash, "reality-opts")) > 0 {
		return "", false
	}
	if network := lStr(clash, "network"); network != "" && network != "tcp" {
		return "", false
	}
	if ech, ok := node.ExplicitECH(clash); ok && (ech.Enabled || len(ech.Config) > 0) {
		return "", false
	}
	if len(lStringSlice(clash, "alpn")) > 0 ||
		lStr(clash, "client-fingerprint") != "" {
		return "", false
	}
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	if server == "" || port == 0 {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	scheme := "http"
	if lBool(clash, "tls") {
		if lBool(clash, "skip-cert-verify") {
			return "", false
		}
		if sni := lSNI(clash, "sni"); sni != "" && (net.ParseIP(server) != nil || !strings.EqualFold(sni, server)) {
			return "", false
		}
		scheme = "https"
	}

	userpart := ""
	if user := lStr(clash, "username"); user != "" {
		pass := lStr(clash, "password")
		if pass != "" {
			userpart = url.UserPassword(user, pass).String() + "@"
		} else {
			userpart = url.User(user).String() + "@"
		}
	} else if pass := lStr(clash, "password"); pass != "" {
		userpart = url.UserPassword("", pass).String() + "@"
	}

	link := fmt.Sprintf("%s://%s%s#%s",
		scheme,
		userpart,
		authority,
		fragment(name),
	)
	return link, true
}
