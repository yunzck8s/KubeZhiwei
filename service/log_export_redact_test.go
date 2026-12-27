package service

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"
)

func TestLogExportRedactBeforeSerialization(t *testing.T) {
	entry := &UnifiedLogEntry{
		Message: "quoted \"value\", first line\nAuthorization: Bearer secret-example",
		Fields:  map[string]string{"password": "hidden-data", "context": "token=sensitive-data"},
	}
	for _, format := range []string{"jsonl", "csv", "log", "txt"} {
		var out bytes.Buffer
		bw := bufio.NewWriter(&out)
		f := newLogExportFormatter(bw, format, nil)
		f.redact = true
		if err := f.WriteHeader(); err != nil {
			t.Fatal(err)
		}
		if err := f.WriteEntry(entry); err != nil {
			t.Fatal(err)
		}
		if err := f.WriteFooter(1, 10, false, nil); err != nil {
			t.Fatal(err)
		}
		if err := bw.Flush(); err != nil {
			t.Fatal(err)
		}
		data := out.String()
		if !strings.Contains(data, "first line") || strings.Contains(data, "secret-example") ||
			strings.Contains(data, "hidden-data") || strings.Contains(data, "sensitive-data") {
			t.Fatalf("bad %s redaction: %s", format, data)
		}
		if format == "jsonl" && !json.Valid(out.Bytes()) {
			t.Fatalf("invalid jsonl: %s", data)
		}
		if format == "csv" {
			if rows, err := csv.NewReader(&out).ReadAll(); err != nil || len(rows) != 2 {
				t.Fatalf("invalid CSV %v: %s", err, data)
			}
		}
	}
	if entry.Fields["password"] != "hidden-data" || !strings.Contains(entry.Message, "secret-example") {
		t.Fatal("mutated source")
	}
}
