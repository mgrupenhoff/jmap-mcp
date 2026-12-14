package tools

import (
	"context"
	"fmt"
	"io"
	"mime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	lj "github.com/linyows/jmapc"
	"github.com/mikluko/jmap"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kOlapsis/jmap-mcp/internal/jmapgen"
	"github.com/kOlapsis/jmap-mcp/internal/mailview"
)

const (
	defaultLimit   = 20
	maxLimit       = 100
	defaultBodyLen = 10000
	maxBodyLen     = 200000
	inlineTextMax  = 512 << 10
	inlineImageMax = 1 << 20
)

// mailboxes fetches all mailboxes of the account.
func (m *mailContext) mailboxes(ctx context.Context) ([]jmapgen.MailboxInfo, error) {
	r, err := jmapgen.Mailboxes(ctx, m.c.JMAP(), jmapgen.MailboxesParams{AccountID: lj.ID(m.id)})
	if err != nil {
		return nil, err
	}
	return r.List, nil
}

func parentID(mb jmapgen.MailboxInfo) lj.ID {
	if mb.ParentID == nil {
		return ""
	}
	return *mb.ParentID
}

func role(mb jmapgen.MailboxInfo) string {
	if mb.Role == nil {
		return ""
	}
	return *mb.Role
}

// mailboxPaths maps mailbox ids to "Parent/Child" paths.
func mailboxPaths(list []jmapgen.MailboxInfo) map[lj.ID]string {
	byID := make(map[lj.ID]*jmapgen.MailboxInfo, len(list))
	for i := range list {
		byID[list[i].ID] = &list[i]
	}
	paths := make(map[lj.ID]string, len(list))
	for _, mb := range list {
		parts := []string{mb.Name}
		seen := map[lj.ID]bool{mb.ID: true}
		for p := byID[parentID(mb)]; p != nil && !seen[p.ID]; p = byID[parentID(*p)] {
			seen[p.ID] = true
			parts = append([]string{p.Name}, parts...)
		}
		paths[mb.ID] = strings.Join(parts, "/")
	}
	return paths
}

// findMailbox resolves a mailbox by id, role, path or name.
func findMailbox(list []jmapgen.MailboxInfo, ref string) (*jmapgen.MailboxInfo, error) {
	ref = strings.TrimSpace(ref)
	paths := mailboxPaths(list)
	for _, match := range []func(jmapgen.MailboxInfo) bool{
		func(mb jmapgen.MailboxInfo) bool { return string(mb.ID) == ref },
		func(mb jmapgen.MailboxInfo) bool { return strings.EqualFold(role(mb), ref) },
		func(mb jmapgen.MailboxInfo) bool { return strings.EqualFold(paths[mb.ID], ref) },
		func(mb jmapgen.MailboxInfo) bool { return strings.EqualFold(mb.Name, ref) },
	} {
		for i := range list {
			if match(list[i]) {
				return &list[i], nil
			}
		}
	}
	names := make([]string, 0, len(list))
	for _, mb := range list {
		names = append(names, paths[mb.ID])
	}
	sort.Strings(names)
	return nil, fmt.Errorf("unknown mailbox %q; available: %s", ref, strings.Join(names, ", "))
}

