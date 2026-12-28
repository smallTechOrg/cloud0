package alertlog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNew_OneItemUsesItsSentence(t *testing.T) {
	l := New(KindSpendNew, "New spend", []Item{{Short: "s", Long: "Spend on X started"}}, []int{1})
	if l.Severity != "WARNING" || l.Event != Event || l.Kind != KindSpendNew || l.Count != 1 ||
		l.Message != "Spend on X started" || l.Details != "- Spend on X started" {
		t.Errorf("line = %+v", l)
	}
}

func TestNew_ManyItemsSummariseAndFit(t *testing.T) {
	var items []Item
	for i := 0; i < 40; i++ {
		items = append(items, Item{Short: fmt.Sprintf("Service %02d +%d%%", i, 100+i), Long: fmt.Sprintf("Spend on Service %02d rose %d%%: %s", i, 100+i, strings.Repeat("x", 60))})
	}
	l := New(KindSpendMonth, "Spend up month-to-date", items, nil)
	if !strings.HasPrefix(l.Message, "Spend up month-to-date (40): Service 00 +100%; Service 01 +101%") || len(l.Message) > MaxMessage {
		t.Errorf("message (%d bytes) = %q", len(l.Message), l.Message)
	}
	shown := strings.Count(l.Message, "Service ")
	if !strings.HasSuffix(l.Message, fmt.Sprintf("; +%d more", 40-shown)) {
		t.Errorf("message must count the rest: %q", l.Message)
	}
	if len(l.Details) > MaxDetails || !strings.HasPrefix(l.Details, "- Spend on Service 00") {
		t.Errorf("details (%d bytes) = %q", len(l.Details), l.Details)
	}
	bullets := strings.Count(l.Details, "- Spend on")
	if !strings.Contains(l.Details, fmt.Sprintf("\n- and %d more: every item is in the log entry", 40-bullets)) {
		t.Errorf("details must count the rest: %q", l.Details)
	}
}

func TestNew_EverythingFitsWithoutMore(t *testing.T) {
	l := New(KindFreeTierOver, "Free tier used up", []Item{{"a 1%", "A long"}, {"b 2%", "B long"}}, nil)
	if l.Message != "Free tier used up (2): a 1%; b 2%" || l.Details != "- A long\n- B long" {
		t.Errorf("line = %+v", l)
	}
}

func TestNew_OverlongSingleItemIsCutOnARune(t *testing.T) {
	long := strings.Repeat("é", 400) // 800 bytes
	l := New(KindFreeTierNear, "t", []Item{{Short: long, Long: long}}, nil)
	if len(l.Message) > MaxMessage || !utf8.ValidString(l.Message) || !strings.HasSuffix(l.Message, "…") {
		t.Errorf("message (%d bytes) = %q", len(l.Message), l.Message)
	}
	l = New(KindFreeTierNear, "t", []Item{{Short: long, Long: long}, {Short: "b", Long: "b"}}, nil)
	if len(l.Message) > MaxMessage || !utf8.ValidString(l.Message) || !strings.HasSuffix(l.Message, "; +1 more") {
		t.Errorf("message (%d bytes) = %q", len(l.Message), l.Message)
	}
	big := strings.Repeat("é", 1000)
	l = New(KindFreeTierNear, "t", []Item{{Short: "a", Long: big}, {Short: "b", Long: "b"}}, nil)
	if len(l.Details) > MaxDetails || !utf8.ValidString(l.Details) || !strings.HasSuffix(l.Details, "- and 1 more: every item is in the log entry (jsonPayload.items) and in cloud0") {
		t.Errorf("details (%d bytes) = %q", len(l.Details), l.Details)
	}
}

func TestWrite(t *testing.T) {
	var b bytes.Buffer
	l := New(KindSpendDay, "Spend up day-on-day", []Item{{Short: "s", Long: "m"}}, []map[string]int{{"current": 1}})
	if err := Write(&b, l, l); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	want := `{"severity":"WARNING","cloud0_event":"cloud0_alert","kind":"spend_day","count":1,"message":"m","details":"- m","items":[{"current":1}]}`
	if lines[0] != want {
		t.Errorf("line = %s\nwant  %s", lines[0], want)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &m); err != nil {
		t.Fatal(err)
	}
}
