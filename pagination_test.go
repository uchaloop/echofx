package echofx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/uchaloop/echofx"
)

type field string

type criterion struct {
	by     field
	isDesc bool
}

func makeCriterion(by field, isDesc bool) criterion { return criterion{by: by, isDesc: isDesc} }

func checkList(t *testing.T, app http.Handler, path string, status int, want string) {
	t.Helper()
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != status || len(want) != 0 && strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("%s got %d %s", path, w.Code, w.Body)
	}
}

func TestRoutePagination(t *testing.T) {
	app, h, err := echofx.MakeApp(
		echofx.Params{
			Config: echofx.Config{
				Pagination: echofx.PaginationConfig{LimitParam: "size", MaxOffset: 15},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	local, err := h.WithOptions(echofx.WithPagination(echofx.PaginationConfig{
		PageParam: "p", OffsetParam: "skip", MinLimit: 2, MaxLimit: 5,
	}))
	if err != nil {
		t.Fatal(err)
	}
	list := func(_ context.Context, n, offset int64) ([]int64, error) { return []int64{n, offset}, nil }
	app.GET("/local", local.Page().OK(list))
	app.GET("/offset", local.Offset().OK(list))
	app.GET("/default", h.Page().OK(list))

	tests := []struct {
		path   string
		status int
		want   string
	}{
		{path: "/default", status: http.StatusOK, want: `{"data":[20,0]}`},
		{path: "/default?page=2&size=10", status: http.StatusOK, want: `{"data":[10,10]}`},
		{path: "/local?p=4", status: http.StatusOK, want: `{"data":[5,15]}`},
		{path: "/local?p=5", status: http.StatusBadRequest, want: ""},
		{path: "/local?size=6", status: http.StatusBadRequest, want: ""},
		{path: "/local?size=1", status: http.StatusBadRequest, want: ""},
		{path: "/local?p=1&p=2", status: http.StatusBadRequest, want: ""},
		{path: "/offset?skip=7&size=3", status: http.StatusOK, want: `{"data":[3,7]}`},
		{path: "/offset?skip=15", status: http.StatusOK, want: `{"data":[5,15]}`},
		{path: "/offset?skip=", status: http.StatusBadRequest, want: ""},
		{path: "/offset?size=", status: http.StatusBadRequest, want: ""},
		{path: "/offset?skip=1&skip=2", status: http.StatusBadRequest, want: ""},
		{path: "/offset?skip=16", status: http.StatusBadRequest, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) { t.Parallel(); checkList(t, app, tt.path, tt.status, tt.want) })
	}
}

func TestPaginationConfiguration(t *testing.T) {
	_, h := makeApp(t)
	for _, p := range []echofx.PaginationConfig{
		{MinLimit: 2, MaxLimit: 1},
		{DefaultLimit: 10, MaxLimit: 2},
		{MinLimit: -1},
		{PageParam: "sort"},
		{LimitParam: " key"},
		{CursorParam: "page"},
	} {
		if _, _, err := echofx.MakeApp(echofx.Params{Config: echofx.Config{Pagination: p}}); err == nil {
			t.Fatal(p)
		}
		if _, err := h.WithOptions(echofx.WithPagination(p)); err == nil {
			t.Fatal(p)
		}
	}
	_, handler := makeApp(t)
	if _, err := handler.WithOptions(echofx.WithCursorCodec[int](nil, nil)); err == nil {
		t.Fatal("expected codec error")
	}
}

func (f field) IsValid() bool { return f == "price" || f == "id" }

func TestMultipleSort(t *testing.T) {
	app, h := makeApp(t, echofx.WithResponseFor(func(p echofx.PageList[int64]) []int64 { return p.List }))
	custom, err := h.WithOptions(echofx.WithSortParser(func(raw string) (string, bool, error) {
		return raw, false, nil
	}))
	if err != nil {
		t.Fatal(err)
	}

	local, err := custom.WithOptions(
		echofx.WithSortParser(nil),
		echofx.WithPagination(echofx.PaginationConfig{SortParam: "by"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	list := func(_ context.Context, f filter, terms []criterion, n, offset int64) ([]int64, int64, error) {
		calls++
		if f.Name != "x" || !slices.Equal(terms, []criterion{{by: "price", isDesc: true}, {by: "id", isDesc: false}}) {
			t.Fatal(f, terms)
		}

		return []int64{n, offset}, 12, nil
	}
	defaults := []echofx.SortKey[field]{echofx.Desc(field("price")), echofx.Asc(field("id"))}
	app.GET("/", local.Query[filter]().SortMany(makeCriterion, defaults...).Page().OKWithTotal(list))
	defaults[0] = echofx.Asc(field("id"))
	checkList(t, app, "/?name=x&page=2&limit=5", http.StatusOK, "[5,5]")
	checkList(t, app, "/?name=x&by=price:desc&by=id:asc&page=2&limit=5", http.StatusOK, "[5,5]")
	for _, v := range []string{"unknown:asc", "price", "id:other", ""} {
		checkList(t, app, "/?name=x&by=id:asc&by="+v, http.StatusBadRequest, "")
	}
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestIndependentSort(t *testing.T) {
	app, h := makeApp(t)
	app.GET(
		"/",
		h.Sort(
			makeCriterion,
			echofx.Desc(field("price")),
		).OK(func(_ context.Context, sort criterion) (bool, error) {
			return sort.by == "price" && sort.isDesc, nil
		}),
	)
	app.GET(
		"/page",
		h.Sort(
			makeCriterion,
			echofx.Desc(field("price")),
		).Page().OK(func(_ context.Context, sort criterion, n, offset int64) ([]int64, error) {
			return []int64{n, offset}, nil
		}),
	)
	app.GET(
		"/filter",
		h.Query[filter]().Sort(
			makeCriterion,
			echofx.Desc(field("price")),
		).OK(func(_ context.Context, f filter, sort criterion) (bool, error) {
			return sort.by == "id" && !sort.isDesc && f.Name == "abc", nil
		}),
	)
	checkList(t, app, "/", http.StatusOK, `{"data":true}`)
	checkList(t, app, "/?sort=price:desc", http.StatusOK, `{"data":true}`)
	checkList(t, app, "/?sort=unknown:asc", http.StatusBadRequest, "")
	checkList(t, app, "/page?sort=id:desc&page=2&limit=5", http.StatusOK, `{"data":[5,5]}`)
	checkList(t, app, "/filter?name=abc&sort=id:asc", http.StatusOK, `{"data":true}`)
}

func TestPaginationResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		options []echofx.HandlerOption
		plain   string
		total   string
	}{
		{name: "default", plain: `{"data":[]}`, total: `{"data":{"list":[],"total":0}}`},
		{
			name:    "raw",
			options: []echofx.HandlerOption{echofx.WithRawResponse()},
			plain:   "[]",
			total:   `{"list":[],"total":0}`,
		},
		{
			name: "typed",
			options: []echofx.HandlerOption{
				echofx.WithResponseFor(func(items []int) bool { return items != nil }),
				echofx.WithResponseFor(func(page echofx.PageList[int]) bool {
					return page.List != nil && page.Total == 0
				}),
			},
			plain: "true",
			total: "true",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, h := makeApp(t, tt.options...)
			app.GET(
				"/page",
				h.Page().OK(func(context.Context, int64, int64) ([]int, error) {
					return nil, nil
				}),
			)
			app.GET(
				"/offset",
				h.Offset().OKWithTotal(func(context.Context, int64, int64) ([]int, int64, error) {
					return nil, 0, nil
				}),
			)

			checkList(t, app, "/page", http.StatusOK, tt.plain)
			checkList(t, app, "/offset", http.StatusOK, tt.total)
		})
	}
}

func TestPaginationErrors(t *testing.T) {
	t.Parallel()

	app, h := makeApp(t)
	errList := errors.New("list failed")

	tests := []struct {
		name string
		err  error
	}{
		{name: "negative total"},
		{name: "service error takes precedence", err: errList},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			list := func(context.Context, int64, int64) ([]int, int64, error) {
				return nil, -1, tt.err
			}
			ctx := app.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
			err := h.Page().OKWithTotal(list)(ctx)
			if tt.err != nil {
				if !errors.Is(err, tt.err) {
					t.Fatalf("got %v, want %v", err, tt.err)
				}

				return
			}

			if err == nil || err.Error() != "negative total" {
				t.Fatalf("expected negative total error, got %v", err)
			}
		})
	}
}

func TestPairPagination(t *testing.T) {
	type filter struct {
		Category int64 `query:"category"`
	}

	app, h := makeApp(t)
	pair := h.Custom(echofx.BindID[int64]).Query[filter]()
	run := func(_ context.Context, id int64, f filter, limit, offset int64) ([]int64, error) {
		return []int64{id, f.Category, limit, offset}, nil
	}
	app.GET("/page/:id", pair.Page().OK(run))
	app.GET("/offset/:id", pair.Offset().OK(run))

	checkList(t, app, "/page/7?category=9&limit=5&page=3", http.StatusOK, `{"data":[7,9,5,10]}`)
	checkList(t, app, "/offset/7?category=9&limit=5&offset=3", http.StatusOK, `{"data":[7,9,5,3]}`)
}
