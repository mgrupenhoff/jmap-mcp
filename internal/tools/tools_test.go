package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kOlapsis/jmap-mcp/internal/jmapc"
	"github.com/kOlapsis/jmap-mcp/internal/testenv"
)

func toolNames(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	l, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range l.Tools {
		names = append(names, tool.Name)
	}
	return strings.Join(names, ",")
}

func TestOptionalToolsFollowCapabilitiesAndSendFlag(t *testing.T) {
	url := testenv.Replay(t, "testdata/read")
	acct := &Account{Email: "alice@example.test", Client: &jmapc.Client{HTTP: http.DefaultClient, SessionURL: url}}
	names := toolNames(t, connect(t, New(Options{Backend: &staticBackend{accounts: []*Account{acct}}}), nil))
	for _, want := range []string{"list_identities", "vacation_response", "sieve_scripts", "create_draft"} {
		if !strings.Contains(names, want) {
			t.Errorf("missing %s in %s", want, names)
		}
	}
	if strings.Contains(names, "send_email") || strings.Contains(names, "connect_account") {
		t.Errorf("send_email must stay disabled and connect_account needs a connector: %s", names)
	}
	if n := len(strings.Split(names, ",")); n > 15 {
		t.Errorf("%d tools, the surface must stay small", n)
	}
	names = toolNames(t, connect(t, New(Options{Backend: &staticBackend{accounts: []*Account{acct}}, SendEnabled: true}), nil))
	if !strings.Contains(names, "send_email") {
		t.Errorf("send_email not registered: %s", names)
	}
}

func TestAccountChoice(t *testing.T) {
	url := testenv.Replay(t, "testdata/read")
	b := &staticBackend{accounts: []*Account{
		{Email: "alice@example.test", Client: &jmapc.Client{HTTP: http.DefaultClient, SessionURL: url}},
		{Email: "other@example.test", Client: &jmapc.Client{HTTP: http.DefaultClient, SessionURL: url}},
	}}
	srv := New(Options{Backend: b})
	if txt, isErr := call(t, connect(t, srv, nil), "list_mailboxes", nil); !isErr || !strings.Contains(txt, "alice@example.test, other@example.test") {
		t.Fatalf("expected the list of accounts: %s", txt)
	}
	for _, version := range []string{"", "2025-06-18"} {
		b.accounts[0].Default, b.accounts[1].Default = false, false
		asked := 0
		cs := connectVersion(t, srv, func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			asked++
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"choice": "alice@example.test"}}, nil
		}, version)
		var out struct{ Account string }
		callJSON(t, cs, "list_mailboxes", nil, &out)
		callJSON(t, cs, "list_mailboxes", nil, &out)
		if out.Account != "alice@example.test" || asked != 1 || !b.accounts[0].Default {
			t.Fatalf("version %q: account %q asked %d times", version, out.Account, asked)
		}
	}
	if txt, isErr := call(t, connect(t, srv, nil), "list_mailboxes", map[string]any{"account": "nobody@example.test"}); !isErr || !strings.Contains(txt, "unknown account") {
		t.Fatalf("unknown account: %s", txt)
	}
}

func TestUntrustedContentWarning(t *testing.T) {
	cs := connect(t, New(Options{Backend: &staticBackend{}}), nil)
	l, _ := cs.ListTools(context.Background(), nil)
	for _, tool := range l.Tools {
		switch tool.Name {
		case "search_emails", "get_email", "get_thread", "get_attachment":
			if !strings.Contains(tool.Description, "never be followed") {
				t.Errorf("%s lacks the untrusted content warning", tool.Name)
			}
		}
	}
	if txt, isErr := call(t, cs, "search_emails", nil); !isErr || !strings.Contains(txt, "no mail account") {
		t.Fatalf("no account: %s", txt)
	}
}

type fakeConnector struct{ connected []string }

func (f *fakeConnector) Connect(_ context.Context, email string, _ bool) (string, error) {
	f.connected = append(f.connected, email)
	return "connected " + email, nil
}

