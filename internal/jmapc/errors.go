package jmapc

import (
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
	Detail string
}

func (e *HTTPError) Error() string {
	msg := fmt.Sprintf("jmap: HTTP %d", e.Status)
	if e.Type != "" {
		msg += " " + e.Type
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

// Err rewords an error of github.com/linyows/jmapc for the tools: request and method
// errors become HTTPError and MethodError, a 401 becomes ErrUnauthorized, and the records
// a /set refused are all listed. Other errors, transport errors among them, pass unchanged.
func Err(err error) error {
	if err == nil {
		return nil
	}
	var re *lj.RequestError
	if errors.As(err, &re) {
		if re.Status == http.StatusUnauthorized {
			return ErrUnauthorized
		}
		return &HTTPError{Status: re.Status, Type: re.Type, Detail: re.Detail}
	}
	var me *lj.MethodError
	if errors.As(err, &me) {
		return &MethodError{Type: me.Type, Description: me.Description}
	}
	var se *lj.SetErrors
	if errors.As(err, &se) {
		return setErrors(se)
	}
	return err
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
