// Package problem maps application errors to extended Echo Problem Details responses.
package problem

import (
	"net/http"
	"slices"

	"github.com/labstack/echo/v5"
)

var (
	_ echo.HTTPStatusCoder = (*Problem)(nil)
	_ echo.ProblemErrorer  = (*Problem)(nil)
)

// InvalidParam describes one invalid request value.
type InvalidParam struct {
	Path    string `json:"path"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

type base = echo.ProblemError

// Problem extends Echo's RFC 9457 document with a stable code and field errors.
// Type, Title, Status, Detail and Instance are promoted from echo.ProblemError.
// When writing a problem, echofx sets Content-Type and leaves Content-Length
// to the HTTP writer. Set Content-Encoding in Header only if the response
// writer or serializer applies that encoding.
// Return a pointer or use Wrap to give it precedence over domain rules.
type Problem struct {
	base

	Code   string         `json:"code,omitempty"`
	Errors []InvalidParam `json:"errors,omitempty"`
	Header http.Header    `json:"-"`

	cause error
}

// Make creates a problem for a rule or an explicit transport error.
// The mapper supplies missing type, title and instance when rendering the response.
func Make(status int, code string) Problem {
	return Problem{base: base{Status: status}, Code: code}
}

// InvalidRequest describes malformed parameters (400) or validation failures (422).
// The supplied parameters are shared until Wrap or mapping takes a snapshot.
func InvalidRequest(status int, params ...InvalidParam) Problem {
	p := Make(status, "invalid_request")
	p.Detail = "Request parameters are invalid"
	if status == http.StatusBadRequest {
		p.Detail = "Request parameters could not be decoded"
	}
	p.Errors = params

	return p
}

// Internal builds a safe fallback without running application rules.
func Internal(r *http.Request) Problem {
	return Make(http.StatusInternalServerError, "internal_error").document(requestInstance(r))
}

// Wrap returns an independent copy with err as its sole underlying cause.
func (p Problem) Wrap(err error) *Problem {
	p = p.clone()
	p.cause = err

	return &p
}

func (p Problem) clone() Problem {
	p.Header = p.Header.Clone()
	p.Errors = slices.Clone(p.Errors)

	return p
}

// Error preserves the cause for logging. The cause is excluded from JSON.
func (p *Problem) Error() string {
	if p == nil {
		return "HTTP problem"
	}
	if p.cause != nil {
		return p.cause.Error()
	}
	value := p.ProblemError()

	return value.Error()
}

// Unwrap returns the underlying error, if any.
func (p *Problem) Unwrap() error {
	if p == nil {
		return nil
	}

	return p.cause
}

// StatusCode implements echo.HTTPStatusCoder.
func (p *Problem) StatusCode() int {
	if p == nil {
		return 0
	}
	if p.Status < http.StatusBadRequest || p.Status > 599 {
		return http.StatusInternalServerError
	}

	return p.Status
}

// ProblemError returns an independent copy of the native Echo fields.
func (p *Problem) ProblemError() *echo.ProblemError {
	if p == nil {
		return nil
	}
	if p.StatusCode() != p.Status {
		return &echo.ProblemError{Status: http.StatusInternalServerError}
	}
	value := p.base
	if len(value.Title) == 0 {
		value.Title = http.StatusText(value.Status)
	}

	return &value
}

func (p Problem) document(instance string) Problem {
	if len(p.Type) == 0 {
		p.Type = "about:blank"
	}
	if len(p.Title) == 0 {
		p.Title = http.StatusText(p.Status)
	}
	if len(p.Instance) == 0 {
		p.Instance = instance
	}
	p.cause = nil

	return p.clone()
}
