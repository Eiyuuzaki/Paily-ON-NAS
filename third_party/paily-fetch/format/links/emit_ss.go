package links

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// emitSS generates a ss:// SIP002 link.
func emitSS(clash map[string]any, name string) (string, bool) {
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	cipher := lStr(clash, "cipher")
	password := lStr(clash, "password")
	if server == "" || port == 0 || cipher == "" || password == "" {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	// SIP002: ss://BASE64(method:password)@host:port[/][?plugin=...]#name
	userinfo := base64.RawURLEncoding.EncodeToString([]byte(cipher + ":" + password))
	link := fmt.Sprintf("ss://%s@%s", userinfo, authority)

	q := url.Values{}
	plugin := lStr(clash, "plugin")
	if plugin != "" {
		opts := lMap(clash, "plugin-opts")
		rawMode, hasMode := opts["mode"]
		hasMode = hasMode && rawMode != nil
		mode := lStr(opts, "mode")
		// Clash plugin names/options differ from SIP002/SIP003; map them
		// the same way the sing-box emitter does, and drop plugins links
		// cannot express instead of emitting an unrecognized plugin.
		pluginName := plugin
		switch plugin {
		case "obfs", "obfs-local":
			pluginName = "obfs-local"
			if hasMode && mode != "http" && mode != "tls" {
				return "", false
			}
		case "v2ray-plugin":
			if hasMode && mode != "websocket" && mode != "quic" {
				return "", false
			}
		default:
			return "", false
		}
		escape := strings.NewReplacer(`\`, `\\`, `;`, `\;`, `=`, `\=`)
		parts := []string{pluginName}
		appendOption := func(key, value string) {
			parts = append(parts, key+"="+escape.Replace(value))
		}
		switch plugin {
		case "obfs", "obfs-local":
			if mode != "" {
				appendOption("obfs", mode)
			}
			if host := lStr(opts, "host"); host != "" {
				appendOption("obfs-host", host)
			}
		case "v2ray-plugin":
			if mode != "" {
				appendOption("mode", mode)
			}
			if host := lStr(opts, "host"); host != "" {
				appendOption("host", host)
			}
			if path := lStr(opts, "path"); path != "" {
				appendOption("path", path)
			}
			if lBool(opts, "tls") {
				parts = append(parts, "tls")
			}
			if lBool(opts, "mux") {
				parts = append(parts, "mux=8")
			}
		}
		// Preserve unmapped options rather than silently dropping them.
		consumed := map[string]bool{"mode": true, "host": true}
		if plugin == "v2ray-plugin" {
			consumed["path"] = true
			consumed["tls"] = true
			consumed["mux"] = true
		}
		keys := make([]string, 0, len(opts))
		for key := range opts {
			if !consumed[key] {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			parts = append(parts, escape.Replace(key)+"="+escape.Replace(pluginOptionValue(opts[key])))
		}
		q.Set("plugin", strings.Join(parts, ";"))
	}
	if len(q) > 0 {
		link += "?" + q.Encode()
	}
	link += "#" + fragment(name)
	return link, true
}

// emitSSR generates an ssr:// link.
func emitSSR(clash map[string]any, name string) (string, bool) {
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	cipher := lStr(clash, "cipher")
	password := lStr(clash, "password")
	protocol := lStr(clash, "protocol")
	obfs := lStr(clash, "obfs")
	if server == "" || port == 0 || cipher == "" || password == "" {
		return "", false
	}
	if protocol == "" {
		protocol = "origin"
	}
	if obfs == "" {
		obfs = "plain"
	}
	if strings.ContainsRune(protocol+cipher+obfs, ':') {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	passB64 := base64.RawURLEncoding.EncodeToString([]byte(password))

	// ssr://host:port:protocol:cipher:obfs:base64pass
	// Bracket IPv6 so parsers can split the remaining fields from the right.
	core := fmt.Sprintf("%s:%s:%s:%s:%s",
		authority, protocol, cipher, obfs, passB64,
	)

	q := url.Values{}
	q.Set("remarks", base64.RawURLEncoding.EncodeToString([]byte(name)))
	if obfsParam := lStr(clash, "obfs-param"); obfsParam != "" {
		q.Set("obfsparam", base64.RawURLEncoding.EncodeToString([]byte(obfsParam)))
	}
	if protoParam := lStr(clash, "protocol-param"); protoParam != "" {
		q.Set("protoparam", base64.RawURLEncoding.EncodeToString([]byte(protoParam)))
	}
	full := core + "/?" + q.Encode()
	encoded := base64.RawURLEncoding.EncodeToString([]byte(full))
	return "ssr://" + encoded, true
}

// pluginOptionValue keeps scalar formatting stable and nested values compact.
func pluginOptionValue(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		if math.Trunc(v) == v {
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	}
	if v != nil {
		switch reflect.TypeOf(v).Kind() {
		case reflect.Map, reflect.Slice:
			if b, err := json.Marshal(v); err == nil {
				return string(b)
			}
		}
	}
	return fmt.Sprintf("%v", v)
}
