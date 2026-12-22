package echofx_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx"
	"github.com/uchaloop/echofx/problem"
)

type tenant struct {
	ID int64 `header:"X-Tenant" validate:"gt=0"`
}

func TestRegistrationPanics(t *testing.T) {
	_, h := makeApp(t)
	create := func(context.Context) (int, error) {
		t.Fatal("unexpected service call")

		return 0, nil
	}
	location := func(int) string { return "/order" }

	tests := []struct {
		name     string
		register func()
		want     string
	}{
		{
			name:     "bind then body",
			register: func() { h.Bind[order]().Body[order]() },
			want:     "cannot read the request body twice",
		},
		{
			name:     "body then body",
			register: func() { h.Body[order]().Body[order]() },
			want:     "cannot read the request body twice",
		},
		{
			name:     "nil binder",
			register: func() { h.Custom[int](nil) },
			want:     "Custom requires a non-nil binder",
		},
		{
			name:     "nil location",
			register: func() { h.Created(create, nil) },
			want:     "expected at most one non-nil Location function",
		},
		{
			name:     "duplicate location",
			register: func() { h.Created(create, location, location) },
			want:     "expected at most one non-nil Location function",
		},
		{
			name:     "nil total service",
			register: func() { h.Page().OKWithTotal[int](nil) },
			want:     "OKWithTotal requires non-nil callbacks",
		},
		{
			name:     "nil filtered total",
			register: func() { h.Query[filter]().Offset().OKWithTotal[int](nil) },
			want:     "OKWithTotal requires non-nil callbacks",
		},
		{
			name:     "nil pair total",
			register: func() { h.Custom(bindID).Query[filter]().Page().OKWithTotal[int](nil) },
			want:     "OKWithTotal requires non-nil callbacks",
		},
		{
			name:     "nil cursor service",
			register: func() { h.Cursor[int]().OK[int](nil) },
			want:     "OK requires non-nil callbacks",
		},
		{
			name:     "nil service",
			register: func() { h.OK[int](nil) },
			want:     "Handle requires non-nil callbacks",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if got := recover(); got != tt.want {
					t.Fatalf("registration panic = %v, want %q", got, tt.want)
				}
			}()
			tt.register()
		})
	}
}

func TestCombinedInputs(t *testing.T) {
	errDenied := errors.New("denied")
	calls, writes := 0, 0
	e, h := configuredApp(
		t,
		echofx.Params{Rules: []problem.Rule{problem.Forbidden(errDenied, "denied")}},
		echofx.WithResponseFor(func(v order) envelope[order] {
			writes++

			return envelope[order]{Data: v}
		}),
	)
	type params struct {
		id     int64
		header tenant
		filter filter
	}

	read := func(c *echo.Context) (params, error) {
		id, err := echo.PathParam[int64](c, "id")
		if err != nil {
			return params{}, err
		}

		header, err := echofx.BindHeaders[tenant](c)
		if err != nil {
			return params{}, err
		}

		f, err := echofx.BindQuery[filter](c)
		if err != nil {
			return params{}, err
		}

		return params{id: id, header: header, filter: f}, nil
	}
	run := func(_ context.Context, req params, input order) (order, error) {
		calls++
		if req.id != 7 || req.header.ID != 8 || req.filter.Name != "query" || input.Name != "body" {
			t.Fatal("incorrect argument order")
		}
		if input.ID == 1 {
			return order{}, errDenied
		}

		return order{ID: req.id, Name: req.filter.Name}, nil
	}
	e.POST("/:id", h.Custom(read).Body[order]().Created(run, func(order) string { return "/order/7" }))

	tests := []struct {
		header, body          string
		status, calls, writes int
	}{
		{header: "0", body: "{", status: http.StatusBadRequest, calls: 0, writes: 0},
		{header: "8", body: "{", status: http.StatusBadRequest, calls: 0, writes: 0},
		{header: "8", body: `{"id":1,"name":"body"}`, status: http.StatusForbidden, calls: 1, writes: 0},
		{header: "8", body: `{"name":"body"}`, status: http.StatusCreated, calls: 2, writes: 1},
	}

	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodPost, "/7?name=query", strings.NewReader(tt.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Tenant", tt.header)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Code != tt.status || calls != tt.calls || writes != tt.writes {
			t.Fatalf("status %d calls %d writes %d body %s", w.Code, calls, writes, w.Body)
		}
		if w.Code == http.StatusCreated {
			if w.Header().Get("Location") != "/order/7" ||
				strings.TrimSpace(w.Body.String()) != `{"data":{"id":7,"name":"query"}}` {
				t.Fatal(w.Header(), w.Body)
			}
		} else if len(w.Header().Get("Location")) != 0 {
			t.Fatal("unexpected location")
		}
	}
}

