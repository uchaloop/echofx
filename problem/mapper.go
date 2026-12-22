package problem

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
)

// Rule maps a matching error to a public Problem Details document.
//
// Rules are created by WhenIs, WhenAs, or When. Mapper evaluates them in the
// order supplied to MakeMapper and uses the first match.
type Rule struct {
	apply     func(error) (Problem, bool)
	configErr error
}

// Mapper converts errors to request-specific Problem Details documents.
type Mapper struct {
	rules []Rule
}

// MakeMapper creates an ordered error mapper. It returns an error when a rule
// is not configured correctly.
func MakeMapper(rules ...Rule) (*Mapper, error) {
	for index, rule := range rules {
		if rule.configErr != nil {
			return nil, fmt.Errorf("rule %d: %w", index, rule.configErr)
		}

		if rule.apply == nil {
			return nil, fmt.Errorf("rule %d has no matcher", index)
		}
	}

	return &Mapper{rules: slices.Clone(rules)}, nil
}

// Map returns the first match or a safe internal problem.
func (m *Mapper) Map(r *http.Request, err error) Problem {
	if mapped, ok := m.MapKnown(r, err); ok {
		return mapped
	}

	return Internal(r)
}

// MapKnown gives explicit transport errors precedence over ordered rules.
// A failed match lets an adapter apply its native fallback.
func (m *Mapper) MapKnown(r *http.Request, err error) (Problem, bool) {
	if explicit, ok := errors.AsType[*Problem](err); ok {
		if explicit == nil {
			return Internal(r), true
		}

		return render(r, *explicit), true
	}
	if m != nil {
		for _, rule := range m.rules {
			if result, ok := rule.apply(err); ok {
				return render(r, result), true
			}
		}
	}

	return Problem{}, false
}

func render(r *http.Request, p Problem) Problem {
	if err := validateProblem(p); err != nil {
		return Internal(r)
	}

	return p.document(requestInstance(r))
}

// WhenIs creates a rule using errors.Is. It therefore matches both target and
// errors that wrap target.
func WhenIs(target error, document Problem) Rule {
	if target == nil {
		return Rule{configErr: fmt.Errorf("errors.Is target is nil")}
	}

	if err := validateProblem(document); err != nil {
		return Rule{configErr: err}
	}

	document = document.clone()

	return Rule{apply: func(err error) (Problem, bool) {
		return document, errors.Is(err, target)
	}}
}

// WhenAs creates a rule using errors.AsType. makeProblem receives the matched
// typed error and may derive safe public details from it.
func WhenAs[E error](makeProblem func(E) Problem) Rule {
	if makeProblem == nil {
		return Rule{configErr: fmt.Errorf("errors.AsType problem function is nil")}
	}

	return Rule{apply: func(err error) (Problem, bool) {
		target, ok := errors.AsType[E](err)
		if !ok {
			return Problem{}, false
		}

		return makeProblem(target), true
	}}
}

// When creates a rule for application-specific classification. The callback
// returns a problem and true when it handled err.
func When(match func(error) (Problem, bool)) Rule {
	if match == nil {
		return Rule{configErr: fmt.Errorf("match function is nil")}
	}

	return Rule{apply: match}
}

func validateProblem(document Problem) error {
	if document.Status < http.StatusBadRequest || document.Status > 599 {
		return fmt.Errorf("problem status must be between 400 and 599, got %d", document.Status)
	}

	return nil
}

func requestInstance(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}

	path := r.URL.EscapedPath()
	if len(path) == 0 {
		return "/"
	}

	return path
}

// NotFound maps a missing resource to 404.
func NotFound(target error, code string) Rule {
	return WhenIs(target, Make(http.StatusNotFound, code))
}

// Conflict maps a state conflict to 409.
func Conflict(target error, code string) Rule {
	return WhenIs(target, Make(http.StatusConflict, code))
}

// BadRequest maps a malformed request to 400.
func BadRequest(target error, code string) Rule {
	return WhenIs(target, Make(http.StatusBadRequest, code))
}

// Forbidden maps a permission failure to 403.
func Forbidden(target error, code string) Rule {
	return WhenIs(target, Make(http.StatusForbidden, code))
}

// UnprocessableEntity maps a semantic input error to 422.
func UnprocessableEntity(target error, code string) Rule {
	return WhenIs(target, Make(http.StatusUnprocessableEntity, code))
}
