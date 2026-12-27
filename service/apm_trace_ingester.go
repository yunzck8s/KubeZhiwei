package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	maxTraceBodyBytes          = 32 * 1024 * 1024 // 单次 OTLP Trace 批次最大 32 MiB 防内存打爆
	defaultTraceBatchRowLimit  = 5000
	defaultTraceBatchFlushTick = 2 * time.Second
	defaultTraceFlushTimeout   = 10 * time.Second
	maxBufferedSpansPerCluster = 100000
)

// ApmTraceSpanRow 对齐 ClickHouse `otel_traces` / `otel_traces_distributed` 宽表的单条 Span 记录
type ApmTraceSpanRow struct {
	Timestamp          time.Time
	TraceID            string
	SpanID             string
	ParentSpanID       string
	TraceState         string
	SpanName           string
	SpanKind           string
	ServiceName        string
	ResourceAttributes map[string]string
	ScopeName          string
	ScopeVersion       string
	SpanAttributes     map[string]string
	DurationNs         uint64
	StatusCode         string
	StatusMessage      string
	EventsTimestamp    []time.Time
	EventsName         []string
	EventsAttributes   []map[string]string
	LinksTraceID       []string
	LinksSpanID        []string
	LinksTraceState    []string
	LinksAttributes    []map[string]string
}

// ParseOtlpTracesPayload 解析 OTLP/HTTP `ExportTraceServiceRequest`（自适应 gzip 解压，支持 Protobuf 与 JSON）
func ParseOtlpTracesPayload(raw []byte, contentType string, fallbackServiceName string) ([]ApmTraceSpanRow, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	data := raw
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("解压 gzip OTLP traces 失败: %w", err)
		}
		defer gr.Close()
		decompressed, err := io.ReadAll(io.LimitReader(gr, maxTraceBodyBytes+1))
		if err != nil {
			return nil, fmt.Errorf("读取解压后 OTLP traces 失败: %w", err)
		}
		if len(decompressed) > maxTraceBodyBytes {
			return nil, errors.New("解压后的 OTLP traces 超出 32 MiB 上限")
		}
		data = decompressed
	}
	if len(data) == 0 {
		return nil, nil
	}

	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(ct, "json") {
		return parseOtlpTracesJSON(data, fallbackServiceName)
	}
	return parseOtlpTracesProtobuf(data, fallbackServiceName)
}

func parseOtlpTracesProtobuf(data []byte, fallbackServiceName string) ([]ApmTraceSpanRow, error) {
	var rows []ApmTraceSpanRow
	now := time.Now().UTC()

	b := data
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]

		if num == 1 { // repeated ResourceSpans resource_spans
			if typ != protowire.BytesType {
				return nil, errors.New("OTLP ExportTraceServiceRequest.resource_spans wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			rsRows, err := parseProtoResourceSpans(msg, fallbackServiceName, now)
			if err != nil {
				return nil, err
			}
			rows = append(rows, rsRows...)
			continue
		}

		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return nil, protowire.ParseError(m)
		}
		b = b[m:]
	}
	return rows, nil
}

func parseProtoResourceSpans(b []byte, fallbackServiceName string, now time.Time) ([]ApmTraceSpanRow, error) {
	var (
		resAttrs      map[string]string
		rawScopeSpans [][]byte
	)
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]

		switch num {
		case 1: // Resource resource
			if typ != protowire.BytesType {
				return nil, errors.New("OTLP ResourceSpans.resource wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			attrs, err := parseProtoResource(msg)
			if err != nil {
				return nil, err
			}
			resAttrs = attrs
		case 2: // repeated ScopeSpans scope_spans
			if typ != protowire.BytesType {
				return nil, errors.New("OTLP ResourceSpans.scope_spans wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			rawScopeSpans = append(rawScopeSpans, msg)
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}

	if resAttrs == nil {
		resAttrs = make(map[string]string)
	}
	svcName := resolveTraceServiceName(resAttrs, fallbackServiceName)

	var out []ApmTraceSpanRow
	for _, ss := range rawScopeSpans {
		ssRows, err := parseProtoScopeSpans(ss, svcName, resAttrs, now)
		if err != nil {
			return nil, err
		}
		out = append(out, ssRows...)
	}
	return out, nil
}

func resolveTraceServiceName(resAttrs map[string]string, fallbackServiceName string) string {
	if s := strings.TrimSpace(resAttrs["service.name"]); s != "" {
		return s
	}
	if fb := strings.TrimSpace(fallbackServiceName); fb != "" {
		resAttrs["service.name"] = fb
		return fb
	}
	return "unknown_service"
}

func parseProtoResource(b []byte) (map[string]string, error) {
	attrs := make(map[string]string)
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]

		if num == 1 && typ == protowire.BytesType { // repeated KeyValue attributes
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			k, v, err := parseProtoKeyValue(msg)
			if err != nil {
				return nil, err
			}
			if k != "" {
				attrs[k] = v
			}
			continue
		}

		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return nil, protowire.ParseError(m)
		}
		b = b[m:]
	}
	return attrs, nil
}

