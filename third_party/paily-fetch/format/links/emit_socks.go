package links

import (
	"fmt"
	"net/url"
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
	}

	link := fmt.Sprintf("%s://%s%s#%s",
		scheme,
		userpart,
		authority,
		fragment(name),
	)
	return link, true
}
