package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type externalToolDefinition struct {
	Description string `json:"description"`
	InputSchema any    `json:"inputSchema"`
	Name        string `json:"name"`
}

type externalTransportPool struct {
	revision  int64
	transport *http.Transport
}

// Only TCP connections are shared. Credentials, MCP sessions and request headers are scoped to one operation.
func (s *AgentExternalMCPService) transportFor(rec store.AgentExternalMCPServerRecord) *http.Transport {
	for {
		current, loaded := s.transports.Load(rec.ID)
		if loaded && current.(*externalTransportPool).revision == rec.Revision {
			return current.(*externalTransportPool).transport
		}
		t := newExternalSafeHTTPTransport(maxExternalMCPInvokeTimeout)
		t.IdleConnTimeout = time.Duration(rec.IdleTimeoutSec) * time.Second
		t.MaxIdleConnsPerHost = 4
		next := &externalTransportPool{rec.Revision, t}
		if !loaded {
			if _, exists := s.transports.LoadOrStore(rec.ID, next); !exists {
				return t
			}
		} else if s.transports.CompareAndSwap(rec.ID, current, next) {
			current.(*externalTransportPool).transport.CloseIdleConnections()
			return t
		}
	}
}

type externalGatewayTransport struct {
	base               *http.Transport
	target             *url.URL
	authHeader, secret string
}

type boundedExternalBody struct {
	io.Reader
	io.Closer
}

func (t *externalGatewayTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	// Also applies to endpoint events sent by an SSE server and every redirect.
	if r.URL == nil || r.URL.User != nil || !strings.EqualFold(r.URL.Scheme, t.target.Scheme) ||
		normalizeHostPortForScheme(r.URL.Host, r.URL.Scheme) != normalizeHostPortForScheme(t.target.Host, t.target.Scheme) {
		return nil, errAgentRedirectBlocked
	}
	out := r.Clone(r.Context())
	stripKubeaOutboundHeaders(out.Header)
	out.Header.Del("Cookie")
	if t.secret != "" {
		out.Header.Set(t.authHeader, t.secret)
	}
	resp, err := t.base.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	// Allow bounded JSON-RPC envelope overhead, then cap the projected tool result separately.
	resp.Body = boundedExternalBody{io.LimitReader(resp.Body, maxExternalMCPResponseBytes+(64<<10)), resp.Body}
	return resp, nil
}

func (s *AgentExternalMCPService) connectExternal(ctx context.Context, rec store.AgentExternalMCPServerRecord) (*mcp.ClientSession, error) {
	target, err := validateExternalEndpointURL(rec.EndpointURL)
	if err != nil {
		return nil, ErrExternalMCPForbidden
	}
	secret, err := s.decryptAuthSecret(rec.AuthSecretEnc)
	if err != nil {
		return nil, ErrExternalMCPGateway
	}
	header, err := validateExternalMCPAuthHeaderName(rec.AuthHeaderName)
	if err != nil {
		return nil, ErrExternalMCPForbidden
	}
	client := &http.Client{
		Transport: &externalGatewayTransport{s.transportFor(rec), target, header, secret},
		Timeout:   maxExternalMCPInvokeTimeout,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errAgentRedirectBlocked
			}
			return nil
		},
	}
	var transport mcp.Transport
	switch rec.Transport {
	case ExternalMCPTransportStreamableHTTP:
		transport = &mcp.StreamableClientTransport{Endpoint: target.String(), HTTPClient: client, MaxRetries: -1, DisableStandaloneSSE: true}
	case ExternalMCPTransportSSE:
		transport = &mcp.SSEClientTransport{Endpoint: target.String(), HTTPClient: client}
	default:
		return nil, ErrExternalMCPForbidden
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "kubea", Version: "1"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		if errors.Is(err, errAgentRedirectBlocked) || errors.Is(err, errAgentSSRFBlocked) {
			return nil, ErrExternalMCPForbidden
		}
		return nil, fmt.Errorf("%w: 外部 MCP 初始化失败", ErrExternalMCPGateway)
	}
	return session, nil
}