func parseProtoScopeSpans(b []byte, svcName string, resAttrs map[string]string, now time.Time) ([]ApmTraceSpanRow, error) {
	var (
		scopeName    string
		scopeVersion string
		rawSpans     [][]byte
	)
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]

		switch num {
		case 1: // InstrumentationScope scope
			if typ != protowire.BytesType {
				return nil, errors.New("OTLP ScopeSpans.scope wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			sn, sv, err := parseProtoInstrumentationScope(msg)
			if err != nil {
				return nil, err
			}
			scopeName, scopeVersion = sn, sv
		case 2: // repeated Span spans
			if typ != protowire.BytesType {
				return nil, errors.New("OTLP ScopeSpans.spans wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			rawSpans = append(rawSpans, msg)
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}

	out := make([]ApmTraceSpanRow, 0, len(rawSpans))
	for _, rawSpan := range rawSpans {
		row, ok, err := parseProtoSpan(rawSpan, svcName, resAttrs, scopeName, scopeVersion, now)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func parseProtoInstrumentationScope(b []byte) (name, version string, err error) {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", "", protowire.ParseError(n)
		}
		b = b[n:]

		switch {
		case num == 1 && typ == protowire.BytesType:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
			name = s
		case num == 2 && typ == protowire.BytesType:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
			version = s
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return name, version, nil
}

func parseProtoSpan(
	b []byte,
	svcName string,
	resAttrs map[string]string,
	scopeName, scopeVersion string,
	now time.Time,
) (ApmTraceSpanRow, bool, error) {
	row := ApmTraceSpanRow{
		SpanKind:           "SPAN_KIND_UNSPECIFIED",
		ServiceName:        svcName,
		ResourceAttributes: resAttrs,
		ScopeName:          scopeName,
		ScopeVersion:       scopeVersion,
		SpanAttributes:     make(map[string]string),
		StatusCode:         "STATUS_CODE_UNSET",
		EventsTimestamp:    []time.Time{},
		EventsName:         []string{},
		EventsAttributes:   []map[string]string{},
		LinksTraceID:       []string{},
		LinksSpanID:        []string{},
		LinksTraceState:    []string{},
		LinksAttributes:    []map[string]string{},
	}

	var startNano, endNano uint64

	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return row, false, protowire.ParseError(n)
		}
		b = b[n:]

		switch num {
		case 1: // bytes trace_id
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.trace_id wire type 非法")
			}
			val, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			row.TraceID = encodeHexSkipAllZero(val)

		case 2: // bytes span_id
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.span_id wire type 非法")
			}
			val, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			row.SpanID = encodeHexSkipAllZero(val)

		case 3: // string trace_state
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.trace_state wire type 非法")
			}
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			row.TraceState = s

		case 4: // bytes parent_span_id
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.parent_span_id wire type 非法")
			}
			val, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			row.ParentSpanID = encodeHexSkipAllZero(val)

		case 5: // string name
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.name wire type 非法")
			}
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			row.SpanName = s

		case 6: // SpanKind kind
			if typ != protowire.VarintType {
				m := protowire.ConsumeFieldValue(num, typ, b)
				if m < 0 {
					return row, false, protowire.ParseError(m)
				}
				b = b[m:]
				continue
			}
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			row.SpanKind = spanKindEnumName(int32(v))

		case 7: // fixed64 start_time_unix_nano
			v, m, err := consumeUint64FixedOrVarint(num, typ, b)
			if err != nil {
				return row, false, err
			}
			b = b[m:]
			startNano = v

		case 8: // fixed64 end_time_unix_nano
			v, m, err := consumeUint64FixedOrVarint(num, typ, b)
			if err != nil {
				return row, false, err
			}
			b = b[m:]
			endNano = v

		case 9: // repeated KeyValue attributes
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.attributes wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			k, v, err := parseProtoKeyValue(msg)
			if err != nil {
				return row, false, err
			}
			if k != "" {
				row.SpanAttributes[k] = v
			}

		case 11: // repeated Event events
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.events wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			evTs, evName, evAttrs, err := parseProtoSpanEvent(msg, now)
			if err != nil {
				return row, false, err
			}
			row.EventsTimestamp = append(row.EventsTimestamp, evTs)
			row.EventsName = append(row.EventsName, evName)
			row.EventsAttributes = append(row.EventsAttributes, evAttrs)

		case 13: // repeated Link links
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.links wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			lTraceID, lSpanID, lState, lAttrs, err := parseProtoSpanLink(msg)
			if err != nil {
				return row, false, err
			}
			row.LinksTraceID = append(row.LinksTraceID, lTraceID)
			row.LinksSpanID = append(row.LinksSpanID, lSpanID)
			row.LinksTraceState = append(row.LinksTraceState, lState)
			row.LinksAttributes = append(row.LinksAttributes, lAttrs)

		case 15: // Status status
			if typ != protowire.BytesType {
				return row, false, errors.New("OTLP Span.status wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
			code, sMsg, err := parseProtoSpanStatus(msg)
			if err != nil {
				return row, false, err
			}
			row.StatusCode = code
			row.StatusMessage = sMsg

		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return row, false, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}

	if row.TraceID == "" || row.SpanID == "" {
		return row, false, nil
	}
	if startNano > 0 {
		row.Timestamp = time.Unix(0, int64(startNano)).UTC()
	} else {
		row.Timestamp = now
	}
	if endNano > startNano {
		row.DurationNs = endNano - startNano
	}
	return row, true, nil
}

func consumeUint64FixedOrVarint(num protowire.Number, typ protowire.Type, b []byte) (uint64, int, error) {
	switch typ {
	case protowire.Fixed64Type:
		v, m := protowire.ConsumeFixed64(b)
		if m < 0 {
			return 0, 0, protowire.ParseError(m)
		}
		return v, m, nil
	case protowire.VarintType:
		v, m := protowire.ConsumeVarint(b)
		if m < 0 {
			return 0, 0, protowire.ParseError(m)
		}
		return v, m, nil
	default:
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return 0, 0, protowire.ParseError(m)
		}
		return 0, m, nil
	}
}

