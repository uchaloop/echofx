package echofx_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx"
	"github.com/uchaloop/echofx/problem"
)

// ExampleMakeApp serves a request without starting an HTTP listener.
func ExampleMakeApp() {
	app, h, err := echofx.MakeApp(echofx.Params{})
	if err != nil {
		panic(err)
	}

	fetch := func(_ context.Context, id int64) (int64, error) {
		return id, nil
	}
	app.GET("/products/:id", h.Custom(echofx.BindID[int64]).OK(fetch))

	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/products/42", nil))
	fmt.Print(w.Body.String())
	// Output: {"data":42}
}

// ExampleHandler_Query validates a query parameter before calling the service.
func ExampleHandler_Query() {
	type filter struct {
		Category int64 `query:"category" validate:"gt=0"`
	}

	app, h, err := echofx.MakeApp(echofx.Params{})
	if err != nil {
		panic(err)
	}

	list := func(_ context.Context, f filter) ([]int64, error) {
		return []int64{f.Category}, nil
	}
	app.GET("/products", h.Query[filter]().OK(list))

	for _, path := range []string{"/products?category=9", "/products?category=0"} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		fmt.Println(w.Code)
	}
	// Output:
	// 200
	// 400
}

// ExampleHandler_Page returns a page of IDs and the total number of items.
func ExampleHandler_Page() {
	app, h, err := echofx.MakeApp(echofx.Params{})
	if err != nil {
		panic(err)
	}

	ids := []int64{10, 20, 30}
	list := func(_ context.Context, limit, offset int64) ([]int64, int64, error) {
		total := int64(len(ids))
		start := min(offset, total)

		return ids[start:min(start+limit, total)], total, nil
	}
	app.GET("/products", h.Page().OKWithTotal(list))

	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/products?page=2&limit=2", nil))
	fmt.Print(w.Body.String())
	// Output: {"data":{"list":[30],"total":3}}
}

// ExampleMakeErrorHandler maps a domain error on a standalone Echo router.
func ExampleMakeErrorHandler() {
	errMissing := errors.New("product missing")
	handler, err := echofx.MakeErrorHandler(problem.NotFound(errMissing, "product_missing"))
	if err != nil {
		panic(err)
	}

	app := echo.NewWithConfig(echo.Config{HTTPErrorHandler: handler})
	app.GET("/products/:id", func(*echo.Context) error {
		return errMissing
	})

	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/products/42", nil))

	var result struct {
		Code string `json:"code"`
	}

	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		panic(err)
	}
	fmt.Println(w.Code, result.Code)
	// Output: 404 product_missing
}

// ExampleWithCursorCodec preserves large integer IDs by encoding the cursor as a decimal string.
func ExampleWithCursorCodec() {
	decode := func(raw string) (int64, error) {
		return strconv.ParseInt(raw, 10, 64)
	}
	encode := func(id int64) (string, error) {
		return strconv.FormatInt(id, 10), nil
	}

	app, h, err := echofx.MakeApp(echofx.Params{})
	if err != nil {
		panic(err)
	}

	h, err = h.WithOptions(echofx.WithCursorCodec(decode, encode))
	if err != nil {
		panic(err)
	}

	list := func(_ context.Context, after, limit int64) ([]int, int64, bool, error) {
		return []int{1}, after + 1, true, nil
	}
	app.GET("/", h.Cursor[int64]().OK(list))

	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/?cursor=9007199254740992", nil))
	fmt.Print(w.Body.String())
	// Output: {"data":{"list":[1],"next":"9007199254740993","isNextAvailable":true}}
}
