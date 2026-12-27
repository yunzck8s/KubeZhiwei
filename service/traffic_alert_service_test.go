package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/prometheus/alertmanager/template"
)

type trafficDetailTestConn struct {
	driver.Conn
	cancelTerm  context.CancelFunc
	detailCalls int
}

func (c *trafficDetailTestConn) Query(ctx context.Context, query string, _ ...any) (driver.Rows, error) {
	if strings.Contains(query, "GROUP BY domain, top_path") {
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", "/export", uint64(150), float64(30), float64(100), int32(32), int32(5000), uint64(0), uint64(10)},
			{"api.example.com", "/download", uint64(100), float64(15), float64(80), int32(28), int32(4500), uint64(0), uint64(8)},
		}}, nil
	}
	c.detailCalls++
	if c.cancelTerm != nil {
		c.cancelTerm()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

type trafficAlertRoundTripper func(*http.Request) (*http.Response, error)

func (f trafficAlertRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestTrafficAlertDeliveryAfterDetailTimeout(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cancelTerm bool
		wantAlerts int
	}{
		{name: "detail timeout preserves both aggregates", wantAlerts: 2},
		{name: "term cancellation skips cycle", cancelTerm: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				conn := &trafficDetailTestConn{}
				if tc.cancelTerm {
					conn.cancelTerm = cancel
				}
				oldPipe, oldStore, oldClient := AlertPipe, NotifyStore, alertHTTPClient
				pipe := newTestPipeline(t, time.Hour, nil)
				AlertPipe, NotifyStore = pipe, nil
				defer func() { AlertPipe, NotifyStore, alertHTTPClient = oldPipe, oldStore, oldClient }()
				var deliveries []string
				alertHTTPClient = &http.Client{Transport: trafficAlertRoundTripper(func(req *http.Request) (*http.Response, error) {
					defer req.Body.Close()
					body, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					deliveries = append(deliveries, string(body))
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				})}

				cfg := &config.AppConfig{}
				notifiers := map[string][]string{"feishu": {"https://alerts.example.test/traffic"}}
				svc := NewTrafficAlertService(&ClickHouseService{conn: conn, config: cfg}, cfg, notifiers, nil)
				svc.checkAndAlert(ctx)

				if conn.detailCalls != 1 {
					t.Errorf("detail queries = %d, want one before shared detail budget ends", conn.detailCalls)
				}
				if tc.cancelTerm {
					if len(deliveries) != 0 {
						t.Fatalf("cancelled term delivered %d notifications", len(deliveries))
					}
				} else if len(deliveries) != 1 || !strings.Contains(deliveries[0], "/export") || !strings.Contains(deliveries[0], "/download") {
					t.Fatalf("expected one notification containing both aggregates, got %v", deliveries)
				}
				alerts := pipe.ActiveAlerts()
				if len(alerts) != tc.wantAlerts {
					t.Fatalf("active traffic alerts = %d, want %d", len(alerts), tc.wantAlerts)
				}
				for _, alert := range alerts {
					if strings.Contains(alert.Annotations["description"], "最近的大请求示例") {
						t.Error("aggregate-only alert unexpectedly has detail examples")
					}
				}
			})
		})
	}
}

func TestTrafficAlertDeliveryCancelsDirectRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	oldPipe, oldStore, oldClient := AlertPipe, NotifyStore, alertHTTPClient
	AlertPipe, NotifyStore = nil, nil
	defer func() { AlertPipe, NotifyStore, alertHTTPClient = oldPipe, oldStore, oldClient }()
	var requestErr error
	alertHTTPClient = &http.Client{Transport: trafficAlertRoundTripper(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		cancel()
		requestErr = req.Context().Err()
		if requestErr != nil {
			return nil, requestErr
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	cfg := &config.AppConfig{}
	svc := NewTrafficAlertService(nil, cfg, map[string][]string{"feishu": {"https://alerts.example.test/traffic"}}, nil)
	alert := svc.createTrafficAlert(TrafficStats{Domain: "api.example.com", TopPath: "/export"}, nil)
	svc.processAndDeliverCycle(ctx, []template.Alert{alert})
	if requestErr != context.Canceled {
		t.Fatalf("direct webhook request did not inherit term cancellation: %v", requestErr)
	}
}