func parseProtoSpanEvent(b []byte, fallbackTime time.Time) (time.Time, string, map[string]string, error) {
	var (
		tsNano uint64
		name   string
		attrs  = make(map[string]string)
	)
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return time.Time{}, "", nil, protowire.ParseError(n)
		}
		b = b[n:]

		switch num {
		case 1: // fixed64 time_unix_nano
			v, m, err := consumeUint64FixedOrVarint(num, typ, b)
			if err != nil {
				return time.Time{}, "", nil, err
			}
			b = b[m:]
			tsNano = v
		case 2: // string name
			if typ != protowire.BytesType {
				return time.Time{}, "", nil, errors.New("OTLP Event.name wire type 非法")
			}
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return time.Time{}, "", nil, protowire.ParseError(m)
			}
			b = b[m:]
			name = s
		case 3: // repeated KeyValue attributes
			if typ != protowire.BytesType {
				return time.Time{}, "", nil, errors.New("OTLP Event.attributes wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return time.Time{}, "", nil, protowire.ParseError(m)
			}
			b = b[m:]
			k, v, err := parseProtoKeyValue(msg)
			if err != nil {
				return time.Time{}, "", nil, err
			}
			if k != "" {
				attrs[k] = v
			}
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return time.Time{}, "", nil, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	ts := fallbackTime
	if tsNano > 0 {
		ts = time.Unix(0, int64(tsNano)).UTC()
	}
	return ts, name, attrs, nil
}

func parseProtoSpanLink(b []byte) (traceID, spanID, traceState string, attrs map[string]string, err error) {
	attrs = make(map[string]string)
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", "", "", nil, protowire.ParseError(n)
		}
		b = b[n:]

		switch num {
		case 1: // bytes trace_id
			if typ != protowire.BytesType {
				return "", "", "", nil, errors.New("OTLP Link.trace_id wire type 非法")
			}
			val, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return "", "", "", nil, protowire.ParseError(m)
			}
			b = b[m:]
			traceID = encodeHexSkipAllZero(val)
		case 2: // bytes span_id
			if typ != protowire.BytesType {
				return "", "", "", nil, errors.New("OTLP Link.span_id wire type 非法")
			}
			val, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return "", "", "", nil, protowire.ParseError(m)
			}
			b = b[m:]
			spanID = encodeHexSkipAllZero(val)
		case 3: // string trace_state
			if typ != protowire.BytesType {
				return "", "", "", nil, errors.New("OTLP Link.trace_state wire type 非法")
			}
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return "", "", "", nil, protowire.ParseError(m)
			}
			b = b[m:]
			traceState = s
		case 4: // repeated KeyValue attributes
			if typ != protowire.BytesType {
				return "", "", "", nil, errors.New("OTLP Link.attributes wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return "", "", "", nil, protowire.ParseError(m)
			}
			b = b[m:]
			k, v, kvErr := parseProtoKeyValue(msg)
			if kvErr != nil {
				return "", "", "", nil, kvErr
			}
			if k != "" {
				attrs[k] = v
			}
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return "", "", "", nil, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return traceID, spanID, traceState, attrs, nil
}

func parseProtoSpanStatus(b []byte) (code, message string, err error) {
	code = "STATUS_CODE_UNSET"
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", "", protowire.ParseError(n)
		}
		b = b[n:]

		switch num {
		case 2: // string message
			if typ != protowire.BytesType {
				return "", "", errors.New("OTLP Status.message wire type 非法")
			}
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
			message = s
		case 3: // StatusCode code
			if typ != protowire.VarintType {
				m := protowire.ConsumeFieldValue(num, typ, b)
				if m < 0 {
					return "", "", protowire.ParseError(m)
				}
				b = b[m:]
				continue
			}
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
			code = statusCodeEnumName(int32(v))
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return code, message, nil
}

func parseProtoKeyValue(b []byte) (key, val string, err error) {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", "", protowire.ParseError(n)
		}
		b = b[n:]

		switch {
		case num == 1 && typ == protowire.BytesType:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
			key = s
		case num == 2 && typ == protowire.BytesType:
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
			av, avErr := parseProtoAnyValueString(msg)
			if avErr != nil {
				return "", "", avErr
			}
			val = av
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return "", "", protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return key, val, nil
}

func parseProtoAnyValueString(b []byte) (string, error) {
	v, err := parseProtoAnyValueRaw(b)
	if err != nil {
		return "", err
	}
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	case bool:
		return strconv.FormatBool(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	default:
		jb, jErr := json.Marshal(x)
		if jErr != nil {
			return fmt.Sprint(x), nil
		}
		return string(jb), nil
	}
}

