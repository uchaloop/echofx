package echofx_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx"
	"github.com/uchaloop/echofx/problem"
)

type envelope[T any] struct {
	Data T `json:"data"`
}

type withMeta[T any] struct {
	Data T   `json:"data"`
	Meta any `json:"meta,omitempty"`
}

type paginationCase struct {
	name   string
	path   string
	status int
}

func makeBenchmarkReset(req *http.Request, w *httptest.ResponseRecorder) func() {
	original := req.Body
	base := *w
	base.Code = 0

	return func() {
		req.Body = original
		*w = base
		w.Body.Reset()
		clear(w.Header())
	}
}

func native(get func(context.Context, int64) (order, error), response func(any) any) echo.HandlerFunc {
	return func(c *echo.Context) error {
		id, err := echo.PathParam[int64](c, "id")
		if err != nil {
			return err
		}

		o, err := get(c.Request().Context(), id)
		if err != nil {
			return err
		}

		if response != nil {
			return c.JSON(http.StatusOK, response(o))
		}

		return c.JSON(http.StatusOK, o)
	}
}

func typed(c *echo.Context, value order) error {
	return c.JSON(http.StatusOK, struct {
		Data order `json:"data"`
	}{Data: value})
}

func wrap[T any](value T) envelope[T] { return envelope[T]{Data: value} }

func wrapMeta[T any](value T) withMeta[T] { return withMeta[T]{Data: value} }

func BenchmarkGet(b *testing.B) {
	var s orders = service{}

	tests := []struct {
		name   string
		format func(any) any
	}{
		{name: "Raw"},
		{name: "Wrapped", format: respond},
	}

	for _, tt := range tests {
		_, h := makeApp(b, echofx.WithRawResponse(), echofx.WithResponse(tt.format))
		_, special := makeApp(b, echofx.WithResponse(tt.format), echofx.WithResponseFor(wrap[order]))
		_, meta := makeApp(b, echofx.WithResponseFor(wrapMeta[order]))

		routes := []struct {
			name   string
			handle echo.HandlerFunc
		}{
			{name: "Native", handle: native(s.Get, tt.format)},
			{name: "Builder", handle: h.Custom(bindID).OK(s.Get)},
			{name: "TypedMeta", handle: meta.Custom(bindID).OK(s.Get)},
			{name: "TypedResponse", handle: special.Custom(bindID).OK(s.Get)},
			{name: "TypedWriter", handle: h.Custom(bindID).Handle(s.Get, typed)},
		}

		if tt.format == nil {
			routes = routes[:2]
		}

		for _, route := range routes {
			b.Run(tt.name+"/"+route.name, func(b *testing.B) {
				e, _ := makeApp(b)
				e.GET("/order/:id", route.handle)
				r := httptest.NewRequest(http.MethodGet, "/order/123", nil)
				w := httptest.NewRecorder()
				reset := makeBenchmarkReset(r, w)
				e.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					b.Fatal(w.Code)
				}

				want := `{"id":123,"name":""}`
				if tt.format != nil {
					want = `{"data":` + want + "}"
				}

				if w.Body.String() != want+"\n" {
					b.Fatal(w.Body.String())
				}

				b.ReportAllocs()

				for b.Loop() {
					reset()
					e.ServeHTTP(w, r)
				}
			})
		}
	}
}

