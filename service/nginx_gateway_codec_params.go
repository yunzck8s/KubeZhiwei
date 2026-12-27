package service

import (
	"fmt"
	"strconv"
	"strings"
)

type strBind struct{ k string; p *string }
type intBind struct {
	k         string
	p         *int
	zeroValid bool
}
type boolBind struct{ k string; p *bool }

func syncSection(parent, defParent map[string]interface{}, encode bool, key string, s []strBind, i []intBind, b []boolBind) map[string]interface{} {
	var m map[string]interface{}
	var defM map[string]interface{}
	if encode {
		m = ensureSubMap(parent, key)
		defM = readMapPath(defParent, key)
	} else {
		m = readMapPath(parent, key)
		if len(m) == 0 {
			return m
		}
	}
	for _, x := range s {
		if encode {
			trimmed := strings.TrimSpace(*x.p)
			if trimmed != "" {
				m[x.k] = trimmed
			} else {
				delete(m, x.k)
			}
		} else if v := readStringPath(m, x.k); v != "" {
			*x.p = v
		}
	}
	for _, x := range i {
		if encode {
			if *x.p > 0 {
				m[x.k] = *x.p
			} else if x.zeroValid {
				if _, exists := m[x.k]; exists {
					m[x.k] = 0
				} else if _, inDef := defM[x.k]; inDef {
					m[x.k] = 0
				}
			} else {
				delete(m, x.k)
			}
		} else if v := readIntPath(m, x.k); v != 0 {
			*x.p = v
		}
	}
	for _, x := range b {
		if encode {
			m[x.k] = *x.p
		} else if bv, ok := parseAnyBool(m[x.k]); ok {
			*x.p = bv
		}
	}
	return m
}

func syncGlobalParams(chartDefaults, root map[string]interface{}, p *NginxGlobalParams, encode bool) error {
	nx := root
	defNX := readMapPath(chartDefaults, "nginx")
	if encode {
		nx = ensureSubMap(root, "nginx")
	} else {
		nx = readMapPath(root, "nginx")
	}
	wk := syncSection(nx, defNX, encode, "worker", []strBind{{"shutdownTimeout", &p.Worker.ShutdownTimeout}}, []intBind{{k: "connections", p: &p.Worker.Connections}, {k: "rlimitNofile", p: &p.Worker.RlimitNofile}}, nil)
	if encode {
		if procStr := strings.TrimSpace(string(p.Worker.Processes)); procStr != "" {
			if n, err := strconv.Atoi(procStr); err == nil {
				if _, isNum := readMapPath(chartDefaults, "nginx", "worker")["processes"].(float64); isNum {
					wk["processes"] = n
				} else {
					wk["processes"] = procStr
				}
			} else {
				wk["processes"] = procStr
			}
		} else {
			delete(wk, "processes")
		}
	} else if len(wk) > 0 {
		p.Worker.Processes = FlexString(anyToString(wk["processes"]))
	}
	syncSection(nx, defNX, encode, "client", []strBind{{"maxBodySize", &p.Client.MaxBodySize}, {"headerBufferSize", &p.Client.HeaderBufferSize}, {"largeClientHeaderBuffers", &p.Client.LargeClientHeaderBuffers}, {"bodyTimeout", &p.Client.BodyTimeout}, {"headerTimeout", &p.Client.HeaderTimeout}, {"keepaliveTimeout", &p.Client.KeepaliveTimeout}}, []intBind{{k: "keepaliveRequests", p: &p.Client.KeepaliveRequests}}, nil)
	px := syncSection(nx, defNX, encode, "proxy", []strBind{{"connectTimeout", &p.Proxy.ConnectTimeout}, {"sendTimeout", &p.Proxy.SendTimeout}, {"readTimeout", &p.Proxy.ReadTimeout}, {"bufferSize", &p.Proxy.BufferSize}, {"buffers", &p.Proxy.Buffers}, {"busyBuffersSize", &p.Proxy.BusyBuffersSize}, {"nextUpstream", &p.Proxy.NextUpstream}}, nil, nil)
	if encode {
		if p.Proxy.Buffering != nil {
			px["buffering"] = *p.Proxy.Buffering
		} else {
			delete(px, "buffering")
		}
	} else {
		if b, ok := parseAnyBool(px["buffering"]); ok {
			p.Proxy.Buffering = &b
		}
	}
	gz := syncSection(nx, defNX, encode, "gzip", nil, []intBind{{k: "minLength", p: &p.Gzip.MinLength, zeroValid: true}, {k: "compLevel", p: &p.Gzip.CompLevel}}, []boolBind{{"enabled", &p.Gzip.Enabled}})
	if encode {
		if strings.TrimSpace(p.Gzip.Types) != "" {
			if _, isSlice := readMapPath(chartDefaults, "nginx", "gzip")["types"].([]interface{}); isSlice {
				gz["types"] = strings.Fields(p.Gzip.Types)
			} else {
				gz["types"] = p.Gzip.Types
			}
		} else {
			delete(gz, "types")
		}
	} else {
		p.Gzip.Types = formatStringOrSlice(gz["types"])
	}
	syncSection(nx, defNX, encode, "ssl", []strBind{{"protocols", &p.SSL.Protocols}, {"ciphers", &p.SSL.Ciphers}, {"sessionCache", &p.SSL.SessionCache}, {"sessionTimeout", &p.SSL.SessionTimeout}}, nil, []boolBind{{"preferServerCiphers", &p.SSL.PreferServerCiphers}, {"sessionTickets", &p.SSL.SessionTickets}})
	syncSection(nx, defNX, encode, "openFileCache", []strBind{{"inactive", &p.OpenFileCache.Inactive}, {"valid", &p.OpenFileCache.Valid}}, []intBind{{k: "max", p: &p.OpenFileCache.Max}, {k: "minUses", p: &p.OpenFileCache.MinUses, zeroValid: true}}, []boolBind{{"enabled", &p.OpenFileCache.Enabled}, {"errors", &p.OpenFileCache.Errors}})
	syncAccessLog(chartDefaults, nx, p, encode)
	syncErrorLog(chartDefaults, nx, p, encode)
	if encode {
		nx["extraHttpConfig"] = p.ExtraHTTPConfig
	} else if len(nx) > 0 {
		p.ExtraHTTPConfig = readStringPath(nx, "extraHttpConfig")
	}

	if err := syncResolverParams(chartDefaults, root, p, encode); err != nil {
		return err
	}
	syncOtelParams(chartDefaults, root, p, encode)
	ud := syncSection(root, chartDefaults, encode, "upstreamDefaults", []strBind{{"zoneSize", &p.UpstreamDefaults.ZoneSize}, {"failTimeout", &p.UpstreamDefaults.FailTimeout}}, []intBind{{k: "maxFails", p: &p.UpstreamDefaults.MaxFails, zeroValid: true}}, nil)
	syncSection(ud, readMapPath(chartDefaults, "upstreamDefaults"), encode, "keepalive", []strBind{{"timeout", &p.UpstreamDefaults.KeepaliveTimeout}}, []intBind{{k: "connections", p: &p.UpstreamDefaults.KeepaliveConnections, zeroValid: true}, {k: "requests", p: &p.UpstreamDefaults.KeepaliveRequests}}, nil)
	syncResourceNginxParams(chartDefaults, root, p, encode)
	return nil
}