func (s *Server) registerReadTools() {
	mcp.AddTool(s.Server, &mcp.Tool{
		Name:        "list_mailboxes",
		Description: "List the mailboxes (folders) of an account with their role (inbox, sent, drafts, trash, archive, junk), path, total and unread counts.",
		Annotations: readOnly("List mailboxes"),
	}, handler(s.listMailboxes))

	mcp.AddTool(s.Server, &mcp.Tool{
		Name: "search_emails",
		Description: "Search emails by text, sender, recipient, subject, mailbox, date range, unread or flagged state, attachments and size. " +
			"Returns compact summaries (id, thread, date, from, subject, preview, flags, attachment count) with pagination." + untrusted,
		Annotations: readOnly("Search emails"),
	}, handler(s.searchEmails))

	mcp.AddTool(s.Server, &mcp.Tool{
		Name: "get_email",
		Description: "Get one email: useful headers, plain-text body (HTML converted when the text version is missing or blank, cut to max_body_length with body_truncated set) " +
			"and the list of attachments (id, name, type, size)." + untrusted,
		Annotations: readOnly("Read email"),
	}, handler(s.getEmail))

	mcp.AddTool(s.Server, &mcp.Tool{
		Name:        "get_thread",
		Description: "Get the emails of a conversation in chronological order, as summaries or (full=true) complete messages." + untrusted,
		Annotations: readOnly("Read conversation"),
	}, handler(s.getThread))

	mcp.AddTool(s.Server, &mcp.Tool{
		Name: "get_attachment",
		Description: "Get an attachment of an email. Text and small images are returned inline; " +
			"larger or binary files are returned as a short-lived download link or a local file path." + untrusted,
		Annotations: readOnly("Get attachment"),
	}, handler(s.getAttachment))
}

type listMailboxesInput struct {
	Account string `json:"account,omitempty" jsonschema:"email address of the connected account to use; defaults to the default account"`
}

type mailboxView struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Role   string `json:"role,omitempty"`
	Total  uint64 `json:"total"`
	Unread uint64 `json:"unread"`
}