func parseProtoAnyValueRaw(b []byte) (any, error) {
	var out any
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]

		switch num {
		case 1: // string string_value
			if typ != protowire.BytesType {
				return nil, errors.New("AnyValue.string_value wire type 非法")
			}
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			out = s
		case 2: // bool bool_value
			if typ != protowire.VarintType {
				return nil, errors.New("AnyValue.bool_value wire type 非法")
			}
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			out = v != 0
		case 3: // int64 int_value
			if typ != protowire.VarintType {
				return nil, errors.New("AnyValue.int_value wire type 非法")
			}
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			out = int64(v)
		case 4: // double double_value
			if typ != protowire.Fixed64Type {
				return nil, errors.New("AnyValue.double_value wire type 非法")
			}
			v, m := protowire.ConsumeFixed64(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			out = math.Float64frombits(v)
		case 5: // ArrayValue array_value
			if typ != protowire.BytesType {
				return nil, errors.New("AnyValue.array_value wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			arr, err := parseProtoArrayValue(msg)
			if err != nil {
				return nil, err
			}
			out = arr
		case 6: // KeyValueList kvlist_value
			if typ != protowire.BytesType {
				return nil, errors.New("AnyValue.kvlist_value wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			kvMap, err := parseProtoKVListValue(msg)
			if err != nil {
				return nil, err
			}
			out = kvMap
		case 7: // bytes bytes_value
			if typ != protowire.BytesType {
				return nil, errors.New("AnyValue.bytes_value wire type 非法")
			}
			rawBytes, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			out = base64.StdEncoding.EncodeToString(rawBytes)
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return out, nil
}

func parseProtoArrayValue(b []byte) ([]any, error) {
	arr := []any{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]

		if num == 1 && typ == protowire.BytesType {
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			item, err := parseProtoAnyValueRaw(msg)
			if err != nil {
				return nil, err
			}
			arr = append(arr, item)
			continue
		}

		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return nil, protowire.ParseError(m)
		}
		b = b[m:]
	}
	return arr, nil
}

func parseProtoKVListValue(b []byte) (map[string]any, error) {
	kvMap := make(map[string]any)
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]

		if num == 1 && typ == protowire.BytesType {
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			k, v, err := parseProtoKeyValueRaw(msg)
			if err != nil {
				return nil, err
			}
			if k != "" {
				kvMap[k] = v
			}
			continue
		}

		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return nil, protowire.ParseError(m)
		}
		b = b[m:]
	}
	return kvMap, nil
}

func parseProtoKeyValueRaw(b []byte) (string, any, error) {
	var (
		key string
		val any
	)
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", nil, protowire.ParseError(n)
		}
		b = b[n:]

		switch {
		case num == 1 && typ == protowire.BytesType:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return "", nil, protowire.ParseError(m)
			}
			b = b[m:]
			key = s
		case num == 2 && typ == protowire.BytesType:
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return "", nil, protowire.ParseError(m)
			}
			b = b[m:]
			v, err := parseProtoAnyValueRaw(msg)
			if err != nil {
				return "", nil, err
			}
			val = v
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return "", nil, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return key, val, nil
}

func encodeHexSkipAllZero(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	allZero := true
	for _, x := range raw {
		if x != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return ""
	}
	return hex.EncodeToString(raw)
}

func spanKindEnumName(v int32) string {
	switch v {
	case 1:
		return "SPAN_KIND_INTERNAL"
	case 2:
		return "SPAN_KIND_SERVER"
	case 3:
		return "SPAN_KIND_CLIENT"
	case 4:
		return "SPAN_KIND_PRODUCER"
	case 5:
		return "SPAN_KIND_CONSUMER"
	default:
		return "SPAN_KIND_UNSPECIFIED"
	}
}

func statusCodeEnumName(v int32) string {
	switch v {
	case 1:
		return "STATUS_CODE_OK"
	case 2:
		return "STATUS_CODE_ERROR"
	default:
		return "STATUS_CODE_UNSET"
	}
}

// --- OTLP/HTTP JSON 兼容解析 ---

type otlpJSONExportTraceReq struct {
	ResourceSpans      []otlpJSONResourceSpans `json:"resourceSpans"`
	ResourceSpansSnake []otlpJSONResourceSpans `json:"resource_spans"`
}

type otlpJSONResourceSpans struct {
	Resource                   *otlpJSONResource    `json:"resource"`
	ScopeSpans                 []otlpJSONScopeSpans `json:"scopeSpans"`
	ScopeSpansSnake            []otlpJSONScopeSpans `json:"scope_spans"`
	InstrumentationLibSpans    []otlpJSONScopeSpans `json:"instrumentationLibrarySpans"`
	InstrumentationLibSpansAlt []otlpJSONScopeSpans `json:"instrumentation_library_spans"`
}

type otlpJSONResource struct {
	Attributes []otlpJSONKeyValue `json:"attributes"`
}

type otlpJSONScopeSpans struct {
	Scope *otlpJSONScope `json:"scope"`
	Lib   *otlpJSONScope `json:"instrumentationLibrary"`
	Spans []otlpJSONSpan `json:"spans"`
}

type otlpJSONScope struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type otlpJSONSpan struct {
	TraceID           string             `json:"traceId"`
	TraceIDSnake      string             `json:"trace_id"`
	SpanID            string             `json:"spanId"`
	SpanIDSnake       string             `json:"span_id"`
	ParentSpanID      string             `json:"parentSpanId"`
	ParentSpanIDSnake string             `json:"parent_span_id"`
	TraceState        string             `json:"traceState"`
	TraceStateSnake   string             `json:"trace_state"`
	Name              string             `json:"name"`
	Kind              json.RawMessage    `json:"kind"`
	StartTimeUnixNano json.RawMessage    `json:"startTimeUnixNano"`
	StartTimeAlt      json.RawMessage    `json:"start_time_unix_nano"`
	EndTimeUnixNano   json.RawMessage    `json:"endTimeUnixNano"`
	EndTimeAlt        json.RawMessage    `json:"end_time_unix_nano"`
	Attributes        []otlpJSONKeyValue `json:"attributes"`
	Events            []otlpJSONEvent    `json:"events"`
	Links             []otlpJSONLink     `json:"links"`
	Status            *otlpJSONStatus    `json:"status"`
}

