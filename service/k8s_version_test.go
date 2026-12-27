package service

import "testing"

func TestParseMajorMinor(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"v1.30.5", "1.30", false},
		{"1.24.17+k3s1", "1.24", false},
		{"v1.35.0-rc.1", "1.35", false},
		{"v1.24.0", "1.24", false},
		{"  v1.30.1  ", "1.30", false},
		{"", "", true},
		{"invalid", "", true},
		{"v", "", true},
	}

	for _, tt := range tests {
		got, err := ParseMajorMinor(tt.in)
		if tt.wantErr {
			if err == nil {
				t.Errorf("ParseMajorMinor(%q) expected error, got %q", tt.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseMajorMinor(%q) unexpected error: %v", tt.in, err)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseMajorMinor(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestParseBackendType(t *testing.T) {
	if _, err := ParseBackendType("loki_standalone"); err != nil {
		t.Fatalf("ParseBackendType(loki_standalone) error = %v", err)
	}
	if _, err := ParseBackendType("VLOG_CLUSTER"); err != nil {
		t.Fatalf("ParseBackendType(VLOG_CLUSTER) error = %v", err)
	}
	if _, err := ParseBackendType("unknown"); err == nil {
		t.Fatal("ParseBackendType(unknown) expected error")
	}
}
