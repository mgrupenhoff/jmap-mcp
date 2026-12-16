package jmapc

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	lj "github.com/linyows/jmapc"
)

func TestCappedTransport(t *testing.T) {
	orig := maxResponseBytes
	maxResponseBytes = 512
	t.Cleanup(func() { maxResponseBytes = orig })

	const downloadSize = 4096
	pad := strings.Repeat("x", 1024)

	var bigSession bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/jmap/session":
			w.Header().Set("Content-Type", "application/json")
			extra := ""
			if bigSession {
				extra = fmt.Sprintf(`,"pad":%q`, pad)
			}
			_, _ = fmt.Fprintf(w, `{"capabilities":{"urn:ietf:params:jmap:core":{},"urn:ietf:params:jmap:mail":{}},"accounts":{"A1":{"name":"a"}},"primaryAccounts":{"urn:ietf:params:jmap:mail":"A1"},"username":"a","apiUrl":"/jmap/","downloadUrl":"/dl/{accountId}/{blobId}/{name}?type={type}","uploadUrl":"/up/{accountId}","state":"s1"%s}`, extra)
		case r.URL.Path == "/jmap/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"methodResponses":[["Core/echo",{"pad":%q},"0"]],"sessionState":"s1"}`, pad)
		case strings.HasPrefix(r.URL.Path, "/up/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"accountId":"A1","blobId":"b1","type":"text/plain","size":2,"pad":%q}`, pad)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(bytes.Repeat([]byte("a"), downloadSize))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	ctx := context.Background()

	t.Run("session JSON is capped", func(t *testing.T) {
		bigSession = true
		c := &Client{HTTP: srv.Client(), SessionURL: srv.URL + "/jmap/session"}
		if _, err := c.Session(ctx); err == nil {
			t.Fatal("expected oversized session JSON to fail decoding after truncation")
		}
	})

	bigSession = false
	c := &Client{HTTP: srv.Client(), SessionURL: srv.URL + "/jmap/session"}
	if _, err := c.Session(ctx); err != nil {
		t.Fatalf("small session should succeed: %v", err)
	}

	t.Run("API JSON is capped", func(t *testing.T) {
		req := &lj.Request{
			Using:       []string{lj.CapabilityCore},
			MethodCalls: []lj.Invocation{{Name: "Core/echo", CallID: "0", Args: map[string]any{}}},
		}
		if _, err := c.JMAP().Do(ctx, req); err == nil {
			t.Fatal("expected oversized API JSON response to fail decoding after truncation")
		}
	})

	t.Run("upload JSON is capped", func(t *testing.T) {
		if _, err := c.Upload(ctx, "A1", "text/plain", strings.NewReader("hi")); err == nil {
			t.Fatal("expected oversized upload JSON response to fail decoding after truncation")
		}
	})

	t.Run("download is not capped", func(t *testing.T) {
		rc, err := c.Download(ctx, "A1", "b1", "big.bin", "application/octet-stream")
		if err != nil {
			t.Fatalf("Download: %v", err)
		}
		defer rc.Close()
		got, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if len(got) != downloadSize {
			t.Fatalf("downloaded %d bytes, want %d (must not be capped at %d)", len(got), downloadSize, maxResponseBytes)
		}
	})
}