type otlpJSONEvent struct {
	TimeUnixNano json.RawMessage    `json:"timeUnixNano"`
	TimeAlt      json.RawMessage    `json:"time_unix_nano"`
	Name         string             `json:"name"`
	Attributes   []otlpJSONKeyValue `json:"attributes"`
}

type otlpJSONLink struct {
	TraceID         string             `json:"traceId"`
	TraceIDSnake    string             `json:"trace_id"`
	SpanID          string             `json:"spanId"`
	SpanIDSnake     string             `json:"span_id"`
	TraceState      string             `json:"traceState"`
	TraceStateSnake string             `json:"trace_state"`
	Attributes      []otlpJSONKeyValue `json:"attributes"`
}

type otlpJSONStatus struct {
	Message string          `json:"message"`
	Code    json.RawMessage `json:"code"`
}

type otlpJSONKeyValue struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

func parseOtlpTracesJSON(data []byte, fallbackServiceName string) ([]ApmTraceSpanRow, error) {
	var req otlpJSONExportTraceReq
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, fmt.Errorf("解析 OTLP JSON traces 失败: %w", err)
	}
	rsList := req.ResourceSpans
	if len(rsList) == 0 {
		rsList = req.ResourceSpansSnake
	}

	now := time.Now().UTC()
	var out []ApmTraceSpanRow
	for _, rs := range rsList {
		resAttrs := make(map[string]string)
		if rs.Resource != nil {
			for _, kv := range rs.Resource.Attributes {
				if kv.Key != "" {
					resAttrs[kv.Key] = parseJSONAnyValueToString(kv.Value)
				}
			}
		}
		svcName := resolveTraceServiceName(resAttrs, fallbackServiceName)

		var scopes []otlpJSONScopeSpans
		scopes = append(scopes, rs.ScopeSpans...)
		scopes = append(scopes, rs.ScopeSpansSnake...)
		scopes = append(scopes, rs.InstrumentationLibSpans...)
		scopes = append(scopes, rs.InstrumentationLibSpansAlt...)

		for _, ss := range scopes {
			var scopeName, scopeVer string
			if ss.Scope != nil {
				scopeName, scopeVer = ss.Scope.Name, ss.Scope.Version
			} else if ss.Lib != nil {
				scopeName, scopeVer = ss.Lib.Name, ss.Lib.Version
			}
			for _, sp := range ss.Spans {
				tid := normalizeOtlpJSONID(firstNonEmpty(sp.TraceID, sp.TraceIDSnake))
				sid := normalizeOtlpJSONID(firstNonEmpty(sp.SpanID, sp.SpanIDSnake))
				if tid == "" || sid == "" {
					continue
				}
				pid := normalizeOtlpJSONID(firstNonEmpty(sp.ParentSpanID, sp.ParentSpanIDSnake))
				startNano := parseFlexUint64(sp.StartTimeUnixNano)
				if startNano == 0 {
					startNano = parseFlexUint64(sp.StartTimeAlt)
				}
				endNano := parseFlexUint64(sp.EndTimeUnixNano)
				if endNano == 0 {
					endNano = parseFlexUint64(sp.EndTimeAlt)
				}
				ts := now
				if startNano > 0 {
					ts = time.Unix(0, int64(startNano)).UTC()
				}
				var dur uint64
				if endNano > startNano {
					dur = endNano - startNano
				}

				spanAttrs := make(map[string]string, len(sp.Attributes))
				for _, kv := range sp.Attributes {
					if kv.Key != "" {
						spanAttrs[kv.Key] = parseJSONAnyValueToString(kv.Value)
					}
				}

				evTs := make([]time.Time, 0, len(sp.Events))
				evNames := make([]string, 0, len(sp.Events))
				evAttrs := make([]map[string]string, 0, len(sp.Events))
				for _, ev := range sp.Events {
					eNano := parseFlexUint64(ev.TimeUnixNano)
					if eNano == 0 {
						eNano = parseFlexUint64(ev.TimeAlt)
					}
					et := ts
					if eNano > 0 {
						et = time.Unix(0, int64(eNano)).UTC()
					}
					em := make(map[string]string, len(ev.Attributes))
					for _, kv := range ev.Attributes {
						if kv.Key != "" {
							em[kv.Key] = parseJSONAnyValueToString(kv.Value)
						}
					}
					evTs = append(evTs, et)
					evNames = append(evNames, ev.Name)
					evAttrs = append(evAttrs, em)
				}

				lkTrace := make([]string, 0, len(sp.Links))
				lkSpan := make([]string, 0, len(sp.Links))
				lkState := make([]string, 0, len(sp.Links))
				lkAttrs := make([]map[string]string, 0, len(sp.Links))
				for _, lk := range sp.Links {
					lm := make(map[string]string, len(lk.Attributes))
					for _, kv := range lk.Attributes {
						if kv.Key != "" {
							lm[kv.Key] = parseJSONAnyValueToString(kv.Value)
						}
					}
					lkTrace = append(lkTrace, normalizeOtlpJSONID(firstNonEmpty(lk.TraceID, lk.TraceIDSnake)))
					lkSpan = append(lkSpan, normalizeOtlpJSONID(firstNonEmpty(lk.SpanID, lk.SpanIDSnake)))
					lkState = append(lkState, firstNonEmpty(lk.TraceState, lk.TraceStateSnake))
					lkAttrs = append(lkAttrs, lm)
				}

				statusCode := "STATUS_CODE_UNSET"
				statusMsg := ""
				if sp.Status != nil {
					statusCode = parseJSONStatusCode(sp.Status.Code)
					statusMsg = sp.Status.Message
				}

				out = append(out, ApmTraceSpanRow{
					Timestamp:          ts,
					TraceID:            tid,
					SpanID:             sid,
					ParentSpanID:       pid,
					TraceState:         firstNonEmpty(sp.TraceState, sp.TraceStateSnake),
					SpanName:           sp.Name,
					SpanKind:           parseJSONSpanKind(sp.Kind),
					ServiceName:        svcName,
					ResourceAttributes: resAttrs,
					ScopeName:          scopeName,
					ScopeVersion:       scopeVer,
					SpanAttributes:     spanAttrs,
					DurationNs:         dur,
					StatusCode:         statusCode,
					StatusMessage:      statusMsg,
					EventsTimestamp:    evTs,
					EventsName:         evNames,
					EventsAttributes:   evAttrs,
					LinksTraceID:       lkTrace,
					LinksSpanID:        lkSpan,
					LinksTraceState:    lkState,
					LinksAttributes:    lkAttrs,
				})
			}
		}
	}
	return out, nil
}

