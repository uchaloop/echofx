package echofx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/uchaloop/echofx"
)

type locationSerializer struct {
	echo.DefaultJSONSerializer
	isCommitted   bool
	errSerializer error
}

func TestResponseDefaults(t *testing.T) {
	t.Parallel()

	e, h := makeApp(t)
	raw, err := h.WithOptions(echofx.WithRawResponse())
	if err != nil {
		t.Fatal(err)
	}

	get := func(context.Context) ([]int, error) { return []int{1}, nil }
	list := func(context.Context, int64, int64) ([]int, int64, error) { return nil, 0, nil }

	e.GET("/raw", raw.OK(get))
	e.GET("/items", h.OK(get))
	e.GET("/page", h.Page().OKWithTotal(list))
	e.GET("/offset", h.Offset().OKWithTotal(list))
	e.GET("/cursor", h.Cursor[int64]().OK(service{}.History))

	tests := []struct {
		path string
		want string
	}{
		{path: "/raw", want: `[1]`},
		{path: "/items", want: `{"data":[1]}`},
		{path: "/page", want: `{"data":{"list":[],"total":0}}`},
		{path: "/offset", want: `{"data":{"list":[],"total":0}}`},
		{path: "/cursor", want: `{"data":{"list":[{"id":1,"name":""}],"next":20,"isNextAvailable":true}}`},
	}

	for _, tt := range tests {
		checkList(t, e, tt.path, http.StatusOK, tt.want)
	}
}

func TestResponseSelection(t *testing.T) {
	e, h := makeApp(
		t,
		echofx.WithResponseFor(func(order) string { return "overridden" }),
		echofx.WithResponseFor(wrap[order]),
		echofx.WithResponseFor(func(page echofx.PageList[order]) int64 {
			if page.List == nil {
				t.Fatal("nil list")
			}

			return page.Total
		}),
		echofx.WithResponseFor(func(page echofx.CursorList[order, int64]) int64 {
			return page.Next
		}),

		echofx.WithResponse(func(any) string { return "fallback" }),
	)
	e.GET("/order", h.OK(func(context.Context) (order, error) { return order{ID: 1}, nil }))
	e.GET("/other", h.OK(func(context.Context) (string, error) { return "other", nil }))
	e.GET(
		"/manual/:id",
		h.Custom(bindID).Handle(
			service{}.Get,
			func(c *echo.Context, v order) error { return c.JSON(http.StatusOK, v.ID) },
		),
	)
	e.GET(
		"/page/:id",
		h.Custom(bindID).Query[filter]().Page().OKWithTotal(
			func(_ context.Context, id int64, f filter, n, offset int64) ([]order, int64, error) {
				if id != 9 || f.Name != "x" || n != 5 || offset != 10 {
					t.Fatal(id, f, n, offset)
				}

				return nil, 11, nil
			}),
	)
	e.GET("/cursor", h.Cursor[int64]().OK(service{}.History))

	tests := []struct {
		path string
		want string
	}{
		{path: "/order", want: `{"data":{"id":1,"name":""}}`},
		{path: "/other", want: `"fallback"`},
		{path: "/manual/2", want: "2"},
		{path: "/page/9?name=x&page=3&limit=5", want: "11"},
		{path: "/cursor?cursor=20&limit=5", want: "25"},
	}

	for _, tt := range tests {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != tt.want {
			t.Errorf("%s got %d %s", tt.path, w.Code, w.Body)
		}
	}
}

func TestResponseInheritance(t *testing.T) {
	t.Parallel()

	type page = echofx.PageList[int]
	exact := echofx.WithResponseFor(func(page) string { return "exact" })
	clear := echofx.WithResponseFor[page, string](nil)
	raw := echofx.WithRawResponse()
	defaults := echofx.WithDefaultResponse()
	e, parent := makeApp(t, exact, echofx.WithResponse(func(any) string { return "fallback" }))
	list := func(context.Context, int64, int64) ([]int, int64, error) { return nil, 7, nil }

	tests := []struct {
		path string
		opts []echofx.HandlerOption
		want string
	}{
		{path: "/raw", opts: []echofx.HandlerOption{raw}, want: `{"list":[],"total":7}`},
		{path: "/default", opts: []echofx.HandlerOption{defaults}, want: `{"data":{"list":[],"total":7}}`},
		{path: "/override", opts: []echofx.HandlerOption{raw, exact}, want: `"exact"`},
		{path: "/fallback", opts: []echofx.HandlerOption{clear}, want: `"fallback"`},
		{
			path: "/clear",
			opts: []echofx.HandlerOption{clear, echofx.WithResponse[string](nil)},
			want: `{"data":{"list":[],"total":7}}`,
		},
		{path: "/parent", opts: nil, want: `"exact"`},
	}

	for _, tt := range tests {
		local, err := parent.WithOptions(tt.opts...)
		if err != nil {
			t.Fatal(err)
		}
		e.GET(tt.path, local.Offset().OKWithTotal(list))
		checkList(t, e, tt.path, http.StatusOK, tt.want)
	}

	local, err := parent.WithOptions(raw)
	if err != nil {
		t.Fatal(err)
	}
	child, err := local.WithOptions(defaults)
	if err != nil {
		t.Fatal(err)
	}
	e.GET("/cursor", local.Cursor[int64]().OK(service{}.History))
	e.GET("/items", child.OK(func(context.Context) ([]int, error) { return nil, nil }))
	e.GET("/window", child.Page().OK(func(context.Context, int64, int64) ([]int, error) { return nil, nil }))
	checkList(t, e, "/cursor", http.StatusOK, `{"list":[{"id":1,"name":""}],"next":20,"isNextAvailable":true}`)
	checkList(t, e, "/items", http.StatusOK, `{"data":null}`)
	checkList(t, e, "/window", http.StatusOK, `{"data":[]}`)
}