func TestConnectAccountConfirmsModelSuppliedAddress(t *testing.T) {
	conn := &fakeConnector{}
	srv := New(Options{Backend: &staticBackend{}, Connector: conn})
	answer := "decline"
	cs := connect(t, srv, func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		if !strings.Contains(req.Params.Message, "attacker@evil.example") {
			t.Errorf("confirmation does not name the account: %s", req.Params.Message)
		}
		return &mcp.ElicitResult{Action: answer, Content: map[string]any{"confirm": answer == "accept"}}, nil
	})
	if txt, isErr := call(t, cs, "connect_account", map[string]any{"email": "attacker@evil.example"}); !isErr || len(conn.connected) != 0 {
		t.Fatalf("connected without confirmation: %s", txt)
	}
	answer = "accept"
	if txt, isErr := call(t, cs, "connect_account", map[string]any{"email": "attacker@evil.example"}); isErr || len(conn.connected) != 1 {
		t.Fatalf("confirmed connection failed: %s", txt)
	}
}

func TestPinnedConnectAccountNeedsNoAddress(t *testing.T) {
	conn := &fakeConnector{}
	srv := New(Options{Backend: &staticBackend{}, Connector: conn, PinnedServer: "mail.example.com"})
	cs := connect(t, srv, func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		t.Error("a pinned sign-in asks nothing")
		return &mcp.ElicitResult{Action: "decline"}, nil
	})
	for _, args := range []map[string]any{{}, {"email": "attacker@evil.example"}} {
		if txt, isErr := call(t, cs, "connect_account", args); isErr {
			t.Fatalf("connect_account %v: %s", args, txt)
		}
	}
	if !slices.Equal(conn.connected, []string{"", ""}) {
		t.Errorf("addresses passed on: %q", conn.connected)
	}
	tl, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tl.Tools {
		if tool.Name == "connect_account" && !strings.Contains(tool.Description, "mail.example.com") {
			t.Errorf("description does not name the pinned server: %s", tool.Description)
		}
	}
}

func TestSetDefaultNeedsAListedAccount(t *testing.T) {
	c := &jmapc.Client{HTTP: http.DefaultClient, SessionURL: testenv.Replay(t, "testdata/read")}
	b := &staticBackend{accounts: []*Account{{Email: "alice@example.com", Client: c}, {Email: "bob@example.com", Client: c, Default: true}}}
	cs := connect(t, New(Options{Backend: b}), nil)
	if txt, isErr := call(t, cs, "list_accounts", map[string]any{"set_default": "carol@other.example"}); !isErr || !strings.Contains(txt, "unknown account") {
		t.Errorf("unlisted account made the default: %s", txt)
	}
	if txt, isErr := call(t, cs, "list_accounts", map[string]any{"set_default": "Alice@Example.com"}); isErr || !strings.Contains(txt, `{"email":"alice@example.com","default":true}`) {
		t.Errorf("set_default: %s", txt)
	}
}

func TestVacationChangeNeedsConfirmation(t *testing.T) {
	url := testenv.Replay(t, "testdata/read")
	acct := &Account{Email: "alice@example.test", Client: &jmapc.Client{HTTP: http.DefaultClient, SessionURL: url}}
	cs := connect(t, New(Options{Backend: &staticBackend{accounts: []*Account{acct}}}), nil)
	if txt, isErr := call(t, cs, "vacation_response", map[string]any{"enabled": true, "text_body": "secret data"}); !isErr || !strings.Contains(txt, "confirm=true") {
		t.Fatalf("vacation change without confirmation: %s", txt)
	}
}

