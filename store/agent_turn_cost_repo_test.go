package store

import (
	"context"
	"database/sql/driver"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

// textArrayConverter 让 sqlmock 接受 pgx 原生支持的 []string 参数。
type textArrayConverter struct{}

func (textArrayConverter) ConvertValue(v any) (driver.Value, error) {
	if s, ok := v.([]string); ok {
		return s, nil
	}
	return driver.DefaultParameterConverter.ConvertValue(v)
}

func TestListSessionTurnCostsAttachesRoleUsageAndDuration(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.ValueConverterOption(textArrayConverter{}))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewPostgresAgentQuotaRepo(NewPostgresStoreFromDB(db, 5*time.Second))

	mock.ExpectQuery(regexp.QuoteMeta(`WITH totals AS (`)).
		WithArgs("s1", agentUsageFXRateUSDTOCNY, MaxSessionTurnCosts).
		WillReturnRows(sqlmock.NewRows([]string{"turn_id", "steps", "usd", "unpriced", "write_failed", "incomplete"}).
			AddRow("t1", 13, 0.0435, false, false, false))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM agent_usage_ledger WHERE session_id=$1 AND turn_id = ANY($2::text[])`)).
		WithArgs("s1", []string{"t1"}).
		WillReturnRows(sqlmock.NewRows([]string{"turn_id", "role", "cost_currency", "priced", "amount", "steps", "in", "out", "cr", "cw"}).
			AddRow("t1", "main", "CNY", true, 0.191, 6, 30000, 3700, 54000, 0).
			AddRow("t1", "subagent", "CNY", true, 0.12, 6, 20000, 2000, 0, 0).
			AddRow("t1", "subagent", "CNY", true, 0.0, 1, 10, 1, 0, 0))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT turn_id, duration_ms FROM agent_turn_durations`)).
		WithArgs("s1", []string{"t1"}).
		WillReturnRows(sqlmock.NewRows([]string{"turn_id", "duration_ms"}).AddRow("t1", int64(48000)))

	costs, err := repo.ListSessionTurnCosts(context.Background(), "s1")
	if err != nil || len(costs) != 1 {
		t.Fatalf("costs=%+v err=%v", costs, err)
	}
	c := costs[0]
	if c.DurationMs != 48000 || c.UsageBreakdown == nil {
		t.Fatalf("duration/breakdown missing: %+v", c)
	}
	main, sub := c.UsageBreakdown.Main, c.UsageBreakdown.Subagent
	if main.Steps != 6 || main.PricedSteps != 6 || main.CostsByCurrency["CNY"] != 0.191 || main.InputTokens != 30000 || main.CacheReadTokens != 54000 {
		t.Fatalf("main=%+v", main)
	}
	if sub.Steps != 7 || sub.FreeSteps != 1 || sub.CostsByCurrency["CNY"] != 0.12 {
		t.Fatalf("subagent=%+v", sub)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRecordTurnDurationUpserts(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewPostgresAgentQuotaRepo(NewPostgresStoreFromDB(db, 5*time.Second))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO agent_turn_durations (session_id, turn_id, duration_ms) VALUES ($1,$2,$3)`)).
		WithArgs("s1", "t1", int64(48000)).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.RecordTurnDuration(context.Background(), "s1", "t1", 48000); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordTurnDuration(context.Background(), "s1", "t1", 0); err == nil {
		t.Fatal("zero duration must be rejected")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