func syncResourceNginxParams(chartDefaults, root map[string]interface{}, p *NginxGlobalParams, encode bool) {
	if !encode {
		rn := readMapPath(root, "resources", "nginx")
		syncSection(rn, nil, false, "requests", []strBind{{"cpu", &p.ResourcesNginx.RequestsCPU}, {"memory", &p.ResourcesNginx.RequestsMemory}}, nil, nil)
		syncSection(rn, nil, false, "limits", []strBind{{"cpu", &p.ResourcesNginx.LimitsCPU}, {"memory", &p.ResourcesNginx.LimitsMemory}}, nil, nil)
		return
	}
	defRN := readMapPath(chartDefaults, "resources", "nginx")
	resMap, hasRes := root["resources"].(map[string]interface{})
	hasAny := p.ResourcesNginx.RequestsCPU != "" || p.ResourcesNginx.RequestsMemory != "" ||
		p.ResourcesNginx.LimitsCPU != "" || p.ResourcesNginx.LimitsMemory != ""
	if !hasAny && (!hasRes || resMap["nginx"] == nil) && len(defRN) == 0 {
		return
	}
	rn := ensureSubMap(ensureSubMap(root, "resources"), "nginx")
	syncResBucket := func(bucket string, pairs [][2]string) {
		defB := readMapPath(defRN, bucket)
		curB := readMapPath(rn, bucket)
		nextB := map[string]interface{}{}
		for _, pair := range pairs {
			val := strings.TrimSpace(pair[1])
			if val != "" {
				nextB[pair[0]] = val
			} else if defB[pair[0]] != nil {
				nextB[pair[0]] = nil
			}
		}
		if len(nextB) > 0 {
			rn[bucket] = nextB
		} else if len(curB) > 0 {
			delete(rn, bucket)
		}
	}
	syncResBucket("requests", [][2]string{{"cpu", p.ResourcesNginx.RequestsCPU}, {"memory", p.ResourcesNginx.RequestsMemory}})
	syncResBucket("limits", [][2]string{{"cpu", p.ResourcesNginx.LimitsCPU}, {"memory", p.ResourcesNginx.LimitsMemory}})
	if len(rn) == 0 {
		if rMap, ok := root["resources"].(map[string]interface{}); ok {
			delete(rMap, "nginx")
			if len(rMap) == 0 {
				delete(root, "resources")
			}
		}
	}
}