func BenchmarkRequests(b *testing.B) {
	type item struct {
		Name string `json:"name" validate:"required"`
	}

	save := func(_ context.Context, v item) (item, error) { return v, nil }
	list := func(_ context.Context, f filter, n, offset int64) ([]item, int64, error) {
		return []item{{Name: f.Name}}, 20, nil
	}

	tests := []struct {
		name   string
		method string
		url    string
		body   string
		status int
	}{
		{name: "json", method: http.MethodPost, url: "/", body: `{"name":"abc"}`, status: http.StatusCreated},
		{name: "page", method: http.MethodGet, url: "/?page=2&limit=10&name=abc", status: http.StatusOK},
		{name: "malformed", method: http.MethodPost, url: "/", body: `{`, status: http.StatusBadRequest},
		{name: "invalid", method: http.MethodPost, url: "/", body: `{}`, status: http.StatusUnprocessableEntity},
	}

	for _, tt := range tests {
		b.Run(tt.name, func(b *testing.B) {
			e, h := makeApp(b)
			e.POST("/", h.Body[item]().Created(save))
			e.GET("/", h.Query[filter]().Page().OKWithTotal(list))
			r := httptest.NewRequest(tt.method, tt.url, strings.NewReader(tt.body))
			r.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			w := httptest.NewRecorder()
			reset := makeBenchmarkReset(r, w)
			e.ServeHTTP(w, r)
			if w.Code != tt.status {
				b.Fatal(w.Code, w.Body.String())
			}

			b.ReportAllocs()

			for b.Loop() {
				reset()
				if tt.method == http.MethodPost {
					r.Body = io.NopCloser(strings.NewReader(tt.body))
				}
				e.ServeHTTP(w, r)
			}
		})
	}
}

