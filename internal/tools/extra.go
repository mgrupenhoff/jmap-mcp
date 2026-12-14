package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	lj "github.com/linyows/jmapc"
	"github.com/mikluko/jmap"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kOlapsis/jmap-mcp/internal/jmapc"
	"github.com/kOlapsis/jmap-mcp/internal/jmapgen"
)

func (s *Server) registerVacation() {
	mcp.AddTool(s.Server, &mcp.Tool{
		Name: "vacation_response",
		Description: "Read the automatic out-of-office reply, or change it when any of enabled, subject, text_body, from_date or to_date is given. " +
			"Changes are confirmed by the user, since the reply is sent to everyone who writes.",
		Annotations: &mcp.ToolAnnotations{Title: "Out-of-office reply", IdempotentHint: true, DestructiveHint: ptr(false)},
	}, handler(s.vacation))
}

type vacationInput struct {
	Account  string  `json:"account,omitempty" jsonschema:"email address of the connected account to use; defaults to the default account"`
	Enabled  *bool   `json:"enabled,omitempty" jsonschema:"turn the automatic reply on or off"`
	Subject  *string `json:"subject,omitempty" jsonschema:"subject of the reply"`
	TextBody *string `json:"text_body,omitempty" jsonschema:"plain-text body of the reply"`
	FromDate *string `json:"from_date,omitempty" jsonschema:"start (YYYY-MM-DD or RFC 3339); empty string to clear"`
	ToDate   *string `json:"to_date,omitempty" jsonschema:"end (YYYY-MM-DD or RFC 3339); empty string to clear"`
	Confirm  bool    `json:"confirm,omitempty" jsonschema:"only when the client cannot ask the user itself: set it after the user explicitly approved the change"`
}

func (s *Server) vacation(ctx context.Context, req *mcp.CallToolRequest, in vacationInput) (*mcp.CallToolResult, error) {
	d := newDialog(req)
	m, res, err := s.mail(ctx, d, in.Account)
	if err != nil || res != nil {
		return res, err
	}
	if !m.c.HasCapability(ctx, jmapc.CapVacation) {
		return nil, errors.New("this account does not support automatic replies")
	}
	patch := lj.PatchObject{}
	if in.Enabled != nil {
		patch["isEnabled"] = *in.Enabled
	}
	if in.Subject != nil {
		patch["subject"] = *in.Subject
	}
	if in.TextBody != nil {
		patch["textBody"] = *in.TextBody
	}
	for name, v := range map[string]*string{"fromDate": in.FromDate, "toDate": in.ToDate} {
		if v == nil {
			continue
		}
		if *v == "" {
			patch[name] = nil
			continue
		}
		t, err := parseDate(*v)
		if err != nil {
			return nil, err
		}
		patch[name] = t.UTC().Format("2006-01-02T15:04:05Z")
	}
	if len(patch) > 0 {
		keys := make([]string, 0, len(patch))
		for k := range patch {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var lines []string
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("%s: %v", k, patch[k]))
		}
		msg := fmt.Sprintf("Change the automatic reply of %s? It is sent to everyone who writes to you.\n%s", m.acct.Email, strings.Join(lines, "\n"))
		if res, err := confirmOrArg(ctx, d, "confirm_vacation", msg, in.Confirm, "Changing the automatic reply"); err != nil || res != nil {
			return res, err
		}
	}
	var g *lj.VacationResponseGetResponse
	if len(patch) > 0 {
		r, err := jmapgen.UpdateVacationResponse(ctx, m.c.JMAP(), jmapgen.UpdateVacationResponseParams{AccountID: lj.ID(m.id), Patch: patch})
		if err != nil {
			return nil, err
		}
		g = &r.Vacation
	} else {
		if g, err = jmapgen.VacationResponse(ctx, m.c.JMAP(), jmapgen.VacationResponseParams{AccountID: lj.ID(m.id)}); err != nil {
			return nil, err
		}
	}
	if len(g.List) == 0 {
		return nil, errors.New("the server returned no vacation response")
	}
	v := g.List[0]
	out := map[string]any{"account": m.acct.Email, "enabled": v.IsEnabled}
	if v.Subject != nil {
		out["subject"] = *v.Subject
	}
	if v.TextBody != nil {
		out["text_body"] = *v.TextBody
	}
	if v.FromDate != nil {
		out["from_date"] = v.FromDate.UTC().Format("2006-01-02T15:04:05Z")
	}
	if v.ToDate != nil {
		out["to_date"] = v.ToDate.UTC().Format("2006-01-02T15:04:05Z")
	}
	return text(out), nil
}

func (s *Server) registerSieve() {
	mcp.AddTool(s.Server, &mcp.Tool{
		Name: "sieve_scripts",
		Description: "Manage server-side filtering rules (Sieve scripts, RFC 9661): action list, get (id), put (name, content, optional id to replace, activate), " +
			"activate (id), deactivate or delete (id). Changes require the user's explicit confirmation, since a rule can redirect or discard mail.",
		Annotations: &mcp.ToolAnnotations{Title: "Filtering rules", DestructiveHint: ptr(true)},
	}, handler(s.sieve))
}

