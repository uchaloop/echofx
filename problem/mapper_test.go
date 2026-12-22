package problem_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/uchaloop/echofx/problem"
)

var errWarehouseNotFound = errors.New("warehouse not found")

type validationError struct {
	field string
}

func (e *validationError) Error() string {
	return "validation failed for " + e.field
}

func TestMapperUsesFirstMatch(t *testing.T) {
	t.Parallel()

	mapper, err := problem.MakeMapper(
		problem.WhenIs(errWarehouseNotFound, problem.Make(http.StatusNotFound, "specific_not_found")),
		problem.When(func(err error) (problem.Problem, bool) {
			return problem.Make(http.StatusBadRequest, "generic_match"), errors.Is(err, errWarehouseNotFound)
		}),
	)
	if err != nil {
		t.Fatalf("make mapper: %v", err)
	}

	got := mapper.Map(
		httptest.NewRequest(http.MethodGet, "/warehouses/42", nil),
		fmt.Errorf("fetch warehouse: %w", errWarehouseNotFound),
	)
	if got.Status != http.StatusNotFound || got.Code != "specific_not_found" {
		t.Errorf("problem = %+v, want the first rule's 404 specific_not_found", got)
	}
}

func TestMapperMatchesTypedErrorAndBuildsValidationProblem(t *testing.T) {
	t.Parallel()

	mapper, err := problem.MakeMapper(
		problem.WhenAs[*validationError](func(err *validationError) problem.Problem {
			p := problem.Make(http.StatusUnprocessableEntity, "validation_error")
			p.Type = "https://example.test/problems/validation"
			p.Title = "Request validation failed"
			p.Errors = []problem.InvalidParam{{Path: err.field, Code: "required", Message: "Field is required"}}

			return p
		}),
	)
	if err != nil {
		t.Fatalf("make mapper: %v", err)
	}

	got := mapper.Map(
		httptest.NewRequest(http.MethodPost, "/warehouses", nil),
		fmt.Errorf("decode input: %w", &validationError{field: "name"}),
	)

	if got.Status != http.StatusUnprocessableEntity {
		t.Errorf("status = %d, want 422", got.Status)
	}

	if got.Code != "validation_error" {
		t.Errorf("code = %q, want validation_error", got.Code)
	}

	if len(got.Errors) != 1 {
		t.Fatalf("errors length = %d, want 1", len(got.Errors))
	}

	if got.Errors[0].Path != "name" {
		t.Errorf("error path = %q, want name", got.Errors[0].Path)
	}
}

func TestMapperHidesUnknownError(t *testing.T) {
	t.Parallel()

	mapper, err := problem.MakeMapper()
	if err != nil {
		t.Fatalf("make mapper: %v", err)
	}

	got := mapper.Map(
		httptest.NewRequest(http.MethodGet, "/warehouses", nil),
		errors.New("database password is secret"),
	)

	if got.Status != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", got.Status)
	}

	if got.Code != "internal_error" {
		t.Errorf("code = %q, want internal_error", got.Code)
	}

	if got.Title != http.StatusText(http.StatusInternalServerError) {
		t.Errorf("title = %q, want generic internal title", got.Title)
	}

	if len(got.Detail) != 0 {
		t.Errorf("detail = %q, want empty", got.Detail)
	}
}

func TestMapKnownDistinguishesExplicitRuleFromFallback(t *testing.T) {
	t.Parallel()

	mapper, err := problem.MakeMapper(problem.NotFound(errWarehouseNotFound, "warehouse_not_found"))
	if err != nil {
		t.Fatalf("make mapper: %v", err)
	}

	mapped, isMatched := mapper.MapKnown(nil, errWarehouseNotFound)
	if !isMatched || mapped.Status != http.StatusNotFound {
		t.Fatalf("known mapping = (%+v, %t), want matched 404", mapped, isMatched)
	}

	if mapped, isMatched := mapper.MapKnown(nil, errors.New("unknown")); isMatched || mapped.Status != 0 {
		t.Fatalf("unknown mapping = (%+v, %t), want zero and unmatched", mapped, isMatched)
	}
}