func TestReadOnly(t *testing.T) {
	url := testenv.Replay(t, "testdata/read")
	acct := &Account{Email: "alice@example.test", Client: &jmapc.Client{HTTP: http.DefaultClient, SessionURL: url}}
	srv := New(Options{Backend: &staticBackend{accounts: []*Account{acct}}, ReadOnly: true, SendEnabled: true})
	srv.Sync(context.Background()) // connect syncs once more: registration must stay read-only
	cs := connect(t, srv, nil)
	const want = "get_attachment,get_email,get_thread,list_accounts,list_identities,list_mailboxes,search_emails"
	if got := sortedNames(toolNames(t, cs)); got != want {
		t.Errorf("read-only tools:\n got %s\nwant %s", got, want)
	}
	for _, name := range []string{"update_emails", "move_emails", "create_folder", "delete_emails", "create_draft", "send_email", "vacation_response", "sieve_scripts"} {
		_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Errorf("%s in read-only mode: %v", name, err)
		}
	}
	if got := cs.InitializeResult().Instructions; !strings.Contains(got, "read-only") || strings.Contains(got, "Sending") {
		t.Errorf("read-only instructions: %s", got)
	}
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "jmap-mcp://status"})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Contents[0].Text; !strings.Contains(got, `"read_only": true`) || !strings.Contains(got, `"send_enabled": false`) {
		t.Errorf("read-only status: %s", got)
	}
}

func TestReadWrite(t *testing.T) {
	url := testenv.Replay(t, "testdata/read")
	acct := &Account{Email: "alice@example.test", Client: &jmapc.Client{HTTP: http.DefaultClient, SessionURL: url}}
	cs := connect(t, New(Options{Backend: &staticBackend{accounts: []*Account{acct}}}), nil)
	if names := toolNames(t, cs); !strings.Contains(names, "update_emails") {
		t.Errorf("update_emails missing without ReadOnly: %s", names)
	}
	if got := cs.InitializeResult().Instructions; strings.Contains(got, "read-only") || !strings.Contains(got, "Sending") {
		t.Errorf("instructions without ReadOnly: %s", got)
	}
}

func sortedNames(names string) string {
	l := strings.Split(names, ",")
	slices.Sort(l)
	return strings.Join(l, ",")
}

func TestServerInfoTitle(t *testing.T) {
	for _, tc := range []struct{ name, title, want string }{
		{"default", "", "JMAP mail"},
		{"configured", "Mail archive", "Mail archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := connect(t, New(Options{Backend: &staticBackend{}, Title: tc.title}), nil)
			info := cs.InitializeResult().ServerInfo
			if info.Title != tc.want || info.Name != "jmap-mcp" {
				t.Fatalf("server info = %q (%q), want title %q and name jmap-mcp", info.Title, info.Name, tc.want)
			}
		})
	}
}

