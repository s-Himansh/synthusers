package alerts

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/s-Himansh/synthusers"
)

func issue(sev synthusers.Severity, summary string) synthusers.Issue {
	return synthusers.Issue{Severity: sev, Summary: summary}
}

func TestNotifyPayloadsAndSeverity(t *testing.T) {
	got := make(chan map[string]any, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := map[string]any{"path": r.URL.Path}
		_ = json.NewDecoder(r.Body).Decode(&m)
		got <- m
	}))
	defer srv.Close()
	n, err := New(Options{SlackURL: srv.URL + "/slack", DiscordURL: srv.URL + "/discord"})
	if err != nil {
		t.Fatal(err)
	}
	tg := &synthusers.Target{ID: "shop", Name: "Shop"}
	n.Notify(tg, []synthusers.Issue{issue(synthusers.SevWarning, "slow")}, nil) // below critical: silent
	n.Notify(tg, []synthusers.Issue{issue(synthusers.SevCritical, "<!channel> @everyone\nboom")},
		[]synthusers.Issue{issue(synthusers.SevCritical, "checkout")})

	for range 2 {
		select {
		case m := <-got:
			switch m["path"] {
			case "/slack":
				if m["text"] != "Shop: 1 new, 1 fixed\n🔴 &lt;!channel&gt; @everyone boom\n✅ checkout" {
					t.Errorf("slack text = %q", m["text"])
				}
			case "/discord":
				am, _ := m["allowed_mentions"].(map[string]any)
				if p, ok := am["parse"].([]any); !ok || len(p) != 0 || !strings.Contains(m["content"].(string), "boom") {
					t.Errorf("discord payload = %v", m)
				}
			}
		case <-time.After(5 * time.Second):
			t.Fatal("alert not sent")
		}
	}
	select {
	case m := <-got:
		t.Fatalf("unexpected extra alert %v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestMessageFitsDiscord(t *testing.T) {
	var many []synthusers.Issue
	for range 50 {
		many = append(many, issue(synthusers.SevCritical, strings.Repeat("é", 500)))
	}
	msg := message(strings.Repeat("n", 500), many, many)
	if n := utf8.RuneCountInString(msg); n > 2000 || !strings.HasSuffix(msg, "and 90 more") {
		t.Fatalf("%d characters, ends %q", n, msg[len(msg)-20:])
	}
}

func TestSendRetries(t *testing.T) {
	for _, tc := range []struct{ status, want int }{{503, 3}, {429, 3}, {404, 1}} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(tc.status)
		}))
		n, _ := New(Options{SlackURL: srv.URL, Logger: slog.New(slog.DiscardHandler)})
		n.backoff = []time.Duration{0, 0}
		n.send("slack", srv.URL, "x")
		srv.Close()
		if calls != tc.want {
			t.Errorf("HTTP %d: %d attempts, want %d", tc.status, calls, tc.want)
		}
	}
}

func TestWebhookURLNeverLeaks(t *testing.T) {
	var log bytes.Buffer
	const hook = "http://127.0.0.1:1/SECRET" // nothing listens on port 1
	n, _ := New(Options{SlackURL: hook, Logger: slog.New(slog.NewTextHandler(&log, nil))})
	n.backoff = nil
	n.send("slack", hook, "x")
	if !strings.Contains(log.String(), "alert not delivered") || strings.Contains(log.String(), "SECRET") {
		t.Fatalf("log = %s", log.String())
	}
	if _, err := New(Options{SlackURL: "SECRET"}); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("bad URL err = %v", err)
	}
	if _, err := New(Options{SlackURL: hook, MinSeverity: "loud"}); err == nil {
		t.Fatal("unknown severity accepted")
	}
}
