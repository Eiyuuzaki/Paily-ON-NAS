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
		pluginStr := plugin
		if opts != nil {
			keys := make([]string, 0, len(opts))
			for k := range opts {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			escape := strings.NewReplacer(`\`, `\\`, `;`, `\;`, `=`, `\=`)
			parts := []string{plugin}
			for _, k := range keys {
				parts = append(parts, escape.Replace(k)+"="+escape.Replace(pluginOptionValue(opts[k])))
			}
			pluginStr = strings.Join(parts, ";")
		}
		q.Set("plugin", pluginStr)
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