func TestMapperFallsBackWhenDynamicRuleReturnsInvalidProblem(t *testing.T) {
	t.Parallel()

	mapper, err := problem.MakeMapper(problem.When(func(error) (problem.Problem, bool) {
		p := problem.Make(http.StatusOK, "")
		p.Detail = "must not leak"

		return p, true
	}))
	if err != nil {
		t.Fatalf("make mapper: %v", err)
	}

	got := mapper.Map(nil, errors.New("source error"))
	if got.Status != http.StatusInternalServerError || len(got.Detail) != 0 {
		t.Fatalf("problem = %+v, want safe internal fallback", got)
	}
}

func TestMakeMapperRejectsInvalidRules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		rule problem.Rule
	}{
		{name: "nil target", rule: problem.WhenIs(nil, problem.Make(http.StatusNotFound, ""))},
		{name: "invalid status", rule: problem.WhenIs(errWarehouseNotFound, problem.Make(http.StatusOK, ""))},
		{name: "nil custom matcher", rule: problem.When(nil)},
		{name: "zero rule", rule: problem.Rule{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if _, err := problem.MakeMapper(tt.rule); err == nil {
				t.Fatal("MakeMapper succeeded, want configuration error")
			}
		})
	}
}

func TestProblemOwnsCopyOfRuleErrors(t *testing.T) {
	t.Parallel()

	params := []problem.InvalidParam{{Path: "name", Message: "required"}}
	mapper, err := problem.MakeMapper(
		problem.WhenIs(errWarehouseNotFound, problem.InvalidRequest(http.StatusBadRequest, params...)),
	)
	if err != nil {
		t.Fatalf("make mapper: %v", err)
	}

	got := mapper.Map(nil, errWarehouseNotFound)
	params[0].Path = "changed"

	if got.Errors[0].Path != "name" {
		t.Errorf("mapped error path = %q, want independent copy", got.Errors[0].Path)
	}
}

func BenchmarkMapper(b *testing.B) {
	r := httptest.NewRequest(http.MethodGet, "/products/1", nil)

	for _, n := range []int{1, 11, 50} {
		rules := make([]problem.Rule, n)
		targets := make([]error, n)

		for i := range rules {
			targets[i] = errors.New("conflict")
			rules[i] = problem.Conflict(targets[i], "conflict")
		}

		mapper, err := problem.MakeMapper(rules...)
		if err != nil {
			b.Fatal(err)
		}

		tests := []struct {
			name      string
			target    error
			isMatched bool
		}{
			{name: "first", target: targets[0], isMatched: true},
			{name: "last", target: targets[n-1], isMatched: true},
			{name: "miss", target: errors.New("unknown")},
		}

		for _, tt := range tests {
			b.Run(fmt.Sprintf("%d/%s", n, tt.name), func(b *testing.B) {
				wrapped := fmt.Errorf("service: %w", tt.target)

				b.ReportAllocs()

				for b.Loop() {
					if _, ok := mapper.MapKnown(r, wrapped); ok != tt.isMatched {
						b.Fatal(ok)
					}
				}
			})
		}
	}
}

func TestStatusRules(t *testing.T) {
	tests := []struct {
		name   string
		rule   func(error, string) problem.Rule
		status int
	}{
		{name: "bad request", rule: problem.BadRequest, status: http.StatusBadRequest},
		{name: "forbidden", rule: problem.Forbidden, status: http.StatusForbidden},
		{name: "not found", rule: problem.NotFound, status: http.StatusNotFound},
		{name: "conflict", rule: problem.Conflict, status: http.StatusConflict},
		{name: "unprocessable", rule: problem.UnprocessableEntity, status: http.StatusUnprocessableEntity},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := errors.New("private")
			mapper, err := problem.MakeMapper(tt.rule(target, "order_error"))
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/orders?token=private", nil)
			got := mapper.Map(req, fmt.Errorf("lookup: %w", target))
			if got.Status != tt.status || got.Code != "order_error" || got.Title != http.StatusText(tt.status) ||
				got.Detail != "" || got.Instance != "/orders" {
				t.Fatalf("unexpected problem: %+v", got)
			}
			if _, ok := mapper.MapKnown(req, errors.New("private")); ok {
				t.Fatal("matched unrelated error")
			}
		})
	}
}
