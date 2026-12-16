// Package jmapc connects to a JMAP server (RFC 8620/8621) through github.com/linyows/jmapc,
// whose generated requests live in internal/jmapgen. It adds what this project needs on top:
// discovery from an email address, a response cap, and errors worded for the tools.
package jmapc

import (
	"context"
	"io"
	"net/http"
	"sync"

	lj "github.com/linyows/jmapc"
)

var maxResponseBytes int64 = 32 << 20

// Client talks to one JMAP server with an already authenticated HTTP client.
type Client struct {
	HTTP       *http.Client
	SessionURL string

	mu sync.Mutex
	lj *lj.Client
}

// JMAP returns the client the generated requests are sent through. It shares the
// authenticated, network-guarded HTTP client, so the API, upload and download URLs the
// session names go through the same guard, and JSON responses are capped at maxResponseBytes.
func (c *Client) JMAP() *lj.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lj == nil {
		hc := *c.HTTP
		hc.Transport = capped{base: transport(c.HTTP)}
		c.lj = lj.New(c.SessionURL, lj.WithHTTPClient(&hc))
	}
	return c.lj
}

// Invalidate drops the cached session so the next call fetches it again.
func (c *Client) Invalidate() {
	c.mu.Lock()
	c.lj = nil
	c.mu.Unlock()
}

// Session returns the JMAP session, fetching it on first use.
func (c *Client) Session(ctx context.Context) (*lj.Session, error) {
	s, err := c.JMAP().Session(ctx)
	return s, Err(err)
}

// HasCapability reports whether the session advertises the capability.
func (c *Client) HasCapability(ctx context.Context, uri string) bool {
	s, err := c.Session(ctx)
	return err == nil && s.HasCapability(uri)
}

// MailAccount returns the primary mail account id.
func (c *Client) MailAccount(ctx context.Context) (lj.ID, error) {
	id, err := c.JMAP().PrimaryAccountID(ctx, lj.CapabilityMail)
	return id, Err(err)
}

// Upload stores a blob and returns its id.
func (c *Client) Upload(ctx context.Context, accountID lj.ID, contentType string, data io.Reader) (lj.ID, error) {
	info, err := c.JMAP().Upload(ctx, accountID, contentType, data)
	if err != nil {
		return "", Err(err)
	}
	return info.BlobID, nil
}

// Download opens a blob. The caller must close the returned body.
func (c *Client) Download(ctx context.Context, accountID, blobID lj.ID, name, contentType string) (io.ReadCloser, error) {
	blob, err := c.JMAP().Download(ctx, accountID, blobID, &lj.DownloadOptions{Name: name, Type: contentType})
	if err != nil {
		return nil, Err(err)
	}
	return blob, nil
}

func transport(hc *http.Client) http.RoundTripper {
	if hc.Transport != nil {
		return hc.Transport
	}
	return http.DefaultTransport
}

// capped limits the JSON responses (session, API calls, uploads), which jmapc reads whole.
// Downloads are streamed by the caller and keep their full length.
type capped struct{ base http.RoundTripper }

func (t capped) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || req.Header.Get("Accept") != "application/json" {
		return resp, err
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, maxResponseBytes), resp.Body}
	return resp, nil
}
