package echofx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx"
)

type orders interface {
	Get(context.Context, int64) (order, error)
	Update(context.Context, int64, order) (order, error)
	List(context.Context, filter, orderSort, int64, int64) ([]order, int64, error)
	History(context.Context, int64, int64) ([]order, int64, bool, error)
	Enqueue(context.Context, int64) error
}

type order struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type filter struct {
	Name string `query:"name"`
}

type sortBy string

type orderSort struct {
	field  sortBy
	isDesc bool
}

type service struct{}

func makeOrderSort(field sortBy, isDesc bool) orderSort {
	return orderSort{field: field, isDesc: isDesc}
}

func makeApp(t testing.TB, opts ...echofx.HandlerOption) (*echo.Echo, *echofx.Handler) {
	t.Helper()

	return configuredApp(t, echofx.Params{}, opts...)
}

func configuredApp(t testing.TB, p echofx.Params, opts ...echofx.HandlerOption) (*echo.Echo, *echofx.Handler) {
	t.Helper()

	e, h, err := echofx.MakeApp(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts) == 0 {
		return e, h
	}

	h, err = h.WithOptions(opts...)
	if err != nil {
		t.Fatal(err)
	}

	return e, h
}

func bindID(c *echo.Context) (int64, error) {
	type params struct {
		ID int64 `param:"id"`
	}

	p, err := echofx.BindPath[params](c)
	if err != nil {
		return 0, err
	}

	return p.ID, nil
}

func (s sortBy) IsValid() bool { return s == "orderID" }

func register(g *echo.Group, h *echofx.Handler, s orders, auth echo.MiddlewareFunc) {
	g.GET(
		"/order",
		h.Query[filter]().
			Sort(makeOrderSort, echofx.Desc(sortBy("orderID"))).
			Page().
			OKWithTotal(s.List),
		auth,
	)
	g.GET("/order/:id", h.Custom(bindID).OK(s.Get))
	g.PATCH("/order/:id", h.Custom(bindID).Body[order]().OK(s.Update), auth)
	g.GET("/history", h.Cursor[int64]().OK(s.History))
	g.POST("/queue/:id", h.Custom(bindID).Empty(http.StatusOK, s.Enqueue))
}

func (service) Get(_ context.Context, id int64) (order, error) { return order{ID: id}, nil }
func (service) Update(_ context.Context, id int64, o order) (order, error) {
	o.ID = id

	return o, nil
}
func (service) Enqueue(context.Context, int64) error { return nil }
func (service) History(_ context.Context, cursor, limit int64) ([]order, int64, bool, error) {
	return []order{{ID: cursor + 1}}, cursor + limit, true, nil
}

func (service) List(_ context.Context, f filter, s orderSort, limit, offset int64) ([]order, int64, error) {
	if f.Name != "x" || s.field != "orderID" || !s.isDesc || limit != 10 || offset != 10 {
		return nil, 0, errors.New("wrong arguments")
	}

	return nil, 153, nil
}

func respond(data any) any { return echofx.BaseResponse[any]{Data: data} }

func auth(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if c.Request().Header.Get("X-Test") != "yes" {
			return c.NoContent(http.StatusForbidden)
		}

		return next(c)
	}
}