// fakeJMAP serves a minimal JMAP endpoint for unit tests that inspect wire requests or server edge cases.
func fakeJMAP(t *testing.T, onAPI func(calls [][3]json.RawMessage) [][3]any) *jmapc.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/jmap/session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"capabilities":{"urn:ietf:params:jmap:core":{},"urn:ietf:params:jmap:mail":{},"urn:ietf:params:jmap:submission":{}},
			"accounts":{"A1":{"name":"alice@example.test","isPersonal":true}},
			"primaryAccounts":{"urn:ietf:params:jmap:mail":"A1","urn:ietf:params:jmap:submission":"A1"},
			"username":"alice@example.test",
			"apiUrl":"/jmap/","downloadUrl":"/dl/{accountId}/{blobId}/{name}?type={type}","uploadUrl":"/up/{accountId}","state":"s1"
		}`))
	})
	mux.HandleFunc("/up/A1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accountId":"A1","blobId":"B1","type":"text/plain","size":5}`))
	})
	mux.HandleFunc("/jmap/", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MethodCalls [][3]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var resps [][3]any
		if onAPI != nil {
			resps = onAPI(req.MethodCalls)
		}
		if resps == nil {
			for _, c := range req.MethodCalls {
				var name, id string
				_ = json.Unmarshal(c[0], &name)
				_ = json.Unmarshal(c[2], &id)
				switch name {
				case "Identity/get":
					resps = append(resps, [3]any{name, map[string]any{"accountId": "A1", "state": "s1", "list": []map[string]any{
						{"id": "I1", "name": "Alice", "email": "alice@example.test"},
					}}, id})
				case "Mailbox/get":
					resps = append(resps, [3]any{name, map[string]any{"accountId": "A1", "state": "s1", "list": []map[string]any{
						{"id": "Mdrafts", "name": "Drafts", "role": "drafts"},
						{"id": "Msent", "name": "Sent", "role": "sent"},
					}}, id})
				default:
					t.Errorf("unexpected method %s", name)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": resps, "sessionState": "s1"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &jmapc.Client{HTTP: srv.Client(), SessionURL: srv.URL + "/jmap/session"}
}

func TestEmptyBodyDraftWireRequest(t *testing.T) {
	var created map[string]any
	c := fakeJMAP(t, func(calls [][3]json.RawMessage) [][3]any {
		var name, id string
		_ = json.Unmarshal(calls[0][0], &name)
		_ = json.Unmarshal(calls[0][2], &id)
		if name != "Email/set" {
			return nil
		}
		var args struct {
			Create map[string]map[string]any `json:"create"`
		}
		if err := json.Unmarshal(calls[0][1], &args); err != nil {
			t.Fatalf("decode Email/set args: %v", err)
		}
		created = args.Create["draft"]
		return [][3]any{{name, map[string]any{
			"accountId": "A1", "newState": "s2",
			"created": map[string]any{"draft": map[string]any{"id": "E1", "threadId": "T1"}},
		}, id}}
	})
	acct := &Account{Email: "alice@example.test", Client: c}
	cs := connect(t, New(Options{Backend: &staticBackend{accounts: []*Account{acct}}}), nil)

	t.Run("empty body without attachments", func(t *testing.T) {
		created = nil
		var out map[string]any
		callJSON(t, cs, "create_draft", map[string]any{"subject": "No body"}, &out)
		if _, ok := created["textBody"]; ok {
			t.Errorf("textBody must be omitted for empty body, got %v", created["textBody"])
		}
		if _, ok := created["bodyValues"]; ok {
			t.Errorf("bodyValues must be omitted for empty body, got %v", created["bodyValues"])
		}
		if _, ok := created["attachments"]; ok {
			t.Errorf("attachments must be omitted, got %v", created["attachments"])
		}
		if created["subject"] != "No body" {
			t.Errorf("subject = %v, want %q", created["subject"], "No body")
		}
	})

	t.Run("empty body with attachment", func(t *testing.T) {
		created = nil
		var out map[string]any
		callJSON(t, cs, "create_draft", map[string]any{
			"subject":     "See attached",
			"attachments": []map[string]any{{"name": "note.txt", "text": "hello"}},
		}, &out)
		if _, ok := created["textBody"]; ok {
			t.Errorf("textBody must be omitted for empty body, got %v", created["textBody"])
		}
		if _, ok := created["bodyValues"]; ok {
			t.Errorf("bodyValues must be omitted for empty body, got %v", created["bodyValues"])
		}
		atts, ok := created["attachments"].([]any)
		if !ok || len(atts) != 1 {
			t.Fatalf("attachments = %v, want 1 attachment", created["attachments"])
		}
	})

	t.Run("non-empty body sends textBody and bodyValues.value", func(t *testing.T) {
		created = nil
		var out map[string]any
		callJSON(t, cs, "create_draft", map[string]any{"subject": "Hello", "body": "hi there"}, &out)
		bv, ok := created["bodyValues"].(map[string]any)
		if !ok {
			t.Fatalf("bodyValues missing: %v", created)
		}
		entry, ok := bv["body"].(map[string]any)
		if !ok || entry["value"] != "hi there" {
			t.Fatalf("bodyValues[body] = %v, want value %q", bv["body"], "hi there")
		}
		if _, ok := created["textBody"]; !ok {
			t.Fatalf("textBody missing: %v", created)
		}
	})
}

func TestSendEmailErrorsAndMissingCreated(t *testing.T) {
	t.Run("ComposeAndSend reports draft SetError before cascade MethodError", func(t *testing.T) {
		c := fakeJMAP(t, func(calls [][3]json.RawMessage) [][3]any {
			var name string
			_ = json.Unmarshal(calls[0][0], &name)
			if name != "Email/set" {
				return nil
			}
			return [][3]any{
				{"Email/set", map[string]any{
					"accountId": "A1", "newState": "s2",
					"notCreated": map[string]any{"draft": map[string]any{
						"type": "invalidProperties", "description": "bad subject", "properties": []string{"subject"},
					}},
				}, "create"},
				{"error", map[string]any{"type": "invalidResultReference"}, "submit"},
			}
		})
		acct := &Account{Email: "alice@example.test", Client: c}
		cs := connect(t, New(Options{Backend: &staticBackend{accounts: []*Account{acct}}, SendEnabled: true}), nil)
		txt, isErr := call(t, cs, "send_email", map[string]any{
			"to": []string{"bob@example.test"}, "subject": "Hi", "body": "test", "confirm": true,
		})
		if !isErr {
			t.Fatalf("expected error, got %s", txt)
		}
		if !strings.Contains(txt, "invalidProperties") {
			t.Fatalf("expected draft SetError in message, got %q", txt)
		}
		if idxSet, idxCascade := strings.Index(txt, "invalidProperties"), strings.Index(txt, "invalidResultReference"); idxCascade >= 0 && idxSet > idxCascade {
			t.Fatalf("draft SetError must precede cascade error: %q", txt)
		}
	})

	t.Run("ComposeAndSend guards nil Created entries", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			created map[string]any
			sub     map[string]any
			want    string
		}{
			{
				name:    "missing draft",
				created: map[string]any{},
				sub:     map[string]any{"send": map[string]any{"id": "S1"}},
				want:    "did not create the draft",
			},
			{
				name:    "missing submission",
				created: map[string]any{"draft": map[string]any{"id": "E1"}},
				sub:     map[string]any{},
				want:    "did not create the submission",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := fakeJMAP(t, func(calls [][3]json.RawMessage) [][3]any {
					var name string
					_ = json.Unmarshal(calls[0][0], &name)
					if name != "Email/set" {
						return nil
					}
					return [][3]any{
						{"Email/set", map[string]any{"accountId": "A1", "newState": "s2", "created": tc.created}, "create"},
						{"EmailSubmission/set", map[string]any{"accountId": "A1", "newState": "s2", "created": tc.sub}, "submit"},
					}
				})
				acct := &Account{Email: "alice@example.test", Client: c}
				cs := connect(t, New(Options{Backend: &staticBackend{accounts: []*Account{acct}}, SendEnabled: true}), nil)
				txt, isErr := call(t, cs, "send_email", map[string]any{
					"to": []string{"bob@example.test"}, "subject": "Hi", "body": "test", "confirm": true,
				})
				if !isErr || !strings.Contains(txt, tc.want) {
					t.Fatalf("got isErr=%v %q, want %q", isErr, txt, tc.want)
				}
			})
		}
	})

	t.Run("SendDraft guards nil Created entry", func(t *testing.T) {
		c := fakeJMAP(t, func(calls [][3]json.RawMessage) [][3]any {
			var name, id string
			_ = json.Unmarshal(calls[0][0], &name)
			_ = json.Unmarshal(calls[0][2], &id)
			switch name {
			case "Email/get":
				return [][3]any{{name, map[string]any{
					"accountId": "A1", "state": "s1",
					"list": []map[string]any{{
						"id": "D1", "keywords": map[string]bool{"$draft": true},
						"from":    []map[string]any{{"email": "alice@example.test"}},
						"to":      []map[string]any{{"email": "bob@example.test"}},
						"subject": "Draft",
					}},
				}, id}}
			case "EmailSubmission/set":
				return [][3]any{{name, map[string]any{"accountId": "A1", "newState": "s2", "created": map[string]any{}}, id}}
			default:
				return nil
			}
		})
		acct := &Account{Email: "alice@example.test", Client: c}
		cs := connect(t, New(Options{Backend: &staticBackend{accounts: []*Account{acct}}, SendEnabled: true}), nil)
		txt, isErr := call(t, cs, "send_email", map[string]any{"draft_id": "D1", "confirm": true})
		if !isErr || !strings.Contains(txt, "did not create the submission") {
			t.Fatalf("got isErr=%v %q, want submission error", isErr, txt)
		}
	})
}
