package mailview

import (
	"strings"
	"testing"
	"time"

	lj "github.com/linyows/jmapc"

	"github.com/kOlapsis/jmap-mcp/internal/jmapgen"
)

func ptr[T any](v T) *T { return &v }

func TestTruncate(t *testing.T) {
	for _, c := range []struct {
		in   string
		max  int
		want string
		cut  bool
	}{
		{"hello", 10, "hello", false},
		{"hello", 0, "hello", false},
		{"héllo wörld", 4, "héll", true},
		{"☕☕☕", 2, "☕☕", true},
	} {
		got, cut := Truncate(c.in, c.max)
		if got != c.want || cut != c.cut {
			t.Errorf("Truncate(%q, %d) = %q, %v", c.in, c.max, got, cut)
		}
	}
}

func TestFlags(t *testing.T) {
	if got := Flags(map[string]bool{"$seen": true, "$flagged": true, "$answered": true}); strings.Join(got, ",") != "answered,flagged" {
		t.Errorf("flags = %v", got)
	}
	if got := Flags(nil); strings.Join(got, ",") != "unread" {
		t.Errorf("flags = %v", got)
	}
}

func TestFullConvertsHTMLAndTruncates(t *testing.T) {
	now := time.Date(2026, 10, 6, 10, 0, 0, 0, time.FixedZone("x", 3600))
	part := jmapgen.ReadEmailsFetchEmailBodyPart{PartID: ptr("1"), Type: "text/html"}
	e := jmapgen.ReadEmailsFetchEmail{
		ID: "e1", ThreadID: "t1", MailboxIDs: map[lj.ID]bool{"m1": true}, ReceivedAt: lj.NewUTCDate(now),
		From:        []lj.EmailAddress{{Name: ptr("News"), Email: "news@example.org"}},
		To:          []lj.EmailAddress{{Email: "alice@example.test"}},
		Subject:     ptr("Weekly"),
		HTMLBody:    []jmapgen.ReadEmailsFetchEmailBodyPart{part},
		TextBody:    []jmapgen.ReadEmailsFetchEmailBodyPart{part},
		BodyValues:  map[string]lj.EmailBodyValue{"1": {Value: `<style>p{}</style><script>alert(1)</script><p>Hello &amp; <b>welcome</b></p><a href="javascript:x()">x</a>`}},
		Attachments: []jmapgen.ReadEmailsFetchEmailBodyPart{{BlobID: ptr(lj.ID("b1")), Name: ptr("a.pdf"), Type: "application/pdf", Size: 42}},
	}
	m := Full(e, map[lj.ID]string{"m1": "Inbox"}, 9)
	if !m.BodyFromHTML || m.Body != "Hello & w" || !m.BodyTruncated || m.BodyLength < 15 {
		t.Fatalf("body: %+v", m)
	}
	if strings.Contains(m.Body, "alert") || m.From[0] != "News <news@example.org>" || m.To[0] != "alice@example.test" {
		t.Fatalf("message: %+v", m)
	}
	if m.ReceivedAt != "2026-10-06T09:00:00Z" || m.Mailboxes[0] != "Inbox" || m.Attachments[0].ID != "b1" {
		t.Fatalf("message: %+v", m)
	}
}

func TestSummarize(t *testing.T) {
	e := jmapgen.EmailSummary{ID: "e1", ThreadID: "t1", Subject: ptr("s"), Keywords: map[string]bool{"$seen": true}, HasAttachment: true,
		MailboxIDs: map[lj.ID]bool{"m1": true, "m2": false}}
	s := Summarize(e, map[lj.ID]string{"m1": "Inbox", "m2": "Trash"})
	if s.Attachments != 1 || len(s.Flags) != 0 || len(s.Mailboxes) != 1 || s.Mailboxes[0] != "Inbox" {
		t.Fatalf("summary: %+v", s)
	}
}

func TestBodyTextFallsBackToHTMLWhenTextPartIsEmpty(t *testing.T) {
	e := jmapgen.ReadEmailsFetchEmail{
		TextBody:   []jmapgen.ReadEmailsFetchEmailBodyPart{{PartID: ptr("1"), Type: "text/plain"}},
		HTMLBody:   []jmapgen.ReadEmailsFetchEmailBodyPart{{PartID: ptr("2"), Type: "text/html"}},
		BodyValues: map[string]lj.EmailBodyValue{"1": {Value: " \r\n", IsTruncated: true}, "2": {Value: "<p>Hello <b>there</b></p>"}},
	}
	text, fromHTML, truncated := BodyText(e)
	if text != "Hello there" || !fromHTML || truncated {
		t.Fatalf("BodyText = %q, fromHTML %v, truncated %v", text, fromHTML, truncated)
	}
}

func TestBodyTextFallsBackToHTMLWithAListFooter(t *testing.T) {
	// multipart/mixed[multipart/alternative[empty text, html], text footer]
	e := jmapgen.ReadEmailsFetchEmail{
		TextBody:   []jmapgen.ReadEmailsFetchEmailBodyPart{{PartID: ptr("1"), Type: "text/plain"}, {PartID: ptr("3"), Type: "text/plain"}},
		HTMLBody:   []jmapgen.ReadEmailsFetchEmailBodyPart{{PartID: ptr("2"), Type: "text/html"}, {PartID: ptr("3"), Type: "text/plain"}},
		BodyValues: map[string]lj.EmailBodyValue{"1": {Value: ""}, "2": {Value: "<p>News</p>", IsTruncated: true}, "3": {Value: "-- footer"}},
	}
	text, fromHTML, truncated := BodyText(e)
	if text != "News\n\n-- footer" || !fromHTML || !truncated {
		t.Fatalf("BodyText = %q, fromHTML %v, truncated %v", text, fromHTML, truncated)
	}
}

func TestBodyTextSkipsBlankPartsOfAPlainMessage(t *testing.T) {
	parts := []jmapgen.ReadEmailsFetchEmailBodyPart{{PartID: ptr("1"), Type: "text/plain"}, {PartID: ptr("2"), Type: "text/plain"}, {PartID: ptr("3"), Type: "text/plain"}}
	e := jmapgen.ReadEmailsFetchEmail{
		TextBody:   parts,
		HTMLBody:   parts,
		BodyValues: map[string]lj.EmailBodyValue{"1": {Value: "a"}, "2": {Value: " "}, "3": {Value: "b"}},
	}
	if text, fromHTML, _ := BodyText(e); text != "a\n\nb" || fromHTML {
		t.Fatalf("BodyText = %q, fromHTML %v", text, fromHTML)
	}
}

func TestBodyTextPrefersNonEmptyTextPart(t *testing.T) {
	e := jmapgen.ReadEmailsFetchEmail{
		TextBody:   []jmapgen.ReadEmailsFetchEmailBodyPart{{PartID: ptr("1"), Type: "text/plain"}},
		HTMLBody:   []jmapgen.ReadEmailsFetchEmailBodyPart{{PartID: ptr("2"), Type: "text/html"}},
		BodyValues: map[string]lj.EmailBodyValue{"1": {Value: "plain"}, "2": {Value: "<p>html</p>"}},
	}
	if text, fromHTML, _ := BodyText(e); text != "plain" || fromHTML {
		t.Fatalf("BodyText = %q, fromHTML %v", text, fromHTML)
	}
}
