package echofx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uchaloop/echofx"
)

func TestInvalidSettings(t *testing.T) {
	tests := []struct {
		cfg   echofx.Config
		field string
	}{
		{cfg: echofx.Config{ReadTimeout: -1}, field: "HTTP_READ_TIMEOUT"},
		{cfg: echofx.Config{Pagination: echofx.PaginationConfig{MaxOffset: -1}}, field: "MaxOffset"},
		{cfg: echofx.Config{Pagination: echofx.PaginationConfig{DefaultLimit: 101}}, field: "DefaultLimit"},
	}

	for _, tt := range tests {
		if err := tt.cfg.Validate(); err == nil || !strings.Contains(err.Error(), tt.field) {
			t.Errorf("%s: %v", tt.field, err)
		}
	}

}

func TestPaginationOptions(t *testing.T) {
	parseSort := func(v string) (string, bool, error) {
		field, isDesc := strings.CutPrefix(v, "-")

		return field, isDesc, nil
	}
	e, h := configuredApp(
		t,
		echofx.Params{
			Config: echofx.Config{
				Pagination: echofx.PaginationConfig{DefaultLimit: 5, MaxLimit: 10, MaxOffset: 15},
			},
		},
		echofx.WithResponse(respond),
		echofx.WithSortParser(parseSort),
	)
	e.GET(
		"/list",
		h.Query[filter]().
			Sort(makeOrderSort, echofx.Desc(sortBy("orderID"))).
			Offset().
			OKWithTotal(service{}.List),
	)
	e.GET(
		"/page",
		h.Page().OKWithTotal(func(_ context.Context, n, offset int64) ([]int64, int64, error) {
			return []int64{n, offset}, 16, nil
		}),
	)
	e.GET(
		"/cursor",
		h.Query[filter]().
			Cursor[string]().
			OK(func(_ context.Context, f filter, c string, n int64) ([]string, string, bool, error) {
				return []string{f.Name, c}, "next", true, nil
			}),
	)

	tests := []struct {
		path   string
		status int
		want   string
	}{
		{path: "/list?name=x&sort=-orderID&limit=10&offset=10", status: http.StatusOK, want: `"total":153`},
		{path: "/page?page=3", status: http.StatusOK, want: `"list":[5,10]`},
		{path: "/page?page=5", status: http.StatusBadRequest, want: ""},
		{path: "/cursor?name=x&cursor=abc", status: http.StatusOK, want: `"list":["x","abc"]`},
	}

	for _, tt := range tests {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
			t.Errorf("%s got %d %s", tt.path, w.Code, w.Body.String())
		}
	}
}
