package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// Channel is a Slack channel read into alerts, with the patterns its messages follow. A message
// no pattern reads becomes an "unparsed alert" case: never dropped.
type Channel struct {
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	Patterns []*regexp.Regexp `json:"-"`
	Raw      []string         `json:"patterns"`
}

// DemoChannels is the simulated workspace's one alert channel. Each pattern names its groups:
// kind and customer are needed, title is optional (the whole message otherwise).
var DemoChannels = MustChannels(`[{"id": "C0RISKALERTS", "name": "risk-alerts", "patterns": [
  "^\\[(?P<kind>[A-Za-z][A-Za-z _-]*)\\]\\s+customer\\s+(?P<customer>[A-Za-z0-9._-]+)\\s*[:–—-]\\s*(?P<title>.+)$",
  "^(?P<kind>[A-Za-z][A-Za-z _-]*?) alert for (?P<customer>[A-Za-z0-9._-]+)(?::\\s*(?P<title>.+))?$"
]}]`)

// ParseChannels reads SLACK_CHANNELS: a JSON list of {id, name, patterns}.
func ParseChannels(raw string) ([]Channel, error) {
	var channels []Channel
	if err := json.Unmarshal([]byte(raw), &channels); err != nil {
		return nil, fmt.Errorf("SLACK_CHANNELS: %w", err)
	}
	for i := range channels {
		if channels[i].ID == "" || len(channels[i].Raw) == 0 {
			return nil, fmt.Errorf("SLACK_CHANNELS[%d]: an id and at least one pattern", i)
		}
		for _, p := range channels[i].Raw {
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, fmt.Errorf("SLACK_CHANNELS[%d] pattern %q: %w", i, p, err)
			}
			if re.SubexpIndex("kind") < 0 || re.SubexpIndex("customer") < 0 {
				return nil, fmt.Errorf("SLACK_CHANNELS[%d] pattern %q needs (?P<kind>) and (?P<customer>)", i, p)
			}
			channels[i].Patterns = append(channels[i].Patterns, re)
		}
	}
	return channels, nil
}

func MustChannels(raw string) []Channel {
	channels, err := ParseChannels(raw)
	if err != nil {
		panic(err)
	}
	return channels
}

// parse reads one message with the channel's patterns, first match wins.
func (c Channel) parse(text string) (kind, customer, title string, ok bool) {
	text = strings.TrimSpace(text)
	for _, re := range c.Patterns {
		m := re.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		kind, customer = m[re.SubexpIndex("kind")], m[re.SubexpIndex("customer")]
		title = text
		if i := re.SubexpIndex("title"); i >= 0 && strings.TrimSpace(m[i]) != "" {
			title = strings.TrimSpace(m[i])
		}
		return kind, customer, title, true
	}
	return "", "", "", false
}

// VerifySlack checks Slack's request signature: v0=hex(HMAC-SHA256(secret, "v0:" + timestamp +
// ":" + body)), with the timestamp within 5 minutes so a captured request can't be replayed.
func VerifySlack(header http.Header, body []byte, secrets [][]byte, now time.Time) error {
	ts, signature := header.Get("X-Slack-Request-Timestamp"), header.Get("X-Slack-Signature")
	if ts == "" || signature == "" {
		return errors.New("missing X-Slack-Request-Timestamp or X-Slack-Signature")
	}
	seconds, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("the timestamp isn't unix seconds")
	}
	if gap := now.Sub(time.Unix(seconds, 0)); gap > 5*time.Minute || gap < -5*time.Minute {
		return errors.New("the timestamp is more than 5 minutes from now")
	}
	for _, secret := range secrets {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte("v0:" + ts + ":"))
		mac.Write(body)
		if hmac.Equal([]byte(signature), []byte("v0="+hex.EncodeToString(mac.Sum(nil)))) {
			return nil
		}
	}
	return errors.New("the signature doesn't match")
}

