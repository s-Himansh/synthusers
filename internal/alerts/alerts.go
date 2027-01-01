// Package alerts posts opened and fixed issues to Slack and Discord
// incoming webhooks. Wire it with engine.UseNotifier.
package alerts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/s-Himansh/synthusers"
)

// Options configures the notifier. Webhook URLs are secrets.
type Options struct {
	SlackURL    string
	DiscordURL  string
	MinSeverity synthusers.Severity // least severe issue that alerts (default critical)
	Logger      *slog.Logger
}

const (
	maxLines   = 10  // issues listed per message
	maxSummary = 150 // runes; keeps 10 lines under Discord's 2000-character limit
)

// Notifier implements synthusers.Notifier.
type Notifier struct {
	opts    Options
	client  *http.Client
	backoff []time.Duration // waits between attempts
}

// New validates the options; at least one webhook URL is required.
func New(o Options) (*Notifier, error) {
	if o.SlackURL == "" && o.DiscordURL == "" {
		return nil, errors.New("alerts: no webhook URL")
	}
	for name, raw := range map[string]string{"slack_url": o.SlackURL, "discord_url": o.DiscordURL} {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, fmt.Errorf("alerts: %s is not an http(s) URL", name) // never echo the secret
		}
	}
	switch o.MinSeverity {
	case "":
		o.MinSeverity = synthusers.SevCritical
	case synthusers.SevCritical, synthusers.SevWarning, synthusers.SevInfo:
	default:
		return nil, fmt.Errorf("alerts: unknown min_severity %q (critical, warning or info)", o.MinSeverity)
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Notifier{opts: o, client: &http.Client{Timeout: 10 * time.Second},
		backoff: []time.Duration{2 * time.Second, 15 * time.Second}}, nil
}

// Notify sends one message per service in the background.
// shortcut: a message still retrying at shutdown is lost; add a queue if that matters.
func (n *Notifier) Notify(t *synthusers.Target, opened, resolved []synthusers.Issue) {
	opened, resolved = n.filter(opened), n.filter(resolved)
	if len(opened)+len(resolved) == 0 {
		return
	}
	name := t.Name
	if name == "" {
		name = t.ID
	}
	text := message(name, opened, resolved)
	if n.opts.SlackURL != "" {
		// Page text is untrusted: escaping stops it from forming <!channel> or links.
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
		go n.send("slack", n.opts.SlackURL, map[string]any{"text": esc})
	}
	if n.opts.DiscordURL != "" {
		go n.send("discord", n.opts.DiscordURL, map[string]any{"content": text,
			"allowed_mentions": map[string]any{"parse": []string{}}, // no @everyone from page text
			"flags":            4})                                  // no link previews
	}
}

func (n *Notifier) filter(in []synthusers.Issue) []synthusers.Issue {
	var out []synthusers.Issue
	for _, i := range in {
		if synthusers.SeverityRank(i.Severity) <= synthusers.SeverityRank(n.opts.MinSeverity) {
			out = append(out, i)
		}
	}
	return out
}

func message(name string, opened, resolved []synthusers.Issue) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d new, %d fixed", clip(name), len(opened), len(resolved))
	lines := 0
	add := func(label string, issues []synthusers.Issue) {
		for _, i := range issues {
			if lines++; lines <= maxLines {
				fmt.Fprintf(&b, "\n%s %s", label, clip(i.Summary))
			}
		}
	}
	add("🔴", opened)
	add("✅", resolved)
	if lines > maxLines {
		fmt.Fprintf(&b, "\nand %d more", lines-maxLines)
	}
	return b.String()
}

// clip flattens s to one line of at most maxSummary runes.
func clip(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > maxSummary {
		return string(r[:maxSummary-1]) + "…"
	}
	return string(r)
}

func (n *Notifier) send(service, hook string, payload any) {
	body, err := json.Marshal(payload)
	for attempt := 0; err == nil; attempt++ {
		var retry bool
		if retry, err = n.post(hook, body); err == nil {
			return
		}
		if !retry || attempt == len(n.backoff) {
			break
		}
		time.Sleep(n.backoff[attempt])
		err = nil
	}
	n.opts.Logger.Error("alert not delivered", "service", service, "err", err)
}

func (n *Notifier) post(hook string, body []byte) (retry bool, err error) {
	resp, err := n.client.Post(hook, "application/json", bytes.NewReader(body))
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // url.Error prints the webhook URL, which is a secret
		}
		return true, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 300 {
		return false, nil
	}
	return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, fmt.Errorf("HTTP %d", resp.StatusCode)
}
