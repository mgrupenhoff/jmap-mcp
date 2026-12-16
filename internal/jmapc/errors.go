package jmapc

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	lj "github.com/linyows/jmapc"
)

// ErrUnauthorized means the mail server rejected the credentials.
var ErrUnauthorized = errors.New("the mail server rejected the authorization; reconnect the account")

// MethodError is a JMAP method-level error (RFC 8620 §3.6.2).
type MethodError struct {
	Type        string
	Description string
}

func (e *MethodError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("jmap %s: %s", e.Type, e.Description)
	}
	return "jmap " + e.Type
}

// HTTPError is a request-level failure, decoded from an RFC 7807 problem when present.
type HTTPError struct {
	Status int
	Type   string
	Limit  string
	Detail string
}

func (e *HTTPError) Error() string {
	msg := fmt.Sprintf("jmap: HTTP %d", e.Status)
	if e.Type != "" {
		msg += " " + e.Type
	}
	if e.Limit != "" {
		msg += " (" + e.Limit + ")"
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

// Err rewords an error of github.com/linyows/jmapc for the tools: HTTP failures become
// HTTPError (or ErrUnauthorized on 401), preflight RequestErrors with no status drop the
// HTTP prefix, method errors become MethodError, and the records a /set refused are all
// listed ahead of any cascade method error. Other errors pass unchanged.
func Err(err error) error {
	if err == nil {
		return nil
	}
	var re *lj.RequestError
	if errors.As(err, &re) {
		return requestError(re)
	}
	var se *lj.SetErrors
	var me *lj.MethodError
	hasSet := errors.As(err, &se)
	hasMethod := errors.As(err, &me)
	switch {
	case hasSet && hasMethod:
		return fmt.Errorf("%w; %w", setErrors(se), &MethodError{Type: me.Type, Description: me.Description})
	case hasSet:
		return setErrors(se)
	case hasMethod:
		return &MethodError{Type: me.Type, Description: me.Description}
	default:
		return err
	}
}

// requestError rewords a request-level error. Status 0 means one of jmapc's own checks
// (a missing capability, a server limit) refused the request before it was sent.
func requestError(re *lj.RequestError) error {
	if re.Status == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	detail := cmp.Or(re.Detail, re.Title)
	if re.Status == 0 {
		msg := "jmap: " + cmp.Or(detail, re.Type, "request refused")
		if re.Limit != "" {
			msg += " (" + re.Limit + ")"
		}
		return errors.New(msg)
	}
	return &HTTPError{Status: re.Status, Type: re.Type, Limit: re.Limit, Detail: detail}
}

// setErrors lists every refused record, where lj.SetErrors names only the first.
func setErrors(se *lj.SetErrors) error {
	msgs := make([]string, 0, len(se.Failures))
	for _, f := range se.Failures {
		msg := string(f.Key) + ": " + f.Err.Type
		if f.Err.Description != "" {
			msg += " (" + f.Err.Description + ")"
		}
		if len(f.Err.Properties) > 0 {
			msg += " properties=" + strings.Join(f.Err.Properties, ",")
		}
		msgs = append(msgs, msg)
	}
	sort.Strings(msgs)
	return errors.New("jmap: " + strings.Join(msgs, "; "))
}