func BenchmarkValidateSlice(b *testing.B) {
	type item struct {
		Name string `validate:"required"`
	}

	v, err := echofx.MakeValidator()
	if err != nil {
		b.Fatal(err)
	}

	var items [100]item

	pointers := make([]*item, len(items))

	for i := range items {
		items[i].Name = "abc"
		pointers[i] = &items[i]
	}

	tests := []struct {
		name  string
		value any
	}{
		{name: "structs", value: items[:]},
		{name: "pointers", value: pointers},
		{name: "numbers", value: make([]int64, len(items))},
		{name: "strings", value: make([]string, len(items))},
	}

	for _, tt := range tests {
		b.Run(tt.name, func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				if err := v.Validate(tt.value); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkBindPath measures full HTTP dispatch with equivalent response bodies.
// Native and Plain accept zero. Function checks positivity directly.
// Struct is the local equivalent of BindID with the same validation tag.
func BenchmarkBindPath(b *testing.B) {
	type (
		productID int64

		params struct {
			ID int64 `param:"id" validate:"gt=0"`
		}
	)

	get := func(_ context.Context, id int64) (int64, error) { return id, nil }
	read := func(c *echo.Context) (int64, error) {
		id, err := echo.PathParam[int64](c, "id")
		if err != nil {
			return 0, problem.InvalidRequest(http.StatusBadRequest, problem.InvalidParam{
				Path:    "id",
				Code:    "type",
				Message: "id must be an integer",
			}).Wrap(err)
		}

		return id, nil
	}
	native := func(c *echo.Context) error {
		id, err := read(c)
		if err != nil {
			return err
		}

		return c.JSON(http.StatusOK, echofx.BaseResponse[int64]{Data: id})
	}
	positive := func(c *echo.Context) (int64, error) {
		id, err := read(c)
		if err != nil {
			return 0, err
		}

		if id <= 0 {
			return 0, problem.InvalidRequest(http.StatusBadRequest, problem.InvalidParam{
				Path:    "id",
				Code:    "gt",
				Message: "id must be greater than 0",
			}).Wrap(nil)
		}

		return id, nil
	}

	bindParams := func(c *echo.Context) (int64, error) {
		p, err := echofx.BindPath[params](c)
		if err != nil {
			return 0, err
		}

		return p.ID, nil
	}
	getNamed := func(_ context.Context, id productID) (int64, error) {
		return int64(id), nil
	}
	routes := []struct {
		name           string
		isPositiveOnly bool
		build          func(*echofx.Handler) echo.HandlerFunc
	}{
		{name: "Native", build: func(*echofx.Handler) echo.HandlerFunc { return native }},
		{name: "Plain", build: func(h *echofx.Handler) echo.HandlerFunc { return h.Custom(bindID).OK(get) }},
		{
			name:           "Function",
			isPositiveOnly: true,
			build:          func(h *echofx.Handler) echo.HandlerFunc { return h.Custom(positive).OK(get) },
		},
		{
			name:           "Struct",
			isPositiveOnly: true,
			build:          func(h *echofx.Handler) echo.HandlerFunc { return h.Custom(bindParams).OK(get) },
		},
		{
			name:           "BindID",
			isPositiveOnly: true,
			build:          func(h *echofx.Handler) echo.HandlerFunc { return h.Custom(echofx.BindID[int64]).OK(get) },
		},
		{
			name:           "NamedID",
			isPositiveOnly: true,
			build: func(h *echofx.Handler) echo.HandlerFunc {
				return h.Custom(echofx.BindID[productID]).OK(getNamed)
			},
		},
	}
	tests := []struct {
		name                    string
		path                    string
		status                  int
		isPositiveCheckRequired bool
	}{
		{name: "Valid", path: "/12345", status: http.StatusOK},
		{name: "Invalid", path: "/0", status: http.StatusBadRequest, isPositiveCheckRequired: true},
		{name: "Malformed", path: "/bad", status: http.StatusBadRequest},
		{name: "Negative", path: "/-1", status: http.StatusBadRequest, isPositiveCheckRequired: true},
		{name: "Overflow", path: "/9223372036854775808", status: http.StatusBadRequest},
	}

	for _, tt := range tests {
		var want string

		for _, route := range routes {
			if tt.isPositiveCheckRequired && !route.isPositiveOnly {
				continue
			}

			b.Run(tt.name+"/"+route.name, func(b *testing.B) {
				e, h := makeApp(b)
				e.GET("/:id", route.build(h))
				r := httptest.NewRequest(http.MethodGet, tt.path, nil)
				w := httptest.NewRecorder()
				e.ServeHTTP(w, r)
				body := w.Body.String()
				if len(want) == 0 {
					want = body
				}

				if w.Code != tt.status || body != want {
					b.Fatal(w.Code, w.Body, want)
				}

				benchmarkRequest(b, e, tt.path, tt.status)
			})
		}
	}
}

// BenchmarkListResponse includes routing, parameter binding and JSON serialization.
func BenchmarkListResponse(b *testing.B) {
	type product struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		Price int64  `json:"price"`
	}

	page := func(h *echofx.Handler, items []product) echo.HandlerFunc {
		return h.Page().OKWithTotal(func(context.Context, int64, int64) ([]product, int64, error) {
			return items, 200, nil
		})
	}
	offset := func(h *echofx.Handler, items []product) echo.HandlerFunc {
		return h.Offset().OKWithTotal(func(context.Context, int64, int64) ([]product, int64, error) {
			return items, 200, nil
		})
	}
	cursor := func(h *echofx.Handler, items []product) echo.HandlerFunc {
		return h.Cursor[int64]().OK(func(context.Context, int64, int64) ([]product, int64, bool, error) {
			return items, 123, true, nil
		})
	}
	tests := []struct {
		name  string
		size  int
		build func(*echofx.Handler, []product) echo.HandlerFunc
	}{
		{name: "Page1", size: 1, build: page},
		{name: "Offset1", size: 1, build: offset},
		{name: "Cursor1", size: 1, build: cursor},
		{name: "Page20", size: 20, build: page},
	}
	formats := []struct {
		name  string
		opts  []echofx.HandlerOption
		isRaw bool
	}{
		{name: "Default"},
		{
			name: "Exact",
			opts: []echofx.HandlerOption{
				echofx.WithResponseFor(wrap[echofx.PageList[product]]),
				echofx.WithResponseFor(wrap[echofx.CursorList[product, int64]]),
			},
		},
		{name: "Any", opts: []echofx.HandlerOption{echofx.WithResponse(respond)}},
		{name: "Raw", opts: []echofx.HandlerOption{echofx.WithRawResponse()}, isRaw: true},
	}

	for _, tt := range tests {
		items := make([]product, tt.size)
		for index := range items {
			items[index] = product{ID: int64(index + 1), Name: "Keyboard", Price: 125000}
		}

		var want string

		for _, format := range formats {
			b.Run(tt.name+"/"+format.name, func(b *testing.B) {
				e, h := makeApp(b, format.opts...)
				e.GET("/", tt.build(h, items))

				req := httptest.NewRequest(http.MethodGet, "/?limit=20", nil)
				w := httptest.NewRecorder()
				reset := makeBenchmarkReset(req, w)
				e.ServeHTTP(w, req)
				body := strings.TrimSpace(w.Body.String())
				if format.isRaw {
					body = `{"data":` + body + "}"
				}

				if len(want) == 0 {
					want = body
				}

				if w.Code != http.StatusOK || body != want {
					b.Fatal(w.Code, body, want)
				}

				b.ReportAllocs()

				for b.Loop() {
					reset()
					e.ServeHTTP(w, req)
				}
			})
		}
	}
}

func BenchmarkBind(b *testing.B) {
	type params struct {
		ID int64 `param:"id" query:"id" header:"Id" validate:"gt=0"`
	}

	app, _ := makeApp(b)

	tests := []struct {
		name string
		bind echofx.Binder[params]
	}{
		{name: "Query", bind: echofx.BindQuery[params]},
		{name: "Path", bind: echofx.BindPath[params]},
		{name: "Headers", bind: echofx.BindHeaders[params]},
	}

	for _, tt := range tests {
		b.Run(tt.name, func(b *testing.B) {
			r := httptest.NewRequest(http.MethodGet, "/1?id=1", nil)
			r.Header.Set("Id", "1")
			c := app.NewContext(r, httptest.NewRecorder())
			c.SetPathValues(echo.PathValues{{Name: "id", Value: "1"}})

			b.ReportAllocs()

			for b.Loop() {
				v, err := tt.bind(c)
				if err != nil || v.ID != 1 {
					b.Fatalf("bind = %+v, %v", v, err)
				}
			}
		})
	}
}

func BenchmarkBindError(b *testing.B) {
	type (
		flat struct {
			ID int64 `query:"id"`
		}

		filter struct {
			Status     *string `query:"status"`
			CategoryID *int64  `query:"categoryId"`
			Name       string  `query:"name"`
			MinPrice   *int64  `query:"minPrice"`
			MaxPrice   *int64  `query:"maxPrice"`
		}

		nested struct{ Inner flat }
	)

	b.Run("Flat", func(b *testing.B) { benchmarkBindError[flat](b, "/?id=bad") })

	b.Run("Filter", func(b *testing.B) { benchmarkBindError[filter](b, "/?maxPrice=bad") })

	b.Run("Nested", func(b *testing.B) { benchmarkBindError[nested](b, "/?id=bad") })

	b.Run("Param", func(b *testing.B) { benchmarkBindError[bindField[encodedID]](b, "/?id=bad") })
	b.Run("Params", func(b *testing.B) { benchmarkBindError[bindField[multipleIDs]](b, "/?id=bad&id=1") })
	b.Run("TextSlice", func(b *testing.B) { benchmarkBindError[bindField[textList]](b, "/?id=bad") })
	b.Run("Element", func(b *testing.B) { benchmarkBindError[bindField[[]*encodedID]](b, "/?id=bad") })
}

func benchmarkBindError[T any](b *testing.B, path string) {
	app, _ := makeApp(b)

	tests := []struct {
		name string
		bind func(*echo.Context) error
	}{
		{
			name: "Echo",
			bind: func(c *echo.Context) error {
				var value T

				return echo.BindQueryParams(c, &value)
			},
		},
		{
			name: "Echofx",
			bind: func(c *echo.Context) error {
				if _, err := echofx.BindQuery[T](c); err != nil {
					return err
				}

				return nil
			},
		},
	}

	for _, tt := range tests {
		worker := func() func() {
			c := app.NewContext(httptest.NewRequest(http.MethodGet, path, nil), httptest.NewRecorder())

			return func() {
				if err := tt.bind(c); err == nil {
					b.Error("expected bind error")
				}
			}
		}

		b.Run(tt.name+"/Serial", func(b *testing.B) {
			run := worker()

			b.ReportAllocs()

			for b.Loop() {
				run()
			}
		})

		b.Run(tt.name+"/Parallel", func(b *testing.B) {
			b.ReportAllocs()

			b.RunParallel(func(pb *testing.PB) {
				run := worker()

				for pb.Next() {
					run()
				}
			})
		})
	}
}

func BenchmarkHTTPProblem(b *testing.B) {
	errNotFound := errors.New("missing")
	app, h := configuredApp(b, echofx.Params{Rules: []problem.Rule{problem.NotFound(errNotFound, "missing")}})
	app.GET("/domain", func(*echo.Context) error { return errNotFound })
	app.GET("/native", func(*echo.Context) error { return echo.ErrNotFound })
	app.GET("/explicit", func(*echo.Context) error {
		return problem.Make(http.StatusConflict, "explicit").Wrap(errNotFound)
	})

	type input struct {
		Name string `query:"name" validate:"required"`
	}

	run := func(context.Context, input) (int, error) { return 1, nil }
	app.GET("/query", h.Query[input]().OK(run))
	app.POST("/validation", h.Body[input]().OK(run))

	tests := []struct {
		path   string
		status int
	}{
		{path: "/domain", status: http.StatusNotFound},
		{path: "/native", status: http.StatusNotFound},
		{path: "/explicit", status: http.StatusConflict},
		{path: "/query", status: http.StatusBadRequest},
		{path: "/validation", status: http.StatusUnprocessableEntity},
	}

	for _, tt := range tests {
		b.Run(strings.TrimPrefix(tt.path, "/"), func(b *testing.B) {
			r := httptest.NewRequest(http.MethodGet, tt.path, nil)

			var body strings.Reader

			if tt.path == "/validation" {
				r = httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader("{}"))
				r.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
				r.Body = io.NopCloser(&body)
			}

			original := r.Body

			b.ReportAllocs()

			for b.Loop() {
				r.Body = original
				body.Reset("{}")
				w := httptest.NewRecorder()
				app.ServeHTTP(w, r)
				if w.Code != tt.status {
					b.Fatal(w.Code, w.Body)
				}
			}
		})
	}
}

func BenchmarkValidationPaths(b *testing.B) {
	type item struct {
		Name string `json:"name" validate:"required"`
	}

	type request struct {
		Items []item `json:"items" validate:"dive"`
	}

	v, err := echofx.MakeValidator()
	if err != nil {
		b.Fatal(err)
	}

	tests := []struct {
		name    string
		value   any
		isValid bool
	}{
		{name: "valid", value: &item{Name: "ok"}, isValid: true},
		{name: "field", value: &item{}},
		{name: "nested", value: &request{Items: []item{{}}}},
		{name: "multiple", value: &request{Items: []item{{}, {}, {}}}},
		{name: "rootSlice", value: [][]item{{{}}}},
	}

	for _, tt := range tests {
		b.Run(tt.name, func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				if err := v.Validate(tt.value); (err == nil) != tt.isValid {
					b.Fatalf("unexpected validation result: %v", err)
				}
			}
		})
	}
}

