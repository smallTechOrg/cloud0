// Package alertlog writes the log lines cloud0's alerting policies match:
// at most one line per kind of alert per run, listing every item that is new
// in that run.
//
// One line per kind, not one per finding: a log-based alerting policy opens
// at most 2 incidents a minute and 20 a day, so the 14 free-tier lines of
// 2026-12-23, written in the same second, became 2 emails and 12 were never
// sent. A single line per kind is always one incident and one email, and the
// email lists everything.
package alertlog

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Event is the cloud0_event value of every alert line, so a policy matches
// jsonPayload.cloud0_event="cloud0_alert" AND jsonPayload.kind="<kind>".
const Event = "cloud0_alert"

// The kinds of alert line, one alerting policy each.
const (
	KindSpendDay     = "spend_day"
	KindSpendWeek    = "spend_week"
	KindSpendMonth   = "spend_month"
	KindSpendNew     = "spend_new"
	KindFreeTierNear = "free_tier_near"
	KindFreeTierOver = "free_tier_over"
)

// Field sizes. The message is the email subject ("[cloud0] " + message),
// which Monitoring cuts at 255 bytes after expansion. The details are an
// extracted label in the email body; label values are kept short of 1 KiB.
const (
	MaxMessage = 240
	MaxDetails = 1000
)

// Item is one finding in a line: Short is its clause in the subject, Long its
// bullet in the body.
type Item struct {
	Short string
	Long  string
}

// Line is one alert log line. Items carries the findings (every number) as
// structured JSON; Message and Details are their text.
type Line struct {
	Severity string `json:"severity"`
	Event    string `json:"cloud0_event"`
	Kind     string `json:"kind"`
	Count    int    `json:"count"`
	Message  string `json:"message"`
	Details  string `json:"details"`
	Items    any    `json:"items"`
}

// New builds the line for items (at least one). With one item the message is
// its long text; with more it is "title (n): short; short; +k more".
func New(kind, title string, items []Item, payload any) Line {
	l := Line{Severity: "WARNING", Event: Event, Kind: kind, Count: len(items), Items: payload}
	if len(items) == 1 {
		l.Message = truncate(items[0].Long, MaxMessage)
	} else {
		l.Message = summary(title, items)
	}
	l.Details = details(items)
	return l
}

func summary(title string, items []Item) string {
	head := fmt.Sprintf("%s (%d): ", title, len(items))
	var b strings.Builder
	b.WriteString(head)
	for i, it := range items {
		sep := ""
		if i > 0 {
			sep = "; "
		}
		rest := len(items) - i - 1
		more := ""
		if rest > 0 {
			more = fmt.Sprintf("; +%d more", rest)
		}
		if b.Len()+len(sep)+len(it.Short)+len(more) > MaxMessage {
			if i == 0 {
				return truncate(head+it.Short, MaxMessage-len(more)) + more
			}
			b.WriteString(fmt.Sprintf("; +%d more", len(items)-i))
			return b.String()
		}
		b.WriteString(sep + it.Short)
	}
	return b.String()
}

// details is one "- long" bullet per item, as many as fit in MaxDetails,
// then "- and k more ..." for the rest.
func details(items []Item) string {
	more := func(k int) string {
		if k == 0 {
			return ""
		}
		return fmt.Sprintf("\n- and %d more: every item is in the log entry (jsonPayload.items) and in cloud0", k)
	}
	var b strings.Builder
	for i, it := range items {
		line := "- " + it.Long
		if i > 0 {
			line = "\n" + line
		}
		after := more(len(items) - i - 1)
		if b.Len()+len(line)+len(after) > MaxDetails {
			if i == 0 {
				return truncate(line, MaxDetails-len(after)) + after
			}
			b.WriteString(more(len(items) - i))
			return b.String()
		}
		b.WriteString(line)
	}
	return b.String()
}

// truncate cuts s to at most n bytes on a rune boundary, ending in "…".
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const ell = "…"
	cut := n - len(ell)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ell
}

// Write writes one JSON line per alert line (Cloud Logging parses stdout JSON
// into jsonPayload; severity and message become the entry's).
func Write(w io.Writer, lines ...Line) error {
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			return err
		}
		if _, err := w.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	return nil
}