// SignSlack signs a body the way Slack does, for the simulator and tests.
func SignSlack(secret []byte, body []byte, at time.Time) (timestamp, signature string) {
	timestamp = strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	return timestamp, "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// SlackEnvelope is the part of a Slack Events API request this adapter reads.
type SlackEnvelope struct {
	Type      string       `json:"type"` // url_verification or event_callback
	Challenge string       `json:"challenge"`
	EventID   string       `json:"event_id"`
	Event     SlackMessage `json:"event"`
}

type SlackMessage struct {
	Type      string        `json:"type"`
	Subtype   string        `json:"subtype"`
	Channel   string        `json:"channel"`
	User      string        `json:"user"`
	BotID     string        `json:"bot_id"`
	Text      string        `json:"text"`
	TS        string        `json:"ts"`
	ThreadTS  string        `json:"thread_ts"`
	Message   *SlackMessage `json:"message"`    // message_changed: the message as it is now.
	DeletedTS string        `json:"deleted_ts"` // message_deleted: which one.
}

// SlackAck is what one Slack event did.
type SlackAck struct {
	Outcome string `json:"outcome"` // an alert outcome, or edited, deleted, ignored
	Why     string `json:"why,omitempty"`
	Alert   *Ack   `json:"alert,omitempty"`
}

var slackTS = regexp.MustCompile(`^\d{1,12}\.\d{1,9}$`)

func tsTime(ts string) time.Time {
	seconds, _ := strconv.ParseInt(strings.SplitN(ts, ".", 2)[0], 10, 64)
	return time.Unix(seconds, 0).UTC()
}

// ReceiveSlack turns one message event from a configured channel into an alert, or records
// an edit or deletion of one already in. Bot posts (our own replies) and thread replies are
// conversation, not alerts.
func (e Env) ReceiveSlack(ctx context.Context, channels []Channel, m SlackMessage) (SlackAck, error) {
	if m.Type != "message" {
		return SlackAck{Outcome: "ignored", Why: "not a message event"}, nil
	}
	var channel *Channel
	for i := range channels {
		if channels[i].ID == m.Channel {
			channel = &channels[i]
		}
	}
	if channel == nil {
		return SlackAck{Outcome: "ignored", Why: "channel not configured"}, nil
	}
	source := "slack:" + channel.ID
	switch m.Subtype {
	case "message_changed":
		if m.Message == nil || !slackTS.MatchString(m.Message.TS) {
			return SlackAck{}, domain.Invalid(domain.Problem{Field: "event.message", Code: "invalid_event", Message: "An edit names the message it changed."})
		}
		return e.slackChange(ctx, *channel, source, *m.Message, "edited")
	case "message_deleted":
		if !slackTS.MatchString(m.DeletedTS) {
			return SlackAck{}, domain.Invalid(domain.Problem{Field: "event.deleted_ts", Code: "invalid_event", Message: "A deletion names the message."})
		}
		return e.slackChange(ctx, *channel, source, SlackMessage{TS: m.DeletedTS}, "deleted")
	case "", "thread_broadcast":
	default:
		return SlackAck{Outcome: "ignored", Why: "message subtype " + m.Subtype}, nil
	}
	if m.BotID != "" {
		return SlackAck{Outcome: "ignored", Why: "a bot's message"}, nil
	}
	if m.ThreadTS != "" && m.ThreadTS != m.TS {
		return SlackAck{Outcome: "ignored", Why: "a reply in a thread"}, nil
	}
	if !slackTS.MatchString(m.TS) {
		return SlackAck{}, domain.Invalid(domain.Problem{Field: "event.ts", Code: "invalid_event", Message: "A message has a Slack ts."})
	}
	ack, err := e.Receive(ctx, channel.alert(source, m))
	if err != nil {
		return SlackAck{}, err
	}
	return SlackAck{Outcome: ack.Outcome, Alert: &ack}, nil
}

func (c Channel) alert(source string, m SlackMessage) Alert {
	text := strings.TrimSpace(m.Text)
	if text == "" {
		text = "(empty message)"
	}
	if len(text) > 2000 {
		text = text[:2000]
	}
	a := Alert{
		Source: source, SourceID: m.TS, Title: text, OccurredAt: tsTime(m.TS),
		Details:      map[string]any{"channel": c.ID, "channel_name": c.Name, "user": m.User, "text": text},
		slackChannel: c.ID,
	}
	kind, customer, title, ok := c.parse(text)
	if !ok {
		parsed := false
		a.Kind, a.parsed = KindUnparsed, &parsed
		return a
	}
	a.Kind, a.CustomerID, a.Title = kind, &customer, title
	return a
}

// slackChange records an edit or a deletion of a message already in. The case stays: a deleted
// message never deletes a case. An edit of a message we never saw is read as a new message.
func (e Env) slackChange(ctx context.Context, channel Channel, source string, m SlackMessage, change string) (SlackAck, error) {
	if err := e.Q.LockKey(ctx, "alert|"+source+"|"+m.TS); err != nil {
		return SlackAck{}, err
	}
	key, err := store.Optional(e.Q.GetAlertKey(ctx, db.GetAlertKeyParams{Source: source, SourceID: m.TS}))
	if err != nil {
		return SlackAck{}, err
	}
	if key == nil {
		if change == "deleted" {
			return SlackAck{Outcome: "ignored", Why: "a deletion of a message never read in"}, nil
		}
		ack, err := e.Receive(ctx, channel.alert(source, m))
		if err != nil {
			return SlackAck{}, err
		}
		return SlackAck{Outcome: ack.Outcome, Alert: &ack}, nil
	}
	body, _ := json.Marshal(map[string]any{"change": change, "text": m.Text})
	sum := sha256.Sum256(body)
	_, err = e.Q.InsertAlertEvent(ctx, db.InsertAlertEventParams{
		CaseID: key.CaseID, Source: source, SourceID: m.TS, Event: change, BodyHash: hex.EncodeToString(sum[:]),
		Body: body, OccurredAt: e.Now, ReceivedAt: e.Now,
	})
	if err != nil {
		return SlackAck{}, err
	}
	action := domain.ActionAlertEdited
	if change == "deleted" {
		action = domain.ActionAlertDeleted
	}
	err = lifecycle.Record(ctx, e.Q, key.CaseID, e.Actor, action, map[string]any{"source": source, "ts": m.TS, "text": m.Text})
	if err != nil {
		return SlackAck{}, err
	}
	return SlackAck{Outcome: change}, nil
}

// Poster posts a reply into a Slack thread: the real Web API, or the demo's simulator.
type Poster interface {
	PostReply(ctx context.Context, channel, threadTS, text string) error
}

// SlackAPI posts with a bot token through chat.postMessage.
type SlackAPI struct {
	Token  string
	Client *http.Client
	URL    string
}

func (s SlackAPI) PostReply(ctx context.Context, channel, threadTS, text string) error {
	body, _ := json.Marshal(map[string]string{"channel": channel, "thread_ts": threadTS, "text": text})
	url := s.URL
	if url == "" {
		url = "https://slack.com/api/chat.postMessage"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	request.Header.Set("Authorization", "Bearer "+s.Token)
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	var answer struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("slack %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}
	if !answer.OK {
		return fmt.Errorf("slack: %s", answer.Error)
	}
	return nil
}

// Simulator is the demo's Slack: it takes replies, or refuses them all while "down".
type Simulator struct {
	mu    sync.Mutex
	down  bool
	posts []SimulatedPost
}

type SimulatedPost struct {
	Channel  string    `json:"channel"`
	ThreadTS string    `json:"thread_ts"`
	Text     string    `json:"text"`
	At       time.Time `json:"at"`
}

func (s *Simulator) SetDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

func (s *Simulator) Down() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.down
}

func (s *Simulator) Posts() []SimulatedPost {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SimulatedPost(nil), s.posts...)
}

func (s *Simulator) PostReply(_ context.Context, channel, threadTS, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return errors.New("slack is unavailable (simulated outage)")
	}
	s.posts = append(s.posts, SimulatedPost{Channel: channel, ThreadTS: threadTS, Text: text, At: time.Now().UTC()})
	return nil
}