func normalizeOtlpJSONID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s)%2 == 0 {
		if decoded, err := hex.DecodeString(s); err == nil {
			return encodeHexSkipAllZero(decoded)
		}
	}
	if decoded, err := base64.StdEncoding.DecodeString(s); err == nil {
		return encodeHexSkipAllZero(decoded)
	}
	return ""
}

func parseFlexUint64(raw json.RawMessage) uint64 {
	if len(raw) == 0 {
		return 0
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		v, _ := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
		return v
	}
	var n uint64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	return 0
}

func parseJSONSpanKind(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "SPAN_KIND_UNSPECIFIED"
	}
	var n int32
	if err := json.Unmarshal(raw, &n); err == nil {
		return spanKindEnumName(n)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		up := strings.ToUpper(strings.TrimSpace(s))
		if strings.HasPrefix(up, "SPAN_KIND_") {
			return up
		}
		switch up {
		case "INTERNAL":
			return "SPAN_KIND_INTERNAL"
		case "SERVER":
			return "SPAN_KIND_SERVER"
		case "CLIENT":
			return "SPAN_KIND_CLIENT"
		case "PRODUCER":
			return "SPAN_KIND_PRODUCER"
		case "CONSUMER":
			return "SPAN_KIND_CONSUMER"
		}
	}
	return "SPAN_KIND_UNSPECIFIED"
}

func parseJSONStatusCode(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "STATUS_CODE_UNSET"
	}
	var n int32
	if err := json.Unmarshal(raw, &n); err == nil {
		return statusCodeEnumName(n)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		up := strings.ToUpper(strings.TrimSpace(s))
		if strings.HasPrefix(up, "STATUS_CODE_") {
			return up
		}
		switch up {
		case "OK":
			return "STATUS_CODE_OK"
		case "ERROR":
			return "STATUS_CODE_ERROR"
		}
	}
	return "STATUS_CODE_UNSET"
}

func parseJSONAnyValueToString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return strings.TrimSpace(string(raw))
	}
	for _, k := range []string{"stringValue", "string_value"} {
		if v, ok := m[k]; ok {
			var s string
			_ = json.Unmarshal(v, &s)
			return s
		}
	}
	for _, k := range []string{"boolValue", "bool_value"} {
		if v, ok := m[k]; ok {
			var b bool
			if json.Unmarshal(v, &b) == nil {
				return strconv.FormatBool(b)
			}
		}
	}
	for _, k := range []string{"intValue", "int_value"} {
		if v, ok := m[k]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil {
				return s
			}
			var i int64
			if json.Unmarshal(v, &i) == nil {
				return strconv.FormatInt(i, 10)
			}
		}
	}
	for _, k := range []string{"doubleValue", "double_value"} {
		if v, ok := m[k]; ok {
			var f float64
			if json.Unmarshal(v, &f) == nil {
				return strconv.FormatFloat(f, 'f', -1, 64)
			}
		}
	}
	for _, k := range []string{"bytesValue", "bytes_value"} {
		if v, ok := m[k]; ok {
			var s string
			_ = json.Unmarshal(v, &s)
			return s
		}
	}
	if v, ok := m["arrayValue"]; ok {
		return extractJSONArrayOrKVList(v, true)
	}
	if v, ok := m["array_value"]; ok {
		return extractJSONArrayOrKVList(v, true)
	}
	if v, ok := m["kvlistValue"]; ok {
		return extractJSONArrayOrKVList(v, false)
	}
	if v, ok := m["kvlist_value"]; ok {
		return extractJSONArrayOrKVList(v, false)
	}
	return ""
}

func extractJSONArrayOrKVList(raw json.RawMessage, isArray bool) string {
	var wrapper struct {
		Values []json.RawMessage `json:"values"`
	}
	if json.Unmarshal(raw, &wrapper) != nil {
		return string(raw)
	}
	if isArray {
		items := make([]string, 0, len(wrapper.Values))
		for _, item := range wrapper.Values {
			items = append(items, parseJSONAnyValueToString(item))
		}
		jb, _ := json.Marshal(items)
		return string(jb)
	}
	kvMap := make(map[string]string, len(wrapper.Values))
	for _, item := range wrapper.Values {
		var kv otlpJSONKeyValue
		if json.Unmarshal(item, &kv) == nil && kv.Key != "" {
			kvMap[kv.Key] = parseJSONAnyValueToString(kv.Value)
		}
	}
	jb, _ := json.Marshal(kvMap)
	return string(jb)
}