func syncAccessLog(chartDefaults, nx map[string]interface{}, p *NginxGlobalParams, encode bool) {
	_, defIsStr := readAnyPath(chartDefaults, "nginx", "accessLog").(string)
	_, curIsStr := nx["accessLog"].(string)
	if !encode {
		if curIsStr {
			s, _ := nx["accessLog"].(string)
			trimmed := strings.TrimSpace(s)
			p.AccessLog.Path = trimmed
			p.AccessLog.Enabled = trimmed != "" && !strings.EqualFold(trimmed, "off") && trimmed != "/dev/null"
			return
		}
		syncSection(nx, nil, false, "accessLog", []strBind{{"format", &p.AccessLog.Format}, {"path", &p.AccessLog.Path}}, nil, []boolBind{{"enabled", &p.AccessLog.Enabled}})
		return
	}
	if defIsStr || curIsStr {
		if !p.AccessLog.Enabled {
			nx["accessLog"] = "/dev/null"
		} else if trimmed := strings.TrimSpace(p.AccessLog.Path); trimmed != "" && !strings.EqualFold(trimmed, "off") && trimmed != "/dev/null" {
			nx["accessLog"] = trimmed
		} else {
			nx["accessLog"] = "/dev/stdout"
		}
		return
	}
	syncSection(nx, readMapPath(chartDefaults, "nginx"), true, "accessLog", []strBind{{"format", &p.AccessLog.Format}, {"path", &p.AccessLog.Path}}, nil, []boolBind{{"enabled", &p.AccessLog.Enabled}})
}

func syncErrorLog(chartDefaults, nx map[string]interface{}, p *NginxGlobalParams, encode bool) {
	_, defIsStr := readAnyPath(chartDefaults, "nginx", "errorLog").(string)
	_, curIsStr := nx["errorLog"].(string)
	if !encode {
		if curIsStr {
			s, _ := nx["errorLog"].(string)
			p.ErrorLog.Path = strings.TrimSpace(s)
			return
		}
		syncSection(nx, nil, false, "errorLog", []strBind{{"level", &p.ErrorLog.Level}, {"path", &p.ErrorLog.Path}}, nil, nil)
		return
	}
	if defIsStr || curIsStr {
		nx["errorLog"] = firstNonEmpty(strings.TrimSpace(p.ErrorLog.Path), "/dev/stderr")
		return
	}
	syncSection(nx, readMapPath(chartDefaults, "nginx"), true, "errorLog", []strBind{{"level", &p.ErrorLog.Level}, {"path", &p.ErrorLog.Path}}, nil, nil)
}

