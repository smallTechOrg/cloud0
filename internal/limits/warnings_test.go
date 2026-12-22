package limits

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestShouldAlert(t *testing.T) {
	cases := []struct {
		stored, month, level string
		want                 bool
	}{
		{"", "2026-12", LevelNear, true},
		{"2026-12:near", "2026-12", LevelNear, false},
		{"2026-12:near", "2026-12", LevelOver, true}, // escalation
		{"2026-12:over", "2026-12", LevelOver, false},
		{"2026-12:over", "2026-12", LevelNear, false},
		{"2026-11:over", "2026-12", LevelNear, true}, // new month
		{"garbage", "2026-12", LevelOver, true},
	}
	for _, c := range cases {
		if got := ShouldAlert(c.stored, c.month, c.level); got != c.want {
			t.Errorf("ShouldAlert(%q,%q,%q) = %v, want %v", c.stored, c.month, c.level, got, c.want)
		}
	}
}

func TestNewWarningMessages(t *testing.T) {
	billed := 1507.48
	over := NewWarning("sku/CA14", "Cloud Monitoring", "Monitoring Uptime Checks", "count", "2026-12", "catalog",
		Status{Used: 1071060, Projected: 1509221, Allowance: 1000000, Pct: 150.92, Level: LevelOver}, 80, &billed, "INR")
	if over.Event != WarningEvent || over.UsedPct != 107.1 || over.Pct != 150.9 {
		t.Errorf("over = %+v", over)
	}
	want := "Cloud Monitoring · Monitoring Uptime Checks: free tier used up in 2026-12 — 1,071,060 of 1,000,000 count (107%); usage beyond it is billed; projected 1,509,221 by month end; billed so far 1,507.48 INR"
	if over.Message != want {
		t.Errorf("over message =\n%q\nwant\n%q", over.Message, want)
	}

	used := NewWarning("logging_gb", "Cloud Logging", "Log ingestion", "GB", "2026-12", "allowance",
		Status{Used: 42, Projected: 60, Allowance: 50, Pct: 120, Level: LevelOver}, 80, nil, "")
	if !strings.HasPrefix(used.Message, "Cloud Logging · Log ingestion: 84% of the 50 GB free tier used in 2026-12 (42); projected 60 by month end (120%)") {
		t.Errorf("used message = %q", used.Message)
	}

	proj := NewWarning("logging_gb", "Cloud Logging", "Log ingestion", "GB", "2026-12", "allowance",
		Status{Used: 10.5, Projected: 45, Allowance: 50, Pct: 90, Level: LevelNear}, 80, nil, "")
	if proj.Message != "Cloud Logging · Log ingestion: on course to use 90% of the 50 GB free tier in 2026-12 (10.5 used so far, 21%)" {
		t.Errorf("projected message = %q", proj.Message)
	}
}

func TestWriteWarningLines(t *testing.T) {
	var b bytes.Buffer
	ws := []Warning{{Message: "m1", Event: WarningEvent, LimitID: "a"}, {Message: "m2", Event: WarningEvent, LimitID: "b"}}
	if err := WriteWarningLines(&b, ws); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatal(err)
	}
	if m["severity"] != "WARNING" || m["cloud0_event"] != "limit_warning" || m["limit_id"] != "a" || m["message"] != "m1" {
		t.Errorf("line = %v", m)
	}
}

func TestQuantity(t *testing.T) {
	for v, want := range map[float64]string{0: "0", 1000000: "1,000,000", 1507.481: "1,507.48", 0.5: "0.5", -1234.5: "-1,234.5", 999: "999"} {
		if got := Quantity(v); got != want {
			t.Errorf("Quantity(%v) = %q, want %q", v, got, want)
		}
	}
}
