package documents

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

// Template is a message's wording, as a published version. Version 0 is built in.
type Template struct {
	Template    string     `json:"template"` // document_request, document_reminder, document_follow_up
	Version     int32      `json:"version"`
	Subject     string     `json:"subject"`
	Body        string     `json:"body"`
	Note        *string    `json:"note"`
	PublishedBy *string    `json:"published_by"`
	PublishedAt *time.Time `json:"published_at"`
	BuiltIn     bool       `json:"built_in"`
}

// Placeholders each template may use, filled from the request. The internal reason is never
// one of them: it may say things the customer shouldn't read.
var Placeholders = map[string][]string{
	"document_request":   {"customer_name", "documents", "deadline_days"},
	"document_reminder":  {"customer_name", "documents", "deadline_date"},
	"document_follow_up": {"customer_name", "rejected", "deadline_days"},
}

// TemplateNames in the order the page shows them.
var TemplateNames = []string{"document_request", "document_reminder", "document_follow_up"}

var builtIn = map[string]Template{
	"document_request": {
		Subject: "We need a few documents to finish checking your account",
		Body: "Hi {{customer_name}},\n\nTo finish a routine check on your account, please upload the following " +
			"through the secure link in your account within {{deadline_days}} days:\n\n{{documents}}\n\n" +
			"We use these documents only to verify your account. If you have a question, reply to this message.\n\nThank you,\nThe support team",
	},
	"document_reminder": {
		Subject: "Reminder: documents needed for your account",
		Body: "Hi {{customer_name}},\n\nA reminder that we still need:\n\n{{documents}}\n\n" +
			"Please upload them through the secure link in your account by {{deadline_date}}.\n\nThank you,\nThe support team",
	},
	"document_follow_up": {
		Subject: "One more document needed for your account",
		Body: "Hi {{customer_name}},\n\nThank you for your upload. We couldn't accept:\n\n{{rejected}}\n\n" +
			"Please upload a replacement through the secure link in your account within {{deadline_days}} days.\n\nThank you,\nThe support team",
	},
}

// CurrentTemplates is the wording in force for each template.
func CurrentTemplates(ctx context.Context, q *db.Queries) (map[string]Template, error) {
	out := map[string]Template{}
	for name, t := range builtIn {
		t.Template, t.BuiltIn = name, true
		out[name] = t
	}
	rows, err := q.CurrentMessageTemplates(ctx)
	for _, row := range rows {
		out[row.Template] = templateOf(row)
	}
	return out, err
}

// TemplateHistory is every published version, newest first per template.
func TemplateHistory(ctx context.Context, q *db.Queries) ([]Template, error) {
	rows, err := q.ListMessageTemplateVersions(ctx)
	out := make([]Template, 0, len(rows))
	for _, row := range rows {
		out = append(out, templateOf(row))
	}
	return out, err
}

func templateOf(row db.MessageTemplateVersion) Template {
	at := row.PublishedAt
	return Template{Template: row.Template, Version: row.Version, Subject: row.Subject, Body: row.Body,
		Note: &row.Note, PublishedBy: &row.PublishedBy, PublishedAt: &at}
}

var placeholderPattern = regexp.MustCompile(`\{\{\s*([a-z_]+)\s*\}\}`)

// render fills a template. Unknown placeholders were refused when it was published.
func render(text string, values map[string]string) string {
	return placeholderPattern.ReplaceAllStringFunc(text, func(m string) string {
		return values[placeholderPattern.FindStringSubmatch(m)[1]]
	})
}

// TemplateChange publishes new wording for one template.
type TemplateChange struct {
	Template       string `json:"template"`
	BasedOnVersion *int32 `json:"based_on_version"`
	Subject        string `json:"subject"`
	Body           string `json:"body"`
	Note           string `json:"note"`
}

// PublishTemplate records a new version, refusing a stale base, an unknown placeholder, or
// wording that leaves out the list of documents.
func (e Env) PublishTemplate(ctx context.Context, c TemplateChange) (Template, error) {
	if e.Role != domain.RoleOpsAdmin {
		return Template{}, domain.Forbidden(domain.Problem{Field: "role", Code: "ops_only", Message: "Ops publishes message templates."})
	}
	allowed, known := Placeholders[c.Template]
	if !known {
		return Template{}, domain.Invalid(domain.Problem{Field: "template", Code: "invalid_template", Message: "One of " + strings.Join(TemplateNames, ", ") + "."})
	}
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if strings.TrimSpace(c.Subject) == "" || len(c.Subject) > 200 {
		add("subject", "subject_required", "A subject of up to 200 characters.")
	}
	if strings.TrimSpace(c.Body) == "" || len(c.Body) > 5000 {
		add("body", "body_required", "A body of up to 5,000 characters.")
	}
	if strings.TrimSpace(c.Note) == "" || len(c.Note) > 2000 {
		add("note", "note_required", "Say why the wording changed, in up to 2,000 characters.")
	}
	for _, m := range placeholderPattern.FindAllStringSubmatch(c.Subject+c.Body, -1) {
		if !slices.Contains(allowed, m[1]) {
			add("body", "unknown_placeholder", "{{"+m[1]+"}} isn't available here; use "+strings.Join(braced(allowed), ", ")+".")
		}
	}
	list := "documents"
	if c.Template == "document_follow_up" {
		list = "rejected"
	}
	if !strings.Contains(c.Body, "{{"+list+"}}") {
		add("body", "missing_list", "The body must include {{"+list+"}}, so the customer knows what to send.")
	}
	if c.BasedOnVersion == nil {
		add("based_on_version", "required", "Say which version you were looking at.")
	}
	if len(problems) > 0 {
		return Template{}, domain.Invalid(problems...)
	}
	if err := e.Q.LockKey(ctx, "message-template|"+c.Template); err != nil {
		return Template{}, err
	}
	current, err := CurrentTemplates(ctx, e.Q)
	if err != nil {
		return Template{}, err
	}
	if *c.BasedOnVersion != current[c.Template].Version {
		return Template{}, domain.Conflict(domain.Problem{Field: "based_on_version", Code: "stale_version",
			Message: "Someone published a newer version; reload and make your change on top of it."})
	}
	row, err := e.Q.InsertMessageTemplateVersion(ctx, db.InsertMessageTemplateVersionParams{
		Template: c.Template, Version: current[c.Template].Version + 1, Subject: strings.TrimSpace(c.Subject),
		Body: c.Body, Note: strings.TrimSpace(c.Note), PublishedBy: e.Actor.ID, PublishedAt: e.Now,
	})
	return templateOf(row), err
}

func braced(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, "{{"+n+"}}")
	}
	return out
}