func TestPairStopsAtFirstFailure(t *testing.T) {
	e, h := makeApp(t)
	calls := 0
	last := func(*echo.Context) (int, error) {
		calls++

		return 1, nil
	}
	type params struct {
		ID   int64  `param:"id"`
		Name string `query:"name"`
	}

	e.DELETE(
		"/:id",
		h.Bind[params]().Custom(last).NoContent(
			func(_ context.Context, v params, n int) error {
				if v.ID != 5 || v.Name != "x" || n != 1 {
					t.Fatal(v, n)
				}

				return nil
			}),
	)

	tests := []struct {
		path          string
		status, calls int
	}{
		{
			path:   "/invalid",
			status: http.StatusBadRequest,
			calls:  0,
		},
		{
			path:   "/5?name=x",
			status: http.StatusNoContent,
			calls:  1,
		},
	}

	for _, tt := range tests {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, tt.path, nil))
		if w.Code != tt.status || calls != tt.calls {
			t.Fatal(w.Code, calls)
		}
	}
}

func TestEmptyChain(t *testing.T) {
	e, h := makeApp(t)
	value := func(n int) echofx.Binder[int] {
		return func(*echo.Context) (int, error) { return n, nil }
	}
	one := h.Custom(value(1))
	two := one.Custom(value(2))

	var got []int

	e.DELETE(
		"/one",
		one.NoContent(func(_ context.Context, a int) error {
			got = []int{a}

			return nil
		}),
	)
	e.DELETE(
		"/two",
		two.NoContent(func(_ context.Context, a, b int) error {
			got = []int{a, b}

			return nil
		}),
	)
	e.DELETE(
		"/accepted",
		two.Empty(
			http.StatusAccepted,
			func(_ context.Context, a, b int) error {
				got = []int{a, b}

				return nil
			},
		),
	)
	e.DELETE(
		"/failure",
		two.NoContent(func(context.Context, int, int) error {
			return echo.NewHTTPError(http.StatusConflict, "conflict")
		}),
	)

	tests := []struct {
		path   string
		status int
		want   []int
	}{
		{path: "/one", status: http.StatusNoContent, want: []int{1}},
		{path: "/two", status: http.StatusNoContent, want: []int{1, 2}},
		{path: "/accepted", status: http.StatusAccepted, want: []int{1, 2}},
		{path: "/failure", status: http.StatusConflict, want: nil},
	}

	for _, tt := range tests {
		got = nil
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, tt.path, nil))
		if w.Code != tt.status ||
			!slices.Equal(got, tt.want) ||
			(tt.status < http.StatusMultipleChoices && w.Body.Len() != 0) {
			t.Errorf("%s: status=%d args=%v body=%s", tt.path, w.Code, got, w.Body)
		}
	}
}

func TestNoInputCommands(t *testing.T) {
	app, h := makeApp(t)
	calls := 0
	run := func(context.Context) error {
		calls++

		return nil
	}
	app.POST("/accepted", h.Empty(http.StatusAccepted, run))
	app.POST("/empty", h.NoContent(run))
	app.POST("/failure", h.NoContent(func(context.Context) error {
		calls++

		return echo.NewHTTPError(http.StatusConflict, "conflict")
	}))

	tests := []struct {
		path   string
		status int
	}{
		{path: "/accepted", status: http.StatusAccepted},
		{path: "/empty", status: http.StatusNoContent},
		{path: "/failure", status: http.StatusConflict},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			calls = 0
			w := httptest.NewRecorder()
			app.ServeHTTP(w, httptest.NewRequest(http.MethodPost, tt.path, nil))
			if calls != 1 || w.Code != tt.status || (tt.status < http.StatusBadRequest && w.Body.Len() != 0) {
				t.Fatal(calls, w.Code, w.Body.String())
			}
		})
	}
}

func TestPairAccepted(t *testing.T) {
	app, h := makeApp(t)
	run := func(_ context.Context, id int64, input order) (order, error) {
		input.ID = id

		return input, nil
	}
	app.POST("/:id", h.Custom(echofx.BindID[int64]).Body[order]().Accepted(run, func(item order) string {
		return fmt.Sprintf("/jobs/%d", item.ID)
	}))
	req := httptest.NewRequest(http.MethodPost, "/7", strings.NewReader(`{"id":8,"name":"batch"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted || w.Header().Get(echo.HeaderLocation) != "/jobs/7" ||
		strings.TrimSpace(w.Body.String()) != `{"data":{"id":7,"name":"batch"}}` {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
}