func TestRoutes(t *testing.T) {
	e, h := makeApp(t, echofx.WithResponse(respond))
	register(e.Group("/v1"), h, service{}, auth)

	tests := []struct {
		method, path, body string
		status             int
		want               string
	}{
		{
			method: http.MethodGet,
			path:   "/order/5",
			body:   "",
			status: http.StatusOK,
			want:   `{"data":{"id":5,"name":""}}`,
		},
		{method: http.MethodGet, path: "/order/abc", body: "", status: http.StatusBadRequest, want: ""},
		{
			method: http.MethodGet,
			path:   "/order?name=x&sort=orderID:desc&page=2&limit=10",
			body:   "",
			status: http.StatusOK,
			want:   `{"data":{"list":[],"total":153}}`,
		},
		{method: http.MethodGet, path: "/order?sort=bad:asc", body: "", status: http.StatusBadRequest, want: ""},
		{method: http.MethodGet, path: "/order?sort=orderID:other", body: "", status: http.StatusBadRequest, want: ""},
		{
			method: http.MethodGet,
			path:   "/order?page=9223372036854775807",
			body:   "",
			status: http.StatusBadRequest,
			want:   "",
		},
		{method: http.MethodGet, path: "/order?limit=101", body: "", status: http.StatusBadRequest, want: ""},
		{method: http.MethodGet, path: "/order?limit=1&limit=2", body: "", status: http.StatusBadRequest, want: ""},
		{method: http.MethodGet, path: "/order?page=0", body: "", status: http.StatusBadRequest, want: ""},
		{
			method: http.MethodGet,
			path:   "/history?cursor=20&limit=5",
			body:   "",
			status: http.StatusOK,
			want:   `{"data":{"list":[{"id":21,"name":""}],"next":25,"isNextAvailable":true}}`,
		},
		{
			method: http.MethodPatch,
			path:   "/order/7",
			body:   `{"name":"x","id":9}`,
			status: http.StatusOK,
			want:   `{"data":{"id":7,"name":"x"}}`,
		},
		{
			method: http.MethodPatch,
			path:   "/order/7",
			body:   `{"extra":1}`,
			status: http.StatusOK,
			want:   `{"data":{"id":7,"name":""}}`,
		},
		{method: http.MethodPatch, path: "/order/7", body: `{}{}`, status: http.StatusBadRequest, want: ""},
		{method: http.MethodPost, path: "/queue/7", body: "", status: http.StatusOK, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.method+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, "/v1"+tt.path, strings.NewReader(tt.body))
			r.Header.Set("X-Test", "yes")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			e.ServeHTTP(w, r)
			if w.Code != tt.status || (tt.status == http.StatusOK && strings.TrimSpace(w.Body.String()) != tt.want) {
				t.Fatalf("got %d %s", w.Code, w.Body.String())
			}
		})
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/order", nil))
	if w.Code != http.StatusForbidden {
		t.Fatal(w.Code)
	}
}

func TestParallelRoutes(t *testing.T) {
	e, h := makeApp(t)
	register(e.Group("/v1"), h, service{}, auth)
	for _, id := range []string{"1", "7", "109", "501"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			for range 100 {
				w := httptest.NewRecorder()
				e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/order/"+id, nil))
				if strings.TrimSpace(w.Body.String()) != `{"data":{"id":`+id+`,"name":""}}` {
					t.Fatal(w.Body.String())
				}
			}
		})
	}
}

func TestTerminals(t *testing.T) {
	e, h := makeApp(t)
	run := func(_ context.Context, v order) (order, error) { return v, nil }
	list := func(_ context.Context, n, offset int64) ([]int64, error) { return []int64{n, offset}, nil }
	e.GET("/zero", h.OK(func(context.Context) (int, error) { return 1, nil }))
	e.POST("/create", h.Body[order]().Created(run))
	e.POST("/async", h.Body[order]().Accepted(run))
	e.POST("/job", h.Body[order]().Accepted(run, func(order) string { return "/jobs/1" }))
	e.DELETE("/delete/:id", h.Custom(bindID).NoContent(service{}.Enqueue))
	e.GET("/page", h.Page().OK(list))
	e.GET("/offset", h.Offset().OK(list))

	tests := []struct {
		method, path string
		status       int
		want         string
	}{
		{method: http.MethodGet, path: "/zero", status: http.StatusOK, want: `{"data":1}`},
		{method: http.MethodPost, path: "/create", status: http.StatusCreated, want: `{"data":{"id":0,"name":""}}`},
		{method: http.MethodPost, path: "/async", status: http.StatusAccepted, want: `{"data":{"id":0,"name":""}}`},
		{method: http.MethodPost, path: "/job", status: http.StatusAccepted, want: `{"data":{"id":0,"name":""}}`},
		{method: http.MethodDelete, path: "/delete/1", status: http.StatusNoContent, want: ""},
		{method: http.MethodGet, path: "/page?page=2&limit=10", status: http.StatusOK, want: `{"data":[10,10]}`},
		{method: http.MethodGet, path: "/offset?offset=10&limit=10", status: http.StatusOK, want: `{"data":[10,10]}`},
	}

	for _, tt := range tests {
		r := httptest.NewRequest(tt.method, tt.path, strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if tt.path == "/job" && w.Header().Get("Location") != "/jobs/1" {
			t.Fatal(w.Header())
		}
		if w.Code != tt.status || strings.TrimSpace(w.Body.String()) != tt.want {
			t.Fatalf("%s: %d %s", tt.path, w.Code, w.Body.String())
		}
	}
}
