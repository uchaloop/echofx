package echofx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx"
)

type cursorToken string

func TestCursorParseError(t *testing.T) {
	t.Parallel()

	app, h := makeApp(t)
	list := func(context.Context, int64, int64) ([]int, int64, bool, error) {
		t.Fatal("unexpected service call")

		return nil, 0, false, nil
	}
	handle := h.Cursor[int64]().OK(list)
	err := handle(app.NewContext(httptest.NewRequest(http.MethodGet, "/?cursor=bad", nil), httptest.NewRecorder()))
	bind, ok := errors.AsType[*echofx.BindError](err)
	if !ok || bind.Source != echofx.BindSourceQuery || bind.Param.Path != "cursor" || bind.Param.Code != "format" {
		t.Fatalf("unexpected cursor error: %v", err)
	}
	if !errors.Is(err, strconv.ErrSyntax) {
		t.Fatalf("missing parse cause: %v", err)
	}
	if _, ok := errors.AsType[*echo.BindingError](err); ok {
		t.Fatal("unexpected Echo binding wrapper")
	}

	app.GET("/", handle)
	for _, path := range []string{"/?cursor=", "/?cursor=bad", "/?cursor=1&cursor=2", "/?cursor=1&limit=0"} {
		checkList(t, app, path, http.StatusBadRequest, "")
	}
}

func (token *cursorToken) UnmarshalText(raw []byte) error {
	*token = cursorToken(raw)

	return nil
}

func (token cursorToken) MarshalText() ([]byte, error) {
	return []byte("out-" + token), nil
}

func TestCursorTextConversion(t *testing.T) {
	t.Parallel()

	app, h := makeApp(t)
	list := func(_ context.Context, token cursorToken, limit int64) ([]int, cursorToken, bool, error) {
		return nil, token, true, nil
	}
	app.GET("/", h.Cursor[cursorToken]().OK(list))
	const want = `{"data":{"list":[],"next":"out-a+b/=","isNextAvailable":true}}`

	checkList(t, app, "/?cursor=a%2Bb%2F%3D", http.StatusOK, want)
}

func TestCursorRoundTrip(t *testing.T) {
	type key struct{ Price, ID int }
	next := key{Price: 8, ID: 2}
	const token = "8+2/="
	encodes, calls := 0, 0
	decode := func(raw string) (key, error) {
		if raw != token {
			return key{}, errors.New("bad key")
		}

		return next, nil
	}
	encode := func(v key) (string, error) {
		encodes++
		if v != next {
			return "", errors.New("unexpected value")
		}

		return token, nil
	}
	app, h := makeApp(
		t,
		echofx.WithCursorCodec(decode, encode),
		echofx.WithDefaultResponse(),
		echofx.WithResponseFor(
			func(p echofx.CursorList[int, string]) string { return p.Next }),
		echofx.WithSortParser(func(v string) (string, bool, error) {
			name, isDesc := strings.CutPrefix(v, "-")

			return name, isDesc, nil
		}),
	)
	local, err := h.WithOptions(echofx.WithPagination(echofx.PaginationConfig{CursorParam: "after"}))
	if err != nil {
		t.Fatal(err)
	}
	list := func(_ context.Context, f filter, terms []criterion, after key, n int64) ([]int, key, bool, error) {
		calls++
		if !slices.Equal(terms, []criterion{{by: "price", isDesc: true}, {by: "id", isDesc: false}}) || n != 5 {
			t.Fatal(terms, n)
		}
		if after == (key{}) {
			return []int{1}, next, true, nil
		}
		if after != next {
			t.Fatal(after)
		}

		return []int{2}, next, false, nil
	}
	app.GET("/", local.Query[filter]().SortMany(makeCriterion).Cursor[key]().OK(list))
	const path = "/?limit=5&sort=-price&sort=id"
	checkList(t, app, path, http.StatusOK, `"8+2/="`)
	checkList(t, app, path+"&after="+url.QueryEscape(token), http.StatusOK, `""`)
	for _, raw := range []string{"", "bad", "bad&after=bad"} {
		checkList(t, app, path+"&after="+raw, http.StatusBadRequest, "")
	}
	if calls != 2 || encodes != 1 {
		t.Fatal(calls, encodes)
	}
}

func TestSortedCursor(t *testing.T) {
	app, h := makeApp(t, echofx.WithResponseFor(func(p echofx.CursorList[int64, int64]) []int64 { return p.List }))
	app.GET(
		"/",
		h.Query[filter]().Sort(makeCriterion, echofx.Desc(field("price"))).Cursor[int64]().OK(
			func(_ context.Context, f filter, sort criterion, after, n int64) ([]int64, int64, bool, error) {
				if sort.by != "id" || !sort.isDesc || f.Name != "abc" {
					t.Fatal(f, sort)
				}

				return []int64{after, n}, 0, false, nil
			}),
	)
	checkList(t, app, "/?name=abc&sort=id:desc&cursor=7&limit=9", http.StatusOK, "[7,9]")
	checkList(t, app, "/?sort=id:desc&sort=price:asc", http.StatusBadRequest, "")
}

func TestCursorEncoderFailure(t *testing.T) {
	for _, isFailure := range []bool{false, true} {
		app, h := makeApp(
			t,
			echofx.WithResponse(respond),
			echofx.WithCursorCodec(
				func(raw string) (string, error) { return raw, nil },
				func(string) (string, error) {
					if isFailure {
						return "", errors.New("private encoding detail")
					}

					return "", nil
				}),
		)
		app.GET(
			"/",
			h.Cursor[string]().OK(func(context.Context, string, int64) ([]int, string, bool, error) {
				return []int{1}, "private cursor", true, nil
			}),
		)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusInternalServerError ||
			strings.Contains(w.Body.String(), "private") ||
			!strings.Contains(w.Body.String(), "internal_error") {
			t.Fatal(w.Code, w.Body)
		}
	}
}

func TestNativeCursorContinuation(t *testing.T) {
	type token string

	app, h := makeApp(t, echofx.WithResponse(respond))
	app.GET(
		"/empty",
		h.Cursor[string]().OK(func(context.Context, string, int64) ([]int, string, bool, error) {
			return nil, "", true, nil
		}),
	)
	app.GET(
		"/named",
		h.Cursor[token]().OK(func(context.Context, token, int64) ([]int, token, bool, error) {
			return nil, "", true, nil
		}),
	)
	app.GET(
		"/last",
		h.Cursor[string]().OK(func(context.Context, string, int64) ([]int, string, bool, error) {
			return nil, "unused", false, nil
		}),
	)
	app.GET(
		"/zero",
		h.Cursor[int]().OK(func(context.Context, int, int64) ([]int, int, bool, error) {
			return nil, 0, true, nil
		}),
	)
	checkList(t, app, "/empty", http.StatusInternalServerError, "")
	checkList(t, app, "/named", http.StatusInternalServerError, "")
	checkList(t, app, "/last", http.StatusOK, `{"data":{"list":[],"next":"","isNextAvailable":false}}`)
	checkList(t, app, "/zero", http.StatusOK, `{"data":{"list":[],"next":0,"isNextAvailable":true}}`)
}