type sieveInput struct {
	Account  string `json:"account,omitempty" jsonschema:"email address of the connected account to use; defaults to the default account"`
	Action   string `json:"action" jsonschema:"list, get, put, activate, deactivate or delete"`
	ID       string `json:"id,omitempty" jsonschema:"script id, for get, put (replace), activate and delete"`
	Name     string `json:"name,omitempty" jsonschema:"script name, for put"`
	Content  string `json:"content,omitempty" jsonschema:"Sieve source, for put"`
	Activate bool   `json:"activate,omitempty" jsonschema:"with put, make the script the active one"`
	Confirm  bool   `json:"confirm,omitempty" jsonschema:"only when the client cannot ask the user itself: set it after the user explicitly approved the change"`
}

func (s *Server) sieve(ctx context.Context, req *mcp.CallToolRequest, in sieveInput) (*mcp.CallToolResult, error) {
	d := newDialog(req)
	m, res, err := s.mail(ctx, d, in.Account)
	if err != nil || res != nil {
		return res, err
	}
	if !m.c.HasCapability(ctx, jmapc.CapSieve) {
		return nil, errors.New("this account does not support Sieve scripts")
	}
	scripts, err := m.sieveScripts(ctx)
	if err != nil {
		return nil, err
	}
	find := func() (*lj.SieveScript, error) {
		for i := range scripts {
			if string(scripts[i].ID) == in.ID {
				return &scripts[i], nil
			}
		}
		return nil, fmt.Errorf("unknown script %q", in.ID)
	}
	action := strings.ToLower(in.Action)
	switch action {
	case "list":
		out := make([]map[string]any, 0, len(scripts))
		for _, sc := range scripts {
			out = append(out, map[string]any{"id": sc.ID, "name": deref(sc.Name), "active": sc.IsActive})
		}
		return text(map[string]any{"account": m.acct.Email, "scripts": out}), nil
	case "get":
		sc, err := find()
		if err != nil {
			return nil, err
		}
		body, err := m.c.Download(ctx, m.id, jmap.ID(sc.BlobID), deref(sc.Name)+".sieve", "application/sieve")
		if err != nil {
			return nil, err
		}
		defer body.Close()
		b, err := io.ReadAll(io.LimitReader(body, 1<<20))
		if err != nil {
			return nil, err
		}
		return text(map[string]any{"id": sc.ID, "name": deref(sc.Name), "active": sc.IsActive, "content": string(b)}), nil
	case "put", "activate", "deactivate", "delete":
	default:
		return nil, fmt.Errorf("unknown action %q", in.Action)
	}

	set := jmapgen.SetSieveScriptsParams{AccountID: lj.ID(m.id)}
	var msg string
	switch action {
	case "put":
		if in.Content == "" || (in.Name == "" && in.ID == "") {
			return nil, errors.New("put needs content and a name (or the id of the script to replace)")
		}
		msg = fmt.Sprintf("Save the Sieve script %q on %s%s?\n\n%s", in.Name, m.acct.Email, map[bool]string{true: " and make it active", false: ""}[in.Activate], in.Content)
	case "activate":
		sc, err := find()
		if err != nil {
			return nil, err
		}
		msg = fmt.Sprintf("Activate the Sieve script %q on %s?", deref(sc.Name), m.acct.Email)
		set.Activate = &sc.ID
	case "deactivate":
		msg = fmt.Sprintf("Deactivate the active Sieve script on %s?", m.acct.Email)
		set.Deactivate = ptr(true)
	case "delete":
		sc, err := find()
		if err != nil {
			return nil, err
		}
		msg = fmt.Sprintf("Delete the Sieve script %q from %s? This cannot be undone.", deref(sc.Name), m.acct.Email)
		set.Destroy = []lj.ID{sc.ID}
	}
	if res, err := confirmOrArg(ctx, d, "confirm_sieve", msg, in.Confirm, "Changing filtering rules"); err != nil || res != nil {
		return res, err
	}
	if action == "put" {
		up, err := m.c.Upload(ctx, m.id, "application/sieve", strings.NewReader(in.Content))
		if err != nil {
			return nil, err
		}
		blob := lj.ID(up.ID)
		v, err := jmapgen.ValidateSieveScript(ctx, m.c.JMAP(), jmapgen.ValidateSieveScriptParams{AccountID: lj.ID(m.id), BlobID: blob})
		if err != nil {
			return nil, err
		}
		if v.Error != nil {
			return nil, fmt.Errorf("invalid Sieve script: %s", v.Error.Description)
		}
		target := lj.ID("#new")
		if in.ID != "" {
			if _, err := find(); err != nil {
				return nil, err
			}
			p := lj.PatchObject{"blobId": blob}
			if in.Name != "" {
				p["name"] = in.Name
			}
			set.Update = map[lj.ID]lj.PatchObject{lj.ID(in.ID): p}
			target = lj.ID(in.ID)
		} else {
			set.Create = map[lj.ID]lj.SieveScript{"new": {Name: &in.Name, BlobID: blob}}
		}
		if in.Activate {
			set.Activate = &target
		}
	}
	out, err := jmapgen.SetSieveScripts(ctx, m.c.JMAP(), set)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"done": action}
	if c := out.Created["new"]; c != nil {
		result["id"] = c.ID
	}
	return text(result), nil
}

func (m *mailContext) sieveScripts(ctx context.Context) ([]lj.SieveScript, error) {
	g, err := jmapgen.SieveScripts(ctx, m.c.JMAP(), jmapgen.SieveScriptsParams{AccountID: lj.ID(m.id)})
	if err != nil {
		return nil, err
	}
	return g.List, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