// Backoff is the wait before retry n (1-based): 10 s doubling, at most 10 minutes.
func Backoff(attempt int32) time.Duration {
	wait := 10 * time.Second
	for i := int32(1); i < attempt && wait < 10*time.Minute; i++ {
		wait *= 2
	}
	return min(wait, 10*time.Minute)
}

// Deliver posts every due reply once. A failure waits its backoff and is tried again later;
// nothing is dropped. Rows are locked so two senders never post the same reply.
func Deliver(ctx context.Context, pool *pgxpool.Pool, poster Poster, now time.Time) (sent, failed int, err error) {
	err = store.InTx(ctx, pool, func(q *db.Queries) error {
		due, err := q.DueSlackPosts(ctx, db.DueSlackPostsParams{NextAttemptAt: now, Limit: 50})
		if err != nil {
			return err
		}
		for _, post := range due {
			if postErr := poster.PostReply(ctx, post.Channel, post.ThreadTs, post.Text); postErr != nil {
				message := postErr.Error()
				if len(message) > 500 {
					message = message[:500]
				}
				failed++
				if err := q.MarkSlackPostFailed(ctx, db.MarkSlackPostFailedParams{
					ID: post.ID, NextAttemptAt: now.Add(Backoff(post.Attempts + 1)), LastError: &message,
				}); err != nil {
					return err
				}
				continue
			}
			sent++
			if err := q.MarkSlackPostSent(ctx, db.MarkSlackPostSentParams{ID: post.ID, SentAt: pgtype.Timestamptz{Time: now, Valid: true}}); err != nil {
				return err
			}
		}
		return nil
	})
	return sent, failed, err
}