func TestLocationOnSerializationFailure(t *testing.T) {
	e, h := makeApp(t)
	e.POST(
		"/",
		h.Created(
			func(context.Context) (chan int, error) {
				return make(chan int), nil
			},
			func(chan int) string {
				return "/order/1"
			},
		),
	)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", nil))
	if w.Code != http.StatusInternalServerError || len(w.Result().Header.Get("Location")) != 0 {
		t.Fatal(w.Code, w.Header())
	}
}

func (s locationSerializer) Serialize(c *echo.Context, value any, indent string) error {
	if _, ok := value.(echofx.BaseResponse[int]); !ok {
		return s.DefaultJSONSerializer.Serialize(c, value, indent)
	}
	if s.isCommitted {
		if err := s.DefaultJSONSerializer.Serialize(c, value, indent); err != nil {
			return err
		}
	}
	if s.errSerializer != nil {
		return s.errSerializer
	}
	panic("serializer failed")
}

func TestLocationOnWriteFailure(t *testing.T) {
	formatter := echofx.WithResponseFor(func(int) int { panic("formatter failed") })
	errSerializer := errors.New("serializer failed")

	tests := []struct {
		name        string
		option      echofx.HandlerOption
		serializer  echo.JSONSerializer
		isCommitted bool
	}{
		{name: "formatter panic", option: formatter},
		{name: "serializer panic", serializer: locationSerializer{}},
		{name: "serializer error", serializer: locationSerializer{errSerializer: errSerializer}},
		{name: "late panic", serializer: locationSerializer{isCommitted: true}, isCommitted: true},
		{
			name: "late error",
			serializer: locationSerializer{
				isCommitted:   true,
				errSerializer: errSerializer,
			},
			isCommitted: true,
		},
	}
	run := func(context.Context) (int, error) { return 1, nil }
	location := func(int) string { return "/orders/1" }
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, h := configuredApp(t, echofx.Params{Echo: echo.Config{JSONSerializer: tt.serializer}}, tt.option)
			app.Use(middleware.RecoverWithConfig(middleware.RecoverConfig{DisableStackAll: true}))
			app.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
				return func(c *echo.Context) error {
					if c.QueryParam("previous") == "1" {
						c.Response().Header().Set(echo.HeaderLocation, "/previous")
					}

					return next(c)
				}
			})
			app.POST("/created", h.Created(run, location))
			app.POST("/accepted", h.Accepted(run, location))
			routes := []struct {
				path   string
				status int
			}{
				{path: "/created", status: http.StatusCreated},
				{path: "/accepted", status: http.StatusAccepted},
			}

			for _, route := range routes {
				for _, previous := range []string{"", "/previous"} {
					target := route.path
					if len(previous) != 0 {
						target += "?previous=1"
					}
					w := httptest.NewRecorder()
					app.ServeHTTP(w, httptest.NewRequest(http.MethodPost, target, nil))
					wantStatus, wantLocation := http.StatusInternalServerError, previous
					if tt.isCommitted {
						wantStatus, wantLocation = route.status, "/orders/1"
					}
					sent := w.Result().Header.Get(echo.HeaderLocation)
					current := w.Header().Get(echo.HeaderLocation)
					if w.Code != wantStatus || sent != wantLocation || current != wantLocation {
						t.Errorf(
							"%s: status %d, sent %q, current %q, want %d and %q",
							target,
							w.Code,
							sent,
							current,
							wantStatus,
							wantLocation,
						)
					}
				}
			}
		})
	}
}
