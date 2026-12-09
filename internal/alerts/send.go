package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/webhooks"
)

const (
	sendAttempts = 10 // with the queue's backoff, about an hour and a half
	maxLines     = 20 // alerts named in one message; the rest is a number
)

// message is one notification.
type message struct {
	title string // "Provider unavailable"
	test  bool   // the Test button
	items []item
}

type item struct {
	state string
	alert Object
}

type sendPayload struct {
	ChannelID string `json:"alert_channel_id"`
	// Changes are alert IDs with what happened to them.
	Changes []sendChange `json:"changes"`
}

type sendChange struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// announce queues one message per channel inside the transaction that recorded the changes.
func (s *Service) announce(ctx context.Context, tx db.Tx, sc db.Scope, r *rule, cs []change) error {
	m := message{title: r.title}
	p := sendPayload{}
	for _, c := range cs {
		s.Log.Warn("alert "+c.state, "tenant_id", sc.TenantID, "environment", sc.Environment, "kind", r.kind, "alert_id", c.a.ID, "subject", c.a.Subject)
		m.items = append(m.items, item{c.state, s.render(c.a)})
		p.Changes = append(p.Changes, sendChange{c.a.ID, c.state})
	}
	chans, err := listChannels(ctx, tx, sc)
	if err != nil {
		return err
	}
	for _, ch := range chans {
		if ch.Status != channelActive || !ch.wants(r.kind) {
			continue
		}
		if ch.Type == typeEmail {
			if err := s.mail(ctx, tx, sc, ch.Target, m); err != nil {
				return err
			}
			if s.Mail.Enabled() {
				if _, err := tx.Exec(ctx, `UPDATE alert_channels SET last_sent_at = $3 WHERE id = $1 AND tenant_id = $2`, ch.ID, sc.TenantID, s.now()); err != nil {
					return err
				}
			}
			continue
		}
		p.ChannelID = ch.ID
		if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobSend, TenantID: sc.TenantID, Environment: sc.Environment, Payload: p, MaxAttempts: sendAttempts}); err != nil {
			return err
		}
	}
	if len(chans) > 0 || sc.Environment != "live" || r.ownersTold || !s.Mail.Enabled() {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT u.email FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.role = 'owner' AND u.status = 'active' ORDER BY u.id`, sc.TenantID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var owners []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return err
		}
		owners = append(owners, email)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, to := range owners {
		if err := s.mail(ctx, tx, sc, to, m); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) mail(ctx context.Context, tx db.Tx, sc db.Scope, to string, m message) error {
	if !s.Mail.Enabled() {
		return nil
	}
	var tenant string
	if err := tx.QueryRow(ctx, `SELECT name FROM tenants WHERE id = $1`, sc.TenantID).Scan(&tenant); err != nil {
		return err
	}
	err := s.Mail.Alert(ctx, tx, notify.Alert{To: to, TenantID: sc.TenantID, Tenant: tenant, Environment: sc.Environment, Title: m.headline(), Lines: m.lines(nil)})
	if errors.Is(err, notify.ErrRecipient) {
		return nil // an owner without a deliverable address (admin@localhost)
	}
	return err
}

// headline is the title, unless every alert in the message ended.
func (m message) headline() string {
	if m.test {
		return "Test message"
	}
	for _, i := range m.items {
		if i.state != stateEnded {
			return m.title
		}
	}
	return "Ended: " + m.title
}

// lines renders one line per alert. link formats a dashboard link; nil appends it as text.
func (m message) lines(link func(text, url string) string) []string {
	if m.test {
		return []string{"This channel works. Alerts will arrive here."}
	}
	var out []string
	for n, i := range m.items {
		if n == maxLines {
			out = append(out, fmt.Sprintf("and %d more", len(m.items)-maxLines))
			break
		}
		text := i.alert.Summary
		if i.state == stateEnded {
			text = "Ended: " + text
		}
		if link != nil {
			out = append(out, link(text, i.alert.URL))
		} else {
			out = append(out, text+"\n"+i.alert.URL)
		}
	}
	return out
}

var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// body renders the message for a channel type.
func (m message) body(typ string, sc db.Scope, now time.Time) ([]byte, error) {
	head := fmt.Sprintf("PayMesh %s: %s", sc.Environment, m.headline())
	switch typ {
	case typeSlack:
		lines := m.lines(func(text, url string) string { return fmt.Sprintf("%s <%s|Open>", slackEscape.Replace(text), url) })
		// text alone is also understood by Slack-compatible services such as Mattermost.
		return json.Marshal(map[string]string{"text": "*" + slackEscape.Replace(head) + "*\n" + strings.Join(lines, "\n")})
	case typeTeams:
		// Teams Workflows take an Adaptive Card; Office 365 connectors are retired
		// [Verified 2026-12-08: https://learn.microsoft.com/microsoftteams/platform/webhooks-and-connectors/how-to/connectors-using].
		block := func(text string, bold bool) map[string]any {
			b := map[string]any{"type": "TextBlock", "text": text, "wrap": true}
			if bold {
				b["weight"] = "Bolder"
			}
			return b
		}
		blocks := []any{block(teamsText(head), true)}
		for _, l := range m.lines(func(text, url string) string { return teamsText(text) + " [Open](" + url + ")" }) {
			blocks = append(blocks, block(l, false))
		}
		return json.Marshal(map[string]any{"type": "message", "attachments": []any{map[string]any{
			"contentType": "application/vnd.microsoft.card.adaptive", "contentUrl": nil,
			"content": map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4", "body": blocks}}}})
	}
	alerts := make([]map[string]any, 0, len(m.items))
	for _, i := range m.items {
		alerts = append(alerts, map[string]any{"change": i.state, "alert": i.alert})
	}
	return json.Marshal(map[string]any{"object": "alert_notification", "test": m.test, "livemode": sc.Environment == "live",
		"created_at": stamp.At(now), "changes": alerts})
}

// teamsText keeps names from being read as Markdown links or emphasis.
func teamsText(s string) string {
	return strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "*", `\*`, "_", `\_`).Replace(s)
}

func (s *Service) handleSend(ctx context.Context, j *jobs.Job) error {
	sc, ok := j.Scope()
	var p sendPayload
	if !ok || j.Decode(&p) != nil || p.ChannelID == "" {
		return &jobs.Permanent{Err: errors.New("alerts.send job: bad payload")}
	}
	var ch *channel
	var m message
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		if ch, err = loadChannel(ctx, tx, sc, p.ChannelID); err != nil {
			return err
		}
		for _, c := range p.Changes {
			a, err := scanAlert(tx.QueryRow(ctx, `SELECT `+alertCols+` FROM alerts WHERE id = $1 AND tenant_id = $2 AND environment = $3`, c.ID, sc.TenantID, sc.Environment))
			if errors.Is(err, db.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if r := ruleOf(a.Kind); r != nil {
				m.title = r.title
			}
			m.items = append(m.items, item{c.State, s.render(a)})
		}
		return nil
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil // the channel was deleted
	}
	if err != nil {
		return err
	}
	if ch.Status != channelActive || len(m.items) == 0 {
		return nil
	}
	problem, again, err := s.post(ctx, sc, ch, m, "ntf_"+strconv.FormatInt(j.ID, 10))
	if err != nil {
		return err
	}
	outcome := "sent"
	if problem != "" {
		outcome = "failed"
		if again && j.Attempts < j.MaxAttempts {
			outcome = "retry"
		}
	}
	sentTotal.With(ch.Type, outcome).Inc()
	if outcome == "retry" {
		return errors.New(problem)
	}
	// A message that cannot be delivered is shown on the channel; a dead job would say no more.
	return nil
}

// post sends m to a Slack, Teams or webhook channel and records the result on the channel. problem
// says why the message was not accepted; again is whether a retry may help.
func (s *Service) post(ctx context.Context, sc db.Scope, ch *channel, m message, id string) (problem string, again bool, err error) {
	var url, secret []byte
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		u, err := s.Vault.GetSecret(ctx, tx, secretRef(sc, ch.ID), fieldURL)
		if err != nil {
			return err
		}
		defer u.Close()
		url = bytes.Clone(u.Bytes())
		if ch.Type != typeWebhook {
			return nil
		}
		k, err := s.Vault.GetSecret(ctx, tx, secretRef(sc, ch.ID), fieldSecret)
		if err != nil {
			return err
		}
		defer k.Close()
		secret = bytes.Clone(k.Bytes())
		return nil
	})
	if err != nil {
		return "", false, err
	}
	now := s.now()
	body, err := m.body(ch.Type, sc, now)
	if err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, string(url), bytes.NewReader(body))
	if err != nil {
		return "", false, errors.New("alerts: the stored channel address is not a URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", webhooks.UserAgent)
	if ch.Type == typeWebhook {
		req.Header.Set(webhooks.HeaderEventID, id)
		req.Header.Set(webhooks.HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
		req.Header.Set(webhooks.HeaderSignature, webhooks.SignatureHeader([][]byte{secret}, now.Unix(), body))
	}
	resp, sendErr := s.Dest.HTTPClient().Do(req)
	switch {
	case sendErr != nil:
		problem, again = s.Dest.DescribeError(sendErr), true
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			problem = "HTTP " + strconv.Itoa(resp.StatusCode)
			again = resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout
		}
	}
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE alert_channels SET last_sent_at = CASE WHEN $4 = '' THEN $5 ELSE last_sent_at END, last_error = NULLIF($4, ''),
			last_error_at = CASE WHEN $4 = '' THEN NULL ELSE $5 END WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			ch.ID, sc.TenantID, sc.Environment, problem, now)
		return err
	})
	if err != nil { // the message itself was handled: do not send it twice
		s.Log.Warn("alert channel result not stored", "alert_channel_id", ch.ID, "error", err)
	}
	return problem, again, nil
}

func newMessageID() string { return ids.New("ntf_") }