func (s *Server) listMailboxes(ctx context.Context, req *mcp.CallToolRequest, in listMailboxesInput) (*mcp.CallToolResult, error) {
	m, res, err := s.mail(ctx, newDialog(req), in.Account)
	if err != nil || res != nil {
		return res, err
	}
	list, err := m.mailboxes(ctx)
	if err != nil {
		return nil, err
	}
	paths := mailboxPaths(list)
	out := make([]mailboxView, 0, len(list))
	for _, mb := range list {
		out = append(out, mailboxView{ID: string(mb.ID), Path: paths[mb.ID], Role: role(mb), Total: uint64(mb.TotalEmails), Unread: uint64(mb.UnreadEmails)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return text(map[string]any{"account": m.acct.Email, "mailboxes": out}), nil
}

type searchInput struct {
	Account       string `json:"account,omitempty" jsonschema:"email address of the connected account to use; defaults to the default account"`
	Text          string `json:"text,omitempty" jsonschema:"full-text search in headers and body"`
	From          string `json:"from,omitempty" jsonschema:"sender address or name contains"`
	To            string `json:"to,omitempty" jsonschema:"recipient (To, Cc or Bcc) contains"`
	Subject       string `json:"subject,omitempty" jsonschema:"subject contains"`
	Mailbox       string `json:"mailbox,omitempty" jsonschema:"restrict to a mailbox: id, role (inbox, sent, drafts, trash, archive, junk) or name"`
	After         string `json:"after,omitempty" jsonschema:"received at or after this date (YYYY-MM-DD or RFC 3339)"`
	Before        string `json:"before,omitempty" jsonschema:"received before this date (YYYY-MM-DD or RFC 3339)"`
	Unread        *bool  `json:"unread,omitempty" jsonschema:"true for unread emails only, false for read emails only"`
	Flagged       *bool  `json:"flagged,omitempty" jsonschema:"true for flagged emails only, false for unflagged only"`
	HasAttachment bool   `json:"has_attachment,omitempty" jsonschema:"only emails with attachments"`
	MinSize       uint64 `json:"min_size,omitempty" jsonschema:"minimum size in bytes"`
	MaxSize       uint64 `json:"max_size,omitempty" jsonschema:"maximum size in bytes"`
	Sort          string `json:"sort,omitempty" jsonschema:"newest (default), oldest, largest, smallest, sender or subject"`
	Position      int64  `json:"position,omitempty" jsonschema:"zero-based index of the first result"`
	Limit         uint64 `json:"limit,omitempty" jsonschema:"number of results, default 20, maximum 100"`
}

func parseDate(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t, nil
		}
	}
	return nil, fmt.Errorf("invalid date %q: use YYYY-MM-DD or RFC 3339", s)
}

var (
	ascending  = true
	descending = false
	sorts      = map[string]lj.Comparator{
		"":         {Property: "receivedAt", IsAscending: &descending},
		"newest":   {Property: "receivedAt", IsAscending: &descending},
		"oldest":   {Property: "receivedAt", IsAscending: &ascending},
		"largest":  {Property: "size", IsAscending: &descending},
		"smallest": {Property: "size", IsAscending: &ascending},
		"sender":   {Property: "from", IsAscending: &ascending},
		"subject":  {Property: "subject", IsAscending: &ascending},
	}
)

func clampLimit(l uint64) uint64 {
	if l == 0 {
		return defaultLimit
	}
	return min(l, maxLimit)
}

func (s *Server) searchEmails(ctx context.Context, req *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, error) {
	m, res, err := s.mail(ctx, newDialog(req), in.Account)
	if err != nil || res != nil {
		return res, err
	}
	sortBy, ok := sorts[strings.ToLower(in.Sort)]
	if !ok {
		return nil, fmt.Errorf("invalid sort %q", in.Sort)
	}
	cond := &lj.EmailFilterCondition{Text: in.Text, From: in.From, To: in.To, Subject: in.Subject,
		HasAttachment: in.HasAttachment, MinSize: lj.UnsignedInt(in.MinSize), MaxSize: lj.UnsignedInt(in.MaxSize)}
	if cond.After, err = parseUTCDate(in.After); err != nil {
		return nil, err
	}
	if cond.Before, err = parseUTCDate(in.Before); err != nil {
		return nil, err
	}
	list, err := m.mailboxes(ctx)
	if err != nil {
		return nil, err
	}
	if in.Mailbox != "" {
		mb, err := findMailbox(list, in.Mailbox)
		if err != nil {
			return nil, err
		}
		cond.InMailbox = mb.ID
	}
	conds := []any{cond}
	keyword := func(kw string, want *bool, invert bool) {
		if want == nil {
			return
		}
		if *want != invert {
			conds = append(conds, &lj.EmailFilterCondition{HasKeyword: kw})
		} else {
			conds = append(conds, &lj.EmailFilterCondition{NotKeyword: kw})
		}
	}
	keyword("$seen", in.Unread, true)
	keyword("$flagged", in.Flagged, false)
	filter := lj.FilterOperatorOrEmailFilterCondition{EmailFilterCondition: cond}
	if len(conds) > 1 {
		filter = lj.FilterOperatorOrEmailFilterCondition{FilterOperator: &lj.FilterOperator{Operator: "AND", Conditions: conds}}
	}

	r, err := jmapgen.SearchEmails(ctx, m.c.JMAP(), jmapgen.SearchEmailsParams{AccountID: lj.ID(m.id), Filter: filter,
		Sort: []lj.Comparator{sortBy}, Position: lj.Int(max(in.Position, 0)), Limit: lj.UnsignedInt(clampLimit(in.Limit))})
	if err != nil {
		return nil, err
	}
	q := r.Search
	out := summarize(q.IDs, r.Fetch.List, mailboxPaths(list))
	position, total := uint64(q.Position), uint64(q.Total)
	result := map[string]any{"account": m.acct.Email, "position": position, "total": total, "emails": out}
	if next := position + uint64(len(q.IDs)); next < total {
		result["next_position"] = next
	}
	return text(result), nil
}

// summaries fetches the summaries of ids, in that order.
func (m *mailContext) summaries(ctx context.Context, ids []lj.ID, paths map[lj.ID]string) ([]mailview.Summary, error) {
	if len(ids) == 0 {
		return []mailview.Summary{}, nil
	}
	g, err := jmapgen.EmailSummaries(ctx, m.c.JMAP(), jmapgen.EmailSummariesParams{AccountID: lj.ID(m.id), IDs: ids})
	if err != nil {
		return nil, err
	}
	return summarize(ids, g.List, paths), nil
}

// summarize returns the summaries of the emails in list, in the order of ids.
func summarize(ids []lj.ID, list []jmapgen.EmailSummary, paths map[lj.ID]string) []mailview.Summary {
	byID := make(map[lj.ID]jmapgen.EmailSummary, len(list))
	for _, e := range list {
		byID[e.ID] = e
	}
	out := make([]mailview.Summary, 0, len(ids))
	for _, id := range ids {
		if e, ok := byID[id]; ok {
			out = append(out, mailview.Summarize(e, paths))
		}
	}
	return out
}

func parseUTCDate(s string) (lj.UTCDate, error) {
	t, err := parseDate(s)
	if err != nil || t == nil {
		return lj.UTCDate{}, err
	}
	return lj.NewUTCDate(*t), nil
}

type getEmailInput struct {
	Account       string `json:"account,omitempty" jsonschema:"email address of the connected account to use; defaults to the default account"`
	ID            string `json:"id" jsonschema:"email id"`
	MaxBodyLength int    `json:"max_body_length,omitempty" jsonschema:"maximum body length in characters, default 10000"`
}

func bodyLimit(n int) int {
	if n <= 0 {
		return defaultBodyLen
	}
	return min(n, maxBodyLen)
}

// fetchFull gets complete emails in the given order.
func (m *mailContext) fetchFull(ctx context.Context, ids []lj.ID, maxChars int) ([]jmapgen.ReadEmailsFetchEmail, error) {
	g, err := jmapgen.ReadEmails(ctx, m.c.JMAP(), jmapgen.ReadEmailsParams{AccountID: lj.ID(m.id), IDs: ids,
		MaxBodyValueBytes: lj.UnsignedInt(maxChars)*4 + 1024})
	if err != nil {
		return nil, err
	}
	byID := make(map[lj.ID]jmapgen.ReadEmailsFetchEmail, len(g.List))
	for _, e := range g.List {
		byID[e.ID] = e
	}
	out := make([]jmapgen.ReadEmailsFetchEmail, 0, len(ids))
	for _, id := range ids {
		if e, ok := byID[id]; ok {
			out = append(out, e)
		}
	}
	if len(out) == 0 && len(ids) > 0 {
		return nil, fmt.Errorf("email %s not found", ids[0])
	}
	return out, nil
}

func (s *Server) getEmail(ctx context.Context, req *mcp.CallToolRequest, in getEmailInput) (*mcp.CallToolResult, error) {
	m, res, err := s.mail(ctx, newDialog(req), in.Account)
	if err != nil || res != nil {
		return res, err
	}
	limit := bodyLimit(in.MaxBodyLength)
	list, err := m.mailboxes(ctx)
	if err != nil {
		return nil, err
	}
	es, err := m.fetchFull(ctx, []lj.ID{lj.ID(in.ID)}, limit)
	if err != nil {
		return nil, err
	}
	return text(mailview.Full(es[0], mailboxPaths(list), limit)), nil
}

type getThreadInput struct {
	Account       string `json:"account,omitempty" jsonschema:"email address of the connected account to use; defaults to the default account"`
	ThreadID      string `json:"thread_id" jsonschema:"thread id (the thread field of an email)"`
	Full          bool   `json:"full,omitempty" jsonschema:"return complete messages instead of summaries"`
	MaxBodyLength int    `json:"max_body_length,omitempty" jsonschema:"with full=true, maximum body length per message in characters, default 10000"`
	Position      int    `json:"position,omitempty" jsonschema:"zero-based index of the first message"`
	Limit         uint64 `json:"limit,omitempty" jsonschema:"number of messages, default 20, maximum 100"`
}

func (s *Server) getThread(ctx context.Context, req *mcp.CallToolRequest, in getThreadInput) (*mcp.CallToolResult, error) {
	m, res, err := s.mail(ctx, newDialog(req), in.Account)
	if err != nil || res != nil {
		return res, err
	}
	t, err := jmapgen.Thread(ctx, m.c.JMAP(), jmapgen.ThreadParams{AccountID: lj.ID(m.id), ThreadID: lj.ID(in.ThreadID)})
	if err != nil {
		return nil, err
	}
	if len(t.List) == 0 {
		return nil, fmt.Errorf("thread %s not found", in.ThreadID)
	}
	all := t.List[0].EmailIDs
	start := min(max(in.Position, 0), len(all))
	ids := all[start:min(start+int(clampLimit(in.Limit)), len(all))]
	list, err := m.mailboxes(ctx)
	if err != nil {
		return nil, err
	}
	paths := mailboxPaths(list)
	result := map[string]any{"thread": in.ThreadID, "total": len(all), "position": start}
	if end := start + len(ids); end < len(all) {
		result["next_position"] = end
	}
	if !in.Full {
		if result["emails"], err = m.summaries(ctx, ids, paths); err != nil {
			return nil, err
		}
		return text(result), nil
	}
	limit := bodyLimit(in.MaxBodyLength)
	msgs := make([]mailview.Message, 0, len(ids))
	if len(ids) > 0 {
		es, err := m.fetchFull(ctx, ids, limit)
		if err != nil {
			return nil, err
		}
		for _, e := range es {
			msgs = append(msgs, mailview.Full(e, paths, limit))
		}
	}
	result["emails"] = msgs
	return text(result), nil
}

type getAttachmentInput struct {
	Account      string `json:"account,omitempty" jsonschema:"email address of the connected account to use; defaults to the default account"`
	EmailID      string `json:"email_id" jsonschema:"id of the email holding the attachment"`
	AttachmentID string `json:"attachment_id" jsonschema:"attachment id as listed by get_email"`
	MaxLength    int    `json:"max_length,omitempty" jsonschema:"for text attachments, maximum length in characters, default 10000"`
}

func isText(t string) bool {
	mt, _, _ := mime.ParseMediaType(t)
	return strings.HasPrefix(mt, "text/") || mt == "message/rfc822" || mt == "application/json" || mt == "application/xml" ||
		strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml")
}

func (s *Server) getAttachment(ctx context.Context, req *mcp.CallToolRequest, in getAttachmentInput) (*mcp.CallToolResult, error) {
	m, res, err := s.mail(ctx, newDialog(req), in.Account)
	if err != nil || res != nil {
		return res, err
	}
	g, err := jmapgen.EmailAttachments(ctx, m.c.JMAP(), jmapgen.EmailAttachmentsParams{AccountID: lj.ID(m.id), EmailID: lj.ID(in.EmailID)})
	if err != nil {
		return nil, err
	}
	if len(g.List) == 0 {
		return nil, fmt.Errorf("email %s not found", in.EmailID)
	}
	var att *mailview.Attachment
	for _, p := range g.List[0].Attachments {
		if p.BlobID != nil && string(*p.BlobID) == in.AttachmentID {
			att = &mailview.Attachment{ID: in.AttachmentID, Name: deref(p.Name), Type: p.Type, Size: uint64(p.Size)}
			break
		}
	}
	if att == nil {
		return nil, fmt.Errorf("attachment %s not found in email %s", in.AttachmentID, in.EmailID)
	}
	mt, _, _ := mime.ParseMediaType(att.Type)
	inline := (isText(att.Type) && att.Size <= inlineTextMax) || (strings.HasPrefix(mt, "image/") && att.Size <= inlineImageMax)
	if !inline {
		link, err := s.opts.Backend.AttachmentLink(ctx, req, m.acct, m.id, *att)
		if err != nil {
			return nil, err
		}
		return text(map[string]any{"name": att.Name, "type": att.Type, "size": att.Size, "location": link}), nil
	}
	body, err := m.c.Download(ctx, m.id, jmap.ID(att.ID), att.Name, att.Type)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, max(inlineTextMax, inlineImageMax)+1))
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(mt, "image/") {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: data, MIMEType: mt}}}, nil
	}
	if !utf8.Valid(data) {
		data = []byte(strings.ToValidUTF8(string(data), "�"))
	}
	content, truncated := mailview.Truncate(string(data), bodyLimit(in.MaxLength))
	return text(map[string]any{"name": att.Name, "type": att.Type, "size": att.Size, "content": content, "truncated": truncated}), nil
}