// --- 异步批量写入 ClickHouse 引擎 ---

type clusterTraceBuffer struct {
	spans []ApmTraceSpanRow
}

// ApmTraceIngester 原生 OTLP `/v1/traces` 接收器与按集群隔离的异步批量写盘引擎
type ApmTraceIngester struct {
	chResolver *ApmClickHouseResolver
	baseCfg    *config.ApmConfig
	batchLimit int
	flushEvery time.Duration

	mu      sync.Mutex
	buffers map[string]*clusterTraceBuffer
	stopCh  chan struct{}
	stopped bool
}

// NewApmTraceIngester 创建并启动 OTLP Trace 异步批量入库引擎
func NewApmTraceIngester(chResolver *ApmClickHouseResolver, baseCfg *config.ApmConfig) *ApmTraceIngester {
	ing := &ApmTraceIngester{
		chResolver: chResolver,
		baseCfg:    baseCfg,
		batchLimit: defaultTraceBatchRowLimit,
		flushEvery: defaultTraceBatchFlushTick,
		buffers:    make(map[string]*clusterTraceBuffer),
		stopCh:     make(chan struct{}),
	}
	go ing.flushLoop()
	return ing
}

func (ing *ApmTraceIngester) flushLoop() {
	ticker := time.NewTicker(ing.flushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ing.stopCh:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), defaultTraceFlushTimeout)
			_ = ing.FlushAll(ctx)
			cancel()
		}
	}
}

// Close 停止后台定时器并冲刷所有缓冲 Span（用于优雅停机）
func (ing *ApmTraceIngester) Close() {
	if ing == nil {
		return
	}
	ing.mu.Lock()
	if ing.stopped {
		ing.mu.Unlock()
		return
	}
	ing.stopped = true
	close(ing.stopCh)
	ing.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTraceFlushTimeout)
	defer cancel()
	_ = ing.FlushAll(ctx)
}

// Ingest 解析并缓存一批上报的 OTLP Trace Span（达到批次阈值立即带超时刷盘）
func (ing *ApmTraceIngester) Ingest(ctx context.Context, cluster, contentType, fallbackServiceName string, rawBody []byte) (int, error) {
	if ing == nil {
		return 0, errors.New("APM Trace Ingester 未初始化")
	}
	spans, err := ParseOtlpTracesPayload(rawBody, contentType, fallbackServiceName)
	if err != nil {
		return 0, err
	}
	if len(spans) == 0 {
		return 0, nil
	}

	cls := normalizeClusterKey(cluster)

	ing.mu.Lock()
	buf := ing.buffers[cls]
	if buf == nil {
		buf = &clusterTraceBuffer{}
		ing.buffers[cls] = buf
	}
	buf.spans = append(buf.spans, spans...)
	if len(buf.spans) > maxBufferedSpansPerCluster {
		// 硬上限裁剪最旧条目防止 ClickHouse 长时间不可用时堆积 OOM
		buf.spans = append([]ApmTraceSpanRow(nil), buf.spans[len(buf.spans)-maxBufferedSpansPerCluster:]...)
	}
	shouldFlush := len(buf.spans) >= ing.batchLimit
	ing.mu.Unlock()

	if shouldFlush {
		fCtx := ctx
		var cancel context.CancelFunc
		if _, hasDeadline := fCtx.Deadline(); !hasDeadline {
			fCtx, cancel = context.WithTimeout(fCtx, defaultTraceFlushTimeout)
			defer cancel()
		}
		if fErr := ing.FlushCluster(fCtx, cls); fErr != nil {
			return len(spans), fErr
		}
	}
	return len(spans), nil
}