func BenchmarkPagination(b *testing.B) {
	app, h := makeApp(b)
	plain := func(_ context.Context, limit, offset int64) ([]int64, error) {
		return []int64{limit, offset}, nil
	}
	list := func(_ context.Context, f filter, limit, offset int64) ([]int64, int64, error) {
		return []int64{int64(len(f.Name)), limit, offset}, 99, nil
	}
	sorted := func(_ context.Context, f filter, terms []criterion, limit, offset int64) ([]int64, int64, error) {
		return []int64{int64(len(f.Name)), int64(len(terms)), limit, offset}, 99, nil
	}

	app.GET("/plain", h.Page().OK(plain))
	app.GET("/filter", h.Query[filter]().Page().OKWithTotal(list))
	app.GET("/sort", h.Query[filter]().SortMany(makeCriterion).Page().OKWithTotal(sorted))
	app.GET("/offset", h.Query[filter]().Offset().OKWithTotal(list))

	tests := []paginationCase{
		{name: "Page", path: "/plain?page=2&limit=10", status: http.StatusOK},
		{name: "Filter", path: "/filter?name=abc&page=2&limit=10", status: http.StatusOK},
		{name: "SortMany", path: "/sort?name=abc&sort=price:desc&sort=id:asc&page=2&limit=10", status: http.StatusOK},
		{name: "Offset", path: "/offset?name=abc&offset=10&limit=10", status: http.StatusOK},
		{name: "Invalid", path: "/plain?page=0&limit=10", status: http.StatusBadRequest},
	}

	benchmarkPagination(b, app, tests)
}