func readExternalTools(ctx context.Context, session *mcp.ClientSession) ([]externalToolDefinition, string, error) {
	tools := make([]externalToolDefinition, 0)
	seen := make(map[string]bool)
	params := &mcp.ListToolsParams{}
	for page := 0; page < 16; page++ {
		result, err := session.ListTools(ctx, params)
		if err != nil {
			return nil, "", ErrExternalMCPGateway
		}
		for _, t := range result.Tools {
			if t == nil || t.Name == "" || seen[t.Name] || len(tools) >= 256 {
				return nil, "", ErrExternalMCPGateway
			}
			seen[t.Name] = true
			tools = append(tools, externalToolDefinition{t.Description, t.InputSchema, t.Name})
		}
		if result.NextCursor == "" {
			sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
			raw, err := json.Marshal(tools)
			if err != nil || len(raw) > maxExternalMCPResponseBytes {
				return nil, "", ErrExternalMCPGateway
			}
			sum := sha256.Sum256(raw)
			return tools, hex.EncodeToString(sum[:]), nil
		}
		params.Cursor = result.NextCursor
	}
	return nil, "", ErrExternalMCPGateway
}

func (s *AgentExternalMCPService) discoverExternalTools(ctx context.Context, entries []ExternalMCPCatalogEntry, rows []store.AgentExternalMCPServerRecord) {
	byID := make(map[string]store.AgentExternalMCPServerRecord, len(rows))
	for _, rec := range rows {
		byID[rec.ID] = rec
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i := range entries {
		entry := &entries[i]
		entry.Tools = []externalToolDefinition{}
		select {
		case <-ctx.Done():
			continue
		case slots <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-slots }()
			session, err := s.connectExternal(ctx, byID[entry.ID])
			if err != nil {
				entry.HealthStatus = "unavailable"
				return
			}
			defer session.Close()
			tools, sha, err := readExternalTools(ctx, session)
			if err != nil {
				entry.HealthStatus = "unavailable"
				return
			}
			entry.Tools, entry.ObservedCatalogSchemaSHA256 = tools, sha
			if sha != entry.CatalogSchemaSHA256 {
				entry.ApprovedReadonlyTools = []string{}
			}
		})
	}
	wg.Wait()
}

func (s *AgentExternalMCPService) callExternalTool(ctx context.Context, rec store.AgentExternalMCPServerRecord, req ExternalMCPInvokeRequest) (*ExternalMCPInvokeResponse, error) {
	timeout := defaultExternalMCPTimeout
	if req.TimeoutMs > 0 {
		timeout = time.Duration(min(req.TimeoutMs, int(maxExternalMCPInvokeTimeout/time.Millisecond))) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	session, err := s.connectExternal(ctx, rec)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	tools, sha, err := readExternalTools(ctx, session)
	if err != nil {
		return nil, err
	}
	if sha != req.ObservedCatalogSchemaSHA256 {
		return nil, fmt.Errorf("%w: 外部工具目录已变化，请重新发现并审批", ErrExternalMCPForbidden)
	}
	found := false
	for _, tool := range tools {
		if tool.Name == req.ToolName {
			found = true
			break
		}
	}
	if !found {
		return nil, ErrExternalMCPForbidden
	}
	current, err := s.getRecord(ctx, rec.ID)
	if err != nil || !current.Enabled || current.Revision != rec.Revision || !s.isPluginEnabled(ctx, AgentPluginIDExternalMCP) {
		return nil, ErrExternalMCPForbidden
	}
	args := map[string]any{}
	if len(req.Arguments) > 0 && json.Unmarshal(req.Arguments, &args) != nil {
		return nil, ErrExternalMCPValidation
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: req.ToolName, Arguments: args})
	if err != nil {
		return nil, ErrExternalMCPGateway
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, ErrExternalMCPGateway
	}
	out := &ExternalMCPInvokeResponse{ServerID: rec.ID, ToolName: req.ToolName, StatusCode: http.StatusOK,
		ContentType: "application/json", IsError: result.IsError}
	if len(raw) > maxExternalMCPResponseBytes {
		out.Truncated = true
		out.RawText, _ = TruncateUTF8Bytes(SanitizeAuditText(string(raw)), maxExternalMCPResponseBytes)
	} else {
		out.Result = raw
	}
	return out, nil
}