func syncResolverParams(chartDefaults, root map[string]interface{}, p *NginxGlobalParams, encode bool) error {
	if !encode {
		rs := readMapPath(root, "resolver")
		if len(rs) == 0 {
			return nil
		}
		if addr := readStringPath(rs, "address"); addr != "" {
			p.Resolver.Addresses = strings.Fields(addr)
			p.Resolver.Enabled = true
		} else if a := readStringSlicePath(rs, "addresses"); len(a) > 0 {
			p.Resolver.Addresses = a
			p.Resolver.Enabled = readBoolPath(rs, true, "enabled")
		} else if ns := readStringSlicePath(rs, "nameservers"); len(ns) > 0 {
			p.Resolver.Addresses = ns
			p.Resolver.Enabled = readBoolPath(rs, true, "enabled")
		} else {
			p.Resolver.Enabled = readBoolPath(rs, false, "enabled")
		}
		p.Resolver.Valid = readStringPath(rs, "valid")
		p.Resolver.Timeout = readStringPath(rs, "timeout")
		p.Resolver.IPv6 = readBoolPath(rs, false, "ipv6")
		return nil
	}
	defRS, curRS := readMapPath(chartDefaults, "resolver"), readMapPath(root, "resolver")
	_, defHasAddr := defRS["address"]
	_, curHasAddr := curRS["address"]
	_, defHasAddrs := defRS["addresses"]
	_, defHasNS := defRS["nameservers"]
	_, defHasEn := defRS["enabled"]
	if defHasAddr || curHasAddr || (!defHasAddrs && !defHasNS && !defHasEn) {
		if len(defRS) == 0 && len(curRS) == 0 && !p.Resolver.Enabled && len(p.Resolver.Addresses) == 0 && p.Resolver.Valid == "" && p.Resolver.Timeout == "" {
			return nil
		}
		if (defHasAddr || curHasAddr) && !p.Resolver.Enabled && len(readMapPath(root, "upstreams")) > 0 {
			return fmt.Errorf("%w: 存在 Upstream 时 nginx-proxy 必须启用并配置有效的 DNS Resolver 地址", ErrBadRequest)
		}
		rs := ensureSubMap(root, "resolver")
		if p.Resolver.Enabled && len(p.Resolver.Addresses) > 0 {
			rs["address"] = strings.Join(p.Resolver.Addresses, " ")
		} else if curHasAddr {
			delete(rs, "address")
		}
		if strings.TrimSpace(p.Resolver.Valid) != "" {
			rs["valid"] = strings.TrimSpace(p.Resolver.Valid)
		} else {
			delete(rs, "valid")
		}
		if strings.TrimSpace(p.Resolver.Timeout) != "" {
			rs["timeout"] = strings.TrimSpace(p.Resolver.Timeout)
		} else {
			delete(rs, "timeout")
		}
		if len(rs) == 0 {
			delete(root, "resolver")
		}
		return nil
	}
	rs := syncSection(root, chartDefaults, true, "resolver", []strBind{{"valid", &p.Resolver.Valid}, {"timeout", &p.Resolver.Timeout}}, nil, []boolBind{{"enabled", &p.Resolver.Enabled}, {"ipv6", &p.Resolver.IPv6}})
	if p.Resolver.Addresses != nil {
		if defHasNS {
			rs["nameservers"] = append([]string{}, p.Resolver.Addresses...)
		} else {
			rs["addresses"] = append([]string{}, p.Resolver.Addresses...)
		}
	}
	return nil
}

func syncOtelParams(chartDefaults, root map[string]interface{}, p *NginxGlobalParams, encode bool) {
	if !encode {
		ot := readMapPath(root, "otel")
		if len(ot) == 0 {
			return
		}
		p.Otel.Enabled = readBoolPath(ot, false, "enabled")
		p.Otel.ServiceName = readStringPath(ot, "serviceName")
		p.Otel.Endpoint = firstNonEmpty(readStringPath(ot, "exporter", "endpoint"), readStringPath(ot, "endpoint"))
		if readAnyPath(ot, "sample", "ratio") != nil {
			p.Otel.Ratio = readFloatPath(ot, "sample", "ratio")
		} else {
			p.Otel.Ratio = readFloatPath(ot, "ratio")
		}
		return
	}
	defOT, curOT := readMapPath(chartDefaults, "otel"), readMapPath(root, "otel")
	useNested := len(readMapPath(defOT, "exporter")) > 0 || len(readMapPath(defOT, "sample")) > 0 ||
		len(readMapPath(curOT, "exporter")) > 0 || len(readMapPath(curOT, "sample")) > 0
	ot := ensureSubMap(root, "otel")
	ot["enabled"] = p.Otel.Enabled
	if strings.TrimSpace(p.Otel.ServiceName) != "" {
		ot["serviceName"] = strings.TrimSpace(p.Otel.ServiceName)
	} else {
		delete(ot, "serviceName")
	}
	if useNested {
		if ep := strings.TrimSpace(p.Otel.Endpoint); ep != "" {
			ensureSubMap(ot, "exporter")["endpoint"] = ep
		} else if exp := readMapPath(ot, "exporter"); len(exp) > 0 {
			delete(exp, "endpoint")
			if len(exp) == 0 {
				delete(ot, "exporter")
			}
		}
		if p.Otel.Ratio > 0 || readAnyPath(defOT, "sample", "ratio") != nil || readAnyPath(curOT, "sample", "ratio") != nil {
			if _, isStr := readAnyPath(defOT, "sample", "ratio").(string); isStr {
				ensureSubMap(ot, "sample")["ratio"] = strconv.FormatFloat(p.Otel.Ratio, 'f', -1, 64)
			} else {
				ensureSubMap(ot, "sample")["ratio"] = p.Otel.Ratio
			}
		}
		return
	}
	if ep := strings.TrimSpace(p.Otel.Endpoint); ep != "" {
		ot["endpoint"] = ep
	} else {
		delete(ot, "endpoint")
	}
	if p.Otel.Ratio > 0 || defOT["ratio"] != nil || curOT["ratio"] != nil {
		ot["ratio"] = p.Otel.Ratio
	}
}