func BenchmarkCursor(b *testing.B) {
	type key struct{ Price, ID int64 }

	decode := func(token string) (key, error) {
		price, id, _ := strings.Cut(token, "+")
		p, err := strconv.ParseInt(price, 10, 64)
		if err != nil {
			return key{}, err
		}

		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return key{}, err
		}

		return key{Price: p, ID: n}, nil
	}
	encode := func(k key) (string, error) {
		return strconv.FormatInt(k.Price, 10) + "+" + strconv.FormatInt(k.ID, 10), nil
	}

	app, h := makeApp(b, echofx.WithCursorCodec(decode, encode))
	list := func(_ context.Context, cursor, limit int64) ([]int64, int64, bool, error) {
		return []int64{limit}, cursor, cursor != 0, nil
	}
	text := func(_ context.Context, cursor string, limit int64) ([]int64, string, bool, error) {
		return []int64{limit}, cursor, true, nil
	}
	sorted := func(
		_ context.Context,
		f filter,
		terms []criterion,
		cursor key,
		limit int64,
	) ([]int64, key, bool, error) {
		return []int64{int64(len(f.Name)), int64(len(terms)), limit}, cursor, true, nil
	}

	app.GET("/id", h.Cursor[int64]().OK(list))
	app.GET("/text", h.Cursor[string]().OK(text))
	app.GET("/sort", h.Query[filter]().SortMany(makeCriterion).Cursor[key]().OK(sorted))

	tests := []paginationCase{
		{name: "ID", path: "/id?cursor=9007199254740993&limit=10", status: http.StatusOK},
		{name: "Text", path: "/text?cursor=a%2Bb%2F%3D&limit=10", status: http.StatusOK},
		{
			name:   "Composite",
			path:   "/sort?name=abc&sort=price:desc&sort=id:asc&cursor=125%2B42&limit=10",
			status: http.StatusOK,
		},
		{name: "Invalid", path: "/id?cursor=bad", status: http.StatusBadRequest},
		{name: "Last", path: "/id?cursor=0", status: http.StatusOK},
	}

	benchmarkPagination(b, app, tests)
}

