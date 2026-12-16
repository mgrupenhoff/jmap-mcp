package jmapc

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	lj "github.com/linyows/jmapc"
)

func TestErr(t *testing.T) {
	if got := Err(nil); got != nil {
		t.Fatalf("Err(nil) = %v, want nil", got)
	}

	t.Run("401 becomes ErrUnauthorized", func(t *testing.T) {
		got := Err(&lj.RequestError{Status: http.StatusUnauthorized, Type: "urn:example:unauth", Detail: "expired"})
		if !errors.Is(got, ErrUnauthorized) {
			t.Fatalf("got %v, want ErrUnauthorized", got)
		}
	})

	t.Run("preflight status 0", func(t *testing.T) {
		cases := []struct {
			name string
			in   *lj.RequestError
			want string
		}{
			{
				name: "missing capability",
				in: &lj.RequestError{
					Type:   lj.ErrTypeUnknownCapability,
					Detail: "server does not support urn:ietf:params:jmap:sieve",
				},
				want: "jmap: server does not support urn:ietf:params:jmap:sieve",
			},
			{
				name: "missing capability with empty capabilities map",
				in: &lj.RequestError{
					Type:   lj.ErrTypeUnknownCapability,
					Detail: "session lists no capabilities at all, so it cannot say whether it supports urn:ietf:params:jmap:sieve",
				},
				want: "jmap: session lists no capabilities at all, so it cannot say whether it supports urn:ietf:params:jmap:sieve",
			},
			{
				name: "limit with detail",
				in: &lj.RequestError{
					Type:   lj.ErrTypeLimit,
					Limit:  "maxCallsInRequest",
					Detail: "request has 20 method calls, server allows 16",
				},
				want: "jmap: request has 20 method calls, server allows 16 (maxCallsInRequest)",
			},
			{
				name: "limit falls back to title when detail is empty",
				in: &lj.RequestError{
					Type:  lj.ErrTypeLimit,
					Limit: "maxSizeRequest",
					Title: "Request too large",
				},
				want: "jmap: Request too large (maxSizeRequest)",
			},
			{
				name: "detail only",
				in:   &lj.RequestError{Detail: "upload blocked"},
				want: "jmap: upload blocked",
			},
			{
				name: "empty preflight error",
				in:   &lj.RequestError{},
				want: "jmap: request refused",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := Err(tc.in)
				var he *HTTPError
				if errors.As(got, &he) {
					t.Fatalf("status 0 produced HTTPError: %v", got)
				}
				if got.Error() != tc.want {
					t.Fatalf("\n got %q\nwant %q", got.Error(), tc.want)
				}
			})
		}
	})

	t.Run("HTTP error with status", func(t *testing.T) {
		cases := []struct {
			name       string
			in         *lj.RequestError
			wantStatus int
			want       string
		}{
			{
				name:       "type and detail",
				in:         &lj.RequestError{Status: http.StatusTooManyRequests, Type: lj.ErrTypeLimit, Detail: "too many"},
				wantStatus: http.StatusTooManyRequests,
				want:       "jmap: HTTP 429 urn:ietf:params:jmap:error:limit: too many",
			},
			{
				name:       "title fallback and limit",
				in:         &lj.RequestError{Status: http.StatusBadRequest, Type: lj.ErrTypeLimit, Limit: "maxSizeRequest", Title: "Request too large"},
				wantStatus: http.StatusBadRequest,
				want:       "jmap: HTTP 400 urn:ietf:params:jmap:error:limit (maxSizeRequest): Request too large",
			},
			{
				name:       "status only",
				in:         &lj.RequestError{Status: http.StatusServiceUnavailable},
				wantStatus: http.StatusServiceUnavailable,
				want:       "jmap: HTTP 503",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := Err(tc.in)
				var he *HTTPError
				if !errors.As(got, &he) {
					t.Fatalf("got %T (%v), want *HTTPError", got, got)
				}
				if he.Status != tc.wantStatus || got.Error() != tc.want {
					t.Fatalf("status=%d msg=%q, want status=%d msg=%q", he.Status, got.Error(), tc.wantStatus, tc.want)
				}
			})
		}
	})

	t.Run("method error", func(t *testing.T) {
		got := Err(&lj.MethodError{Type: lj.ErrInvalidArguments, Description: "bad filter"})
		var me *MethodError
		if !errors.As(got, &me) || got.Error() != "jmap invalidArguments: bad filter" {
			t.Fatalf("got %T %q", got, got)
		}
		got = Err(lj.MethodErrors{{Type: lj.ErrUnknownMethod}})
		if !errors.As(got, &me) || got.Error() != "jmap unknownMethod" {
			t.Fatalf("got %T %q", got, got)
		}
	})

	t.Run("set errors list all failures sorted", func(t *testing.T) {
		se := &lj.SetErrors{Failures: []lj.SetFailure{
			{Key: "b", Err: lj.SetError{Type: "notFound"}},
			{Key: "a", Err: lj.SetError{Type: "invalidProperties", Description: "bad address", Properties: []string{"from", "to"}}},
		}}
		want := "jmap: a: invalidProperties (bad address) properties=from,to; b: notFound"
		if got := Err(se); got.Error() != want {
			t.Fatalf("\n got %q\nwant %q", got.Error(), want)
		}
	})

	t.Run("combined set error and cascade method error puts set error first", func(t *testing.T) {
		se := &lj.SetErrors{Failures: []lj.SetFailure{
			{Key: "draft", Err: lj.SetError{Type: "invalidProperties", Description: "missing from", Properties: []string{"from"}}},
		}}
		me := lj.MethodErrors{{CallID: "submit", MethodName: "EmailSubmission/set", Type: lj.ErrInvalidResultRef}}
		got := Err(errors.Join(me, se))
		want := "jmap: draft: invalidProperties (missing from) properties=from; jmap invalidResultReference"
		if got.Error() != want {
			t.Fatalf("\n got %q\nwant %q", got.Error(), want)
		}
		var outME *MethodError
		if !errors.As(got, &outME) || outME.Type != lj.ErrInvalidResultRef {
			t.Fatalf("MethodError not preserved: %v", got)
		}
		if idxSet, idxMethod := strings.Index(got.Error(), "invalidProperties"), strings.Index(got.Error(), "invalidResultReference"); idxSet < 0 || idxMethod < 0 || idxSet > idxMethod {
			t.Fatalf("root cause SetError must precede cascade MethodError: %q", got.Error())
		}
	})

	t.Run("pass-through", func(t *testing.T) {
		orig := errors.New("dial tcp: connection refused")
		if got := Err(orig); got != orig {
			t.Fatalf("got %v, want %v", got, orig)
		}
	})
}
