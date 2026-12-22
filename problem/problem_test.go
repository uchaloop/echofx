package problem_test

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx/problem"
)

func TestProblemMapsTransportProblemAndPreservesCause(t *testing.T) {
	t.Parallel()

	errCause := errors.New("page size exceeds maximum")
	params := []problem.InvalidParam{{
		Path:    "size",
		Code:    "max",
		Message: "Value must be at most 100",
	}}

	mapper, err := problem.MakeMapper()
	if err != nil {
		t.Fatalf("make mapper: %v", err)
	}

	transportErr := problem.InvalidRequest(http.StatusUnprocessableEntity, params...).Wrap(errCause)
	params[0].Path = "changed"

	if !errors.Is(transportErr, errCause) {
		t.Fatalf("error = %v, want cause in chain", transportErr)
	}

	mapped := mapper.Map(nil, transportErr)
	if mapped.Status != http.StatusUnprocessableEntity || mapped.Code != "invalid_request" {
		t.Fatalf("problem = %+v, want invalid request 422", mapped)
	}

	if len(mapped.Errors) != 1 || mapped.Errors[0].Path != "size" {
		t.Fatalf("problem errors = %+v, want owned size error", mapped.Errors)
	}
}

func TestProblemOwnsResponseData(t *testing.T) {
	mapper, err := problem.MakeMapper()
	if err != nil {
		t.Fatal(err)
	}
	value := problem.Make(http.StatusUnauthorized, "")
	value.Header = http.Header{"Www-Authenticate": {"Bearer"}}
	value.Errors = []problem.InvalidParam{{Path: "field"}}
	source := value.Wrap(nil)
	first := mapper.Map(nil, source)
	first.Header["Www-Authenticate"][0] = "changed"
	first.Errors[0].Path = "changed"
	second := mapper.Map(nil, source)
	if second.Header.Get("WWW-Authenticate") != "Bearer" || second.Errors[0].Path != "field" {
		t.Fatal(second)
	}
}

func TestProblemWrap(t *testing.T) {
	t.Parallel()
	errFirst := errors.New("private first")
	errSecond := errors.New("private second")
	value := problem.Make(http.StatusConflict, "conflict")
	value.Header = http.Header{"X-Reason": {"source"}}
	value.Errors = []problem.InvalidParam{{Path: "price"}}
	original := value.Wrap(errFirst)
	replaced := original.Wrap(errSecond)
	replaced.Header["X-Reason"][0] = "changed"
	replaced.Errors[0].Path = "other"
	if !errors.Is(original, errFirst) || errors.Is(replaced, errFirst) || !errors.Is(replaced, errSecond) ||
		replaced.Error() != errSecond.Error() {
		t.Fatal("incorrect cause after Wrap")
	}
	if original.Header.Get("X-Reason") != "source" || original.Errors[0].Path != "price" {
		t.Fatal("Wrap mutated the original")
	}
	nested := problem.Make(http.StatusUnprocessableEntity, "outer").Wrap(original)
	got, ok := errors.AsType[*problem.Problem](fmt.Errorf("outer: %w", nested))
	if !ok || got != nested || !errors.Is(got, errFirst) || echo.StatusCode(got) != http.StatusUnprocessableEntity {
		t.Fatal(got)
	}
	native := got.ProblemError()
	native.Status = http.StatusBadRequest
	if got.Status != http.StatusUnprocessableEntity {
		t.Fatal("native error aliases the original")
	}
	var empty *problem.Problem

	if echo.StatusCode(empty) != 0 || empty.ProblemError() != nil || empty.Unwrap() != nil {
		t.Fatal("unexpected typed nil")
	}
}

func TestConcurrentProblemMapper(t *testing.T) {
	value := problem.InvalidRequest(http.StatusUnprocessableEntity, problem.InvalidParam{Path: "price"})
	value.Header = http.Header{"X-Reason": {"source"}}
	mapper, err := problem.MakeMapper()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 32 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			source := value.Wrap(nil)
			got := mapper.Map(nil, source)
			got.Header["X-Reason"][0] = "changed"
			got.Errors[0].Path = "changed"
			if source.Header.Get("X-Reason") != "source" || source.Errors[0].Path != "price" {
				t.Fatal("shared response data")
			}
		})
	}
}

func BenchmarkWrap(b *testing.B) {
	errCause := errors.New("private")

	for _, n := range []int{0, 1, 8} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			value := problem.InvalidRequest(http.StatusUnprocessableEntity, make([]problem.InvalidParam, n)...)

			b.ReportAllocs()

			for b.Loop() {
				if err := value.Wrap(errCause); err.Unwrap() != errCause {
					b.Fatal(err)
				}
			}
		})
	}
}