func benchmarkPagination(b *testing.B, app http.Handler, tests []paginationCase) {
	b.Helper()

	for _, tt := range tests {
		b.Run(tt.name, func(b *testing.B) {
			benchmarkRequest(b, app, tt.path, tt.status)
		})
	}
}

func BenchmarkNoInput(b *testing.B) {
	app, h := makeApp(b)
	app.GET("/ok", h.OK(func(context.Context) (int64, error) { return 42, nil }))
	app.GET("/empty", h.NoContent(func(context.Context) error { return nil }))

	tests := []paginationCase{
		{name: "OK", path: "/ok", status: http.StatusOK},
		{name: "Empty", path: "/empty", status: http.StatusNoContent},
	}

	benchmarkPagination(b, app, tests)
}

func benchmarkRequest(b *testing.B, app http.Handler, path string, status int) {
	b.Helper()

	worker := func() func() {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		reset := makeBenchmarkReset(req, w)

		return func() {
			reset()
			app.ServeHTTP(w, req)
			if w.Code != status {
				b.Errorf("unexpected status %d: %s", w.Code, w.Body)
			}
		}
	}

	b.Run("Serial", func(b *testing.B) {
		run := worker()

		b.ReportAllocs()

		for b.Loop() {
			run()
		}
	})

	b.Run("Parallel", func(b *testing.B) {
		b.ReportAllocs()

		b.RunParallel(func(pb *testing.PB) {
			run := worker()

			for pb.Next() {
				run()
			}
		})
	})
}