// FlushAll 冲刷所有集群的待写入 OTLP Span 批次
func (ing *ApmTraceIngester) FlushAll(ctx context.Context) error {
	if ing == nil {
		return nil
	}
	ing.mu.Lock()
	clusters := make([]string, 0, len(ing.buffers))
	for cls, b := range ing.buffers {
		if b != nil && len(b.spans) > 0 {
			clusters = append(clusters, cls)
		}
	}
	ing.mu.Unlock()

	var firstErr error
	for _, cls := range clusters {
		if err := ing.FlushCluster(ctx, cls); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// FlushCluster 将指定集群缓冲中的 OTLP Span 批量写入 ClickHouse `otel_traces` / `otel_traces_distributed`
func (ing *ApmTraceIngester) FlushCluster(ctx context.Context, cluster string) error {
	if ing == nil || ing.chResolver == nil {
		return nil
	}
	cls := normalizeClusterKey(cluster)

	ing.mu.Lock()
	buf := ing.buffers[cls]
	if buf == nil || len(buf.spans) == 0 {
		ing.mu.Unlock()
		return nil
	}
	spans := buf.spans
	ing.buffers[cls] = &clusterTraceBuffer{}
	ing.mu.Unlock()

	fCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := fCtx.Deadline(); !hasDeadline {
		fCtx, cancel = context.WithTimeout(fCtx, defaultTraceFlushTimeout)
		defer cancel()
	}

	requeueOnFailure := func() {
		ing.mu.Lock()
		defer ing.mu.Unlock()
		cur := ing.buffers[cls]
		if cur == nil {
			cur = &clusterTraceBuffer{}
			ing.buffers[cls] = cur
		}
		merged := make([]ApmTraceSpanRow, 0, len(spans)+len(cur.spans))
		merged = append(merged, spans...)
		merged = append(merged, cur.spans...)
		if len(merged) > maxBufferedSpansPerCluster {
			merged = merged[len(merged)-maxBufferedSpansPerCluster:]
		}
		cur.spans = merged
	}

	chClient, err := ing.chResolver.Resolve(fCtx, cls)
	if err != nil {
		requeueOnFailure()
		logger.Warn(fmt.Sprintf("Flush OTLP traces 获取集群 %s ClickHouse 失败: %v", cls, err))
		return err
	}

	qInsert := fmt.Sprintf(
		"INSERT INTO %s (Timestamp, TraceId, SpanId, ParentSpanId, TraceState, SpanName, SpanKind, ServiceName, ResourceAttributes, ScopeName, ScopeVersion, SpanAttributes, Duration, StatusCode, StatusMessage, `Events.Timestamp`, `Events.Name`, `Events.Attributes`, `Links.TraceId`, `Links.SpanId`, `Links.TraceState`, `Links.Attributes`)",
		chClient.WriteTable("otel_traces"),
	)
	batch, bErr := chClient.Conn.PrepareBatch(fCtx, qInsert)
	if bErr != nil {
		requeueOnFailure()
		return fmt.Errorf("PrepareBatch otel_traces 失败: %w", bErr)
	}

	for _, sp := range spans {
		var durVal any = sp.DurationNs
		if chClient.TracesDurationInt64 {
			if sp.DurationNs > math.MaxInt64 {
				durVal = int64(math.MaxInt64)
			} else {
				durVal = int64(sp.DurationNs)
			}
		}
		if aErr := batch.Append(
			sp.Timestamp,
			sp.TraceID,
			sp.SpanID,
			sp.ParentSpanID,
			sp.TraceState,
			sp.SpanName,
			sp.SpanKind,
			sp.ServiceName,
			sp.ResourceAttributes,
			sp.ScopeName,
			sp.ScopeVersion,
			sp.SpanAttributes,
			durVal,
			sp.StatusCode,
			sp.StatusMessage,
			sp.EventsTimestamp,
			sp.EventsName,
			sp.EventsAttributes,
			sp.LinksTraceID,
			sp.LinksSpanID,
			sp.LinksTraceState,
			sp.LinksAttributes,
		); aErr != nil {
			_ = batch.Abort()
			return fmt.Errorf("Append otel_traces 失败: %w", aErr)
		}
	}

	if sErr := batch.Send(); sErr != nil {
		requeueOnFailure()
		return fmt.Errorf("Send otel_traces 失败: %w", sErr)
	}
	return nil
}

// GinTraceIngestHandler 用于集群内部 `:19191/v1/traces` 的零摩擦 OTLP HTTP/protobuf & JSON 接收端点
func GinTraceIngestHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		handleTraceIngestHTTP(c, false)
	}
}

// GinAuthenticatedTraceIngestHandler 用于主端口 `:19090/api/v1/traces` 的受令牌保护跨集群 OTLP 接收入口
func GinAuthenticatedTraceIngestHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		handleTraceIngestHTTP(c, true)
	}
}

func handleTraceIngestHTTP(c *gin.Context, requireAuthOnPublicPort bool) {
	apmSvcMu.RLock()
	svc := ApmSvc
	apmSvcMu.RUnlock()
	if svc == nil || svc.traceIngester == nil {
		c.String(http.StatusServiceUnavailable, "APM trace ingester not initialized")
		return
	}

	var configuredToken string
	if svc.baseCfg != nil {
		configuredToken = strings.TrimSpace(svc.baseCfg.CollectorToken)
	}
	gotToken := extractCollectorTokenFromReq(c)

	if configuredToken != "" {
		if !constantTimeEquals(gotToken, configuredToken) && !constantTimeEquals(gotToken, config.AdminToken) {
			c.JSON(http.StatusUnauthorized, gin.H{"msg": "无效的 OTLP 采集令牌", "data": nil})
			return
		}
	} else if requireAuthOnPublicPort {
		if !constantTimeEquals(gotToken, config.AdminToken) {
			c.JSON(http.StatusUnauthorized, gin.H{"msg": "主端口跨集群上报需配置 collector_token 或携带管理员令牌", "data": nil})
			return
		}
	}

	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxTraceBodyBytes+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "读取 OTLP traces 请求体失败: " + err.Error(), "data": nil})
		return
	}
	if len(raw) > maxTraceBodyBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "OTLP traces 请求体超过 32 MiB 限制", "data": nil})
		return
	}

	cluster := strings.TrimSpace(c.Query("cluster"))
	if cluster == "" {
		cluster = strings.TrimSpace(c.GetHeader("X-Kubea-Cluster"))
	}
	fallbackService := firstNonEmpty(strings.TrimSpace(c.Query("service.name")), strings.TrimSpace(c.Query("service")))
	contentType := c.GetHeader("Content-Type")

	if _, err := svc.traceIngester.Ingest(c.Request.Context(), cluster, contentType, fallbackService, raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}

	// 严格遵守 OTLP/HTTP 规范：Protobuf 请求返回空的 ExportTraceServiceResponse 二进制体，
	// 防止 OpenTelemetry Java Agent / Go SDK 对响应执行 proto.Unmarshal 时因收到 JSON 文本而报错。
	if strings.Contains(strings.ToLower(contentType), "json") {
		c.Data(http.StatusOK, "application/json", []byte("{}"))
		return
	}
	c.Data(http.StatusOK, "application/x-protobuf", []byte{})
}
