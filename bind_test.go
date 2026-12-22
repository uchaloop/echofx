package echofx_test

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/go-playground/validator/v10"
	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx"
	"github.com/uchaloop/echofx/problem"
)

type RecursiveFilter struct {
	*RecursiveFilter
	ID int `query:"id" param:"key" header:"X-Id"`
}

type FirstFilter struct {
	*SecondFilter
	ID int `query:"id" param:"key" header:"X-Id"`
}

type SecondFilter struct{ *FirstFilter }

type customFilter struct {
	ID int `query:"id" param:"key" header:"X-Id"`
}

type hiddenFilter struct {
	id string `query:"id" param:"key" header:"X-Id"`
	ID int    `query:"id" param:"key" header:"X-Id"`
}

type pathField string

type externalID int64

type bindField[T any] struct {
	ID T `query:"id" param:"key" header:"X-Id"`
}

type encodedID int
type encodedString string
type encodedList []int
type textList []uint
type multipleIDs []int
type multipleID int
type multiOnly int

func (*multiOnly) UnmarshalParams([]string) error { return errors.New("unexpected collection decoder") }

func (*encodedID) UnmarshalParam(raw string) error {
	if _, err := strconv.Atoi(raw); err != nil {
		return fmt.Errorf("decode ID: %w", err)
	}

	return nil
}

func (encodedString) UnmarshalParam(string) error { return strconv.ErrSyntax }

func (*encodedList) UnmarshalParam(string) error { return strconv.ErrSyntax }

func (*textList) UnmarshalText([]byte) error { return strconv.ErrSyntax }

func (*multipleIDs) UnmarshalParams([]string) error { return strconv.ErrSyntax }

func (*multipleID) UnmarshalParams([]string) error { return strconv.ErrSyntax }

func (*multipleID) UnmarshalParam(string) error { return errors.New("unexpected single decoder") }

func (*multipleID) UnmarshalText([]byte) error { return errors.New("unexpected text decoder") }

func (*customFilter) UnmarshalParam(string) error {
	return errors.New("unexpected custom binding")
}

type serializerCounter struct {
	echo.JSONSerializer
	calls int
}

func (s *serializerCounter) Deserialize(c *echo.Context, target any) error {
	s.calls++

	return s.JSONSerializer.Deserialize(c, target)
}

func TestBindQuerySkipsPrivateField(t *testing.T) {
	app, _ := makeApp(t)
	c := app.NewContext(httptest.NewRequest(http.MethodGet, "/?id=42", nil), httptest.NewRecorder())

	filter, err := echofx.BindQuery[hiddenFilter](c)
	if err != nil {
		t.Fatal(err)
	}
	if filter.ID != 42 || len(filter.id) != 0 {
		t.Errorf("got %+v, expected only ID to be set", filter)
	}
}

func TestBindErrorParam(t *testing.T) {
	type Base struct {
		ID int `query:"id" param:"key" header:"X-Id"`
	}
	type Other struct {
		ID string `query:"other" param:"other" header:"Other"`
	}
	type named struct{ Inner Base }
	type embedded struct{ Base }
	type shadow struct {
		Base
		ID string `query:"other" param:"other" header:"Other"`
	}
	type conflict struct {
		Other
		Base
	}
	type optional struct {
		*Base
		IsFlag bool `query:"id" param:"key" header:"X-Id"`
	}
	type pointer struct {
		Inner  *Base
		IsFlag bool `query:"id" param:"key" header:"X-Id"`
	}
	type list struct {
		IDs []int `query:"id" param:"key" header:"X-Id"`
	}
	type custom struct {
		Inner  customFilter
		IsFlag bool `query:"id" param:"key" header:"X-Id"`
	}
	type duplicate struct {
		Text  string `query:"id" param:"key" header:"X-Id"`
		Inner Base
	}
	const integer = " must be an integer"
	const boolean = " must be a boolean"

	tests := []struct {
		name        string
		check       func(*testing.T, string)
		requirement string
	}{
		{name: "flat", check: checkBindError[Base], requirement: integer},
		{name: "named", check: checkBindError[named], requirement: integer},
		{name: "embedded", check: checkBindError[embedded], requirement: integer},
		{name: "shadow", check: checkBindError[shadow], requirement: integer},
		{name: "conflict", check: checkBindError[conflict], requirement: integer},
		{name: "nil embedded pointer", check: checkBindError[optional], requirement: boolean},
		{name: "recursive", check: checkBindError[RecursiveFilter], requirement: integer},
		{name: "mutually recursive", check: checkBindError[FirstFilter], requirement: integer},
		{name: "hidden", check: checkBindError[hiddenFilter], requirement: integer},
		{name: "named pointer", check: checkBindError[pointer], requirement: boolean},
		{name: "slice", check: checkBindError[list], requirement: integer},
		{name: "custom decoder", check: checkBindError[custom], requirement: boolean},
		{name: "duplicate", check: checkBindError[duplicate], requirement: " has an invalid format"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.check(t, tt.requirement) })
	}
}

func TestBindErrorDecoder(t *testing.T) {
	const invalid = " has an invalid format"

	tests := []struct {
		name        string
		check       func(*testing.T, string)
		requirement string
	}{
		{name: "wrapped parse error", check: checkBindError[bindField[encodedID]], requirement: invalid},
		{name: "pointer", check: checkBindError[bindField[*encodedID]], requirement: invalid},
		{name: "value receiver", check: checkBindError[bindField[encodedString]], requirement: invalid},
		{name: "slice element", check: checkBindError[bindField[[]*encodedID]], requirement: invalid},
		{name: "slice decoder", check: checkBindError[bindField[encodedList]], requirement: invalid},
		{name: "text slice", check: checkBindError[bindField[textList]], requirement: invalid},
		{name: "multi", check: checkBindError[bindField[multipleIDs]], requirement: invalid},
		{name: "multi pointer", check: checkBindError[bindField[*multipleIDs]], requirement: invalid},
		{name: "decoder priority", check: checkBindError[bindField[multipleID]], requirement: invalid},
		{name: "plain elements", check: checkBindError[bindField[*[]*int]], requirement: " must be an integer"},
		{
			name:        "multi only on element",
			check:       checkBindError[bindField[[]multiOnly]],
			requirement: " must be an integer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.check(t, tt.requirement) })
	}
}

func checkBindError[T any](t *testing.T, requirement string) {
	app, _ := makeApp(t)

	tests := []struct {
		source echofx.BindSource
		name   string
		bind   echofx.Binder[T]
	}{
		{source: echofx.BindSourceQuery, name: "id", bind: echofx.BindQuery[T]},
		{source: echofx.BindSourceHeader, name: "X-Id", bind: echofx.BindHeaders[T]},
		{source: echofx.BindSourcePath, name: "key", bind: echofx.BindPath[T]},
	}

	for _, tt := range tests {
		t.Run(string(tt.source), func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/?ID=bad", nil)
			r.Header.Set("X-Id", "bad")
			c := app.NewContext(r, httptest.NewRecorder())
			c.SetPathValues(echo.PathValues{{Name: "key", Value: "bad"}})
			_, err := tt.bind(c)
			bind, ok := errors.AsType[*echofx.BindError](err)
			want := problem.InvalidParam{Path: tt.name, Code: "type", Message: tt.name + requirement}
			if !ok || bind.Source != tt.source || bind.Param != want {
				t.Fatalf("got %#v, want %s %+v", err, tt.source, want)
			}
			if echo.StatusCode(err) != http.StatusBadRequest || !errors.Is(err, strconv.ErrSyntax) {
				t.Errorf("expected HTTP 400 with original parse error, got %v", err)
			}
		})
	}
}

func TestBindErrorLiteralTag(t *testing.T) {
	type filter struct {
		ID int `query:"id,opt"`
	}
	app, _ := makeApp(t)
	c := app.NewContext(httptest.NewRequest(http.MethodGet, "/?id,opt=bad", nil), httptest.NewRecorder())
	_, err := echofx.BindQuery[filter](c)
	bind, ok := errors.AsType[*echofx.BindError](err)
	if !ok || bind.Param.Path != "id,opt" {
		t.Fatalf("unexpected bind error %#v", err)
	}
}

func (f *pathField) UnmarshalText(b []byte) error {
	*f = pathField(b)

	return nil
}

func (f pathField) IsValid() bool { return f == "price" }

func TestPathRules(t *testing.T) {
	t.Parallel()

	e, h := makeApp(t)
	type Item struct {
		ID int64 `param:"id" validate:"gt=0,lte=10"`
	}
	type selection struct {
		Item
		Field pathField `param:"field" validate:"enum"`
	}
	type named struct {
		Name string `param:"name" validate:"notblank"`
	}
	e.GET("/plain/:id", h.Custom(bindID).OK(func(_ context.Context, id int64) (int64, error) { return id, nil }))
	e.GET(
		"/items/:id",
		h.Custom(echofx.BindPath[Item]).OK(
			func(_ context.Context, p Item) (int64, error) { return p.ID, nil },
		),
	)
	e.GET(
		"/items/:id/:field",
		h.Custom(echofx.BindPath[selection]).OK(
			func(_ context.Context, p selection) (pathField, error) { return p.Field, nil },
		),
	)
	e.GET(
		"/name/:name",
		h.Custom(echofx.BindPath[named]).OK(
			func(_ context.Context, p named) (string, error) { return p.Name, nil },
		),
	)

	tests := []struct {
		path   string
		status int
		want   string
	}{
		{path: "/plain/-1", status: http.StatusOK, want: `"data":-1`},
		{path: "/items/1", status: http.StatusOK, want: `"data":1`},
		{path: "/items/0", status: http.StatusBadRequest, want: "id must be greater than 0"},
		{path: "/items/-1", status: http.StatusBadRequest, want: `"code":"gt"`},
		{path: "/items/11", status: http.StatusBadRequest, want: `"code":"lte"`},
		{path: "/items/abc", status: http.StatusBadRequest, want: `"code":"type"`},
		{path: "/items/0/price", status: http.StatusBadRequest, want: "id must be greater than 0"},
		{path: "/items/1/price", status: http.StatusOK, want: `"data":"price"`},
		{path: "/items/1/other", status: http.StatusBadRequest, want: `"path":"field"`},
		{path: "/name/%20", status: http.StatusBadRequest, want: "name must not be blank"},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
}

func TestBindID(t *testing.T) {
	t.Parallel()

	type idInt int
	type idInt8 int8
	type idInt16 int16
	type idInt32 int32
	type idInt64 int64
	type idUint uint
	type idUint8 uint8
	type idUint16 uint16
	type idUint32 uint32
	type idUint64 uint64

	checkID(t, echofx.BindID[int])
	checkID(t, echofx.BindID[int8])
	checkID(t, echofx.BindID[int16])
	checkID(t, echofx.BindID[int32])
	checkID(t, echofx.BindID[int64])
	checkID(t, echofx.BindID[uint])
	checkID(t, echofx.BindID[uint8])
	checkID(t, echofx.BindID[uint16])
	checkID(t, echofx.BindID[uint32])
	checkID(t, echofx.BindID[uint64])
	checkID(t, echofx.BindID[idInt])
	checkID(t, echofx.BindID[idInt8])
	checkID(t, echofx.BindID[idInt16])
	checkID(t, echofx.BindID[idInt32])
	checkID(t, echofx.BindID[idInt64])
	checkID(t, echofx.BindID[idUint])
	checkID(t, echofx.BindID[idUint8])
	checkID(t, echofx.BindID[idUint16])
	checkID(t, echofx.BindID[idUint32])
	checkID(t, echofx.BindID[idUint64])
}

func checkID[T any](t *testing.T, bind echofx.Binder[T]) {
	t.Helper()

	typ := reflect.TypeFor[T]()
	t.Run(typ.Name(), func(t *testing.T) {
		app, h := makeApp(t)
		var calls int

		app.GET(
			"/:id",
			h.Custom(bind).OK(func(_ context.Context, id T) (T, error) {
				calls++

				return id, nil
			}),
		)

		bits := typ.Bits()
		negativeCode := "type"
		if typ.Kind() >= reflect.Int && typ.Kind() <= reflect.Int64 {
			bits--
			negativeCode = "gt"
		}
		overflow := new(big.Int).Lsh(big.NewInt(1), uint(bits))
		maxID := new(big.Int).Sub(overflow, big.NewInt(1)).String()
		checkList(t, app, "/1?id=2", http.StatusOK, `{"data":1}`)
		checkList(t, app, "/"+maxID, http.StatusOK, `{"data":`+maxID+"}")

		tests := []struct {
			value string
			code  string
		}{
			{value: "0", code: "gt"},
			{value: "-1", code: negativeCode},
			{value: "bad", code: "type"},
			{value: overflow.String(), code: "type"},
		}

		for _, tt := range tests {
			w := httptest.NewRecorder()
			app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/"+tt.value, nil))
			want := fmt.Sprintf(`"path":"id","code":%q`, tt.code)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), want) {
				t.Errorf("id %s: got %d %s", tt.value, w.Code, w.Body)
			}
		}
		if calls != 2 {
			t.Errorf("service calls = %d, want 2", calls)
		}
	})
}

func (id *externalID) UnmarshalText(raw []byte) error {
	switch string(raw) {
	case "product":
		*id = 42
	case "zero":
		*id = 0
	default:
		return errors.New("unknown ID")
	}

	return nil
}

func TestBindIDCustomDecoder(t *testing.T) {
	t.Parallel()

	app, h := makeApp(t)
	app.GET(
		"/:id",
		h.Custom(echofx.BindID[externalID]).OK(func(_ context.Context, id externalID) (externalID, error) {
			return id, nil
		}),
	)
	checkList(t, app, "/product", http.StatusOK, `{"data":42}`)
	checkList(t, app, "/zero", http.StatusBadRequest, "")
	checkList(t, app, "/bad", http.StatusBadRequest, "")
}

func TestPathErrorChain(t *testing.T) {
	t.Parallel()

	e, h := makeApp(t)
	var captured error

	e.HTTPErrorHandler = func(_ *echo.Context, err error) { captured = err }
	e.GET(
		"/:id",
		h.Custom(echofx.BindID[int64]).OK(func(context.Context, int64) (int, error) {
			t.Fatal("unexpected service call")

			return 0, nil
		}),
	)
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/0", nil))
	validation, ok := errors.AsType[*echofx.ValidationError](captured)
	if !ok {
		t.Fatal(captured)
	}
	assertInvalidFields(
		t,
		validation,
		problem.InvalidParam{
			Path:    "id",
			Code:    "gt",
			Message: "id must be greater than 0",
		},
	)
	if _, ok := errors.AsType[validator.ValidationErrors](captured); !ok {
		t.Fatal(captured)
	}
}

func TestBindQueryEmptyValues(t *testing.T) {
	app, _ := makeApp(t)
	c := app.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
	c.QueryParams()["id"] = nil
	filter, err := echofx.BindQuery[hiddenFilter](c)
	if err != nil || filter.ID != 0 {
		t.Fatalf("filter = %+v, error = %v", filter, err)
	}
}

func TestNativeMapBinding(t *testing.T) {
	app, _ := makeApp(t)
	tests := []struct {
		media  string
		body   string
		status int
	}{
		{status: http.StatusBadRequest},
		{media: echo.MIMEApplicationForm, body: "id=1", status: http.StatusBadRequest},
		{media: "Application/JSON", body: `{"id":2}`, status: http.StatusOK},
	}

	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodGet, "/?id=1", strings.NewReader(tt.body))
		r.Header.Set(echo.HeaderContentType, tt.media)
		c := app.NewContext(r, httptest.NewRecorder())
		var values map[string]int

		err := c.Bind(&values)
		if tt.status == http.StatusOK {
			if err != nil || values["id"] != 2 {
				t.Errorf("map = %v, error = %v", values, err)
			}

			continue
		}
		if echo.StatusCode(err) != tt.status {
			t.Errorf("%q: error = %v, want %d", tt.media, err, tt.status)
		}
	}
}

func TestJSONValues(t *testing.T) {
	type item struct {
		Name string `json:"name" validate:"required"`
	}
	e, h := makeApp(t)
	e.POST("/items", h.Body[[]item]().OK(func(_ context.Context, v []item) (int, error) { return len(v), nil }))
	e.POST(
		"/map",
		h.Body[map[string]int]().OK(func(_ context.Context, v map[string]int) (int, error) {
			return v["a"], nil
		}),
	)
	e.POST("/int", h.Body[int]().OK(func(_ context.Context, v int) (int, error) { return v, nil }))

	tests := []struct {
		path, body string
		status     int
		want       string
	}{
		{path: "/items", body: `[{"name":"x"}]`, status: http.StatusOK, want: "1"},
		{path: "/items", body: `[{"name":"x"},{}]`, status: http.StatusUnprocessableEntity, want: "[1].name"},
		{path: "/map", body: `{"a":2}`, status: http.StatusOK, want: "2"},
		{path: "/int", body: "3", status: http.StatusOK, want: "3"},
	}

	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
			t.Error(tt.path, w.Code, w.Body.String())
		}
	}
}

func TestNullableJSON(t *testing.T) {
	type input struct {
		Count *int `json:"count" validate:"required"`
	}
	e, h := makeApp(t)
	e.POST("/", h.Body[*input]().OK(func(_ context.Context, v *input) (bool, error) { return v == nil, nil }))

	tests := []struct {
		body   string
		status int
		want   string
	}{
		{body: "null", status: http.StatusOK, want: "true"},
		{body: "{}", status: http.StatusUnprocessableEntity, want: "required"},
		{body: `{"count":null}`, status: http.StatusUnprocessableEntity, want: "required"},
		{body: `{"count":0}`, status: http.StatusOK, want: "false"},
	}

	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
			t.Error(tt.body, w.Code, w.Body.String())
		}
	}
}

func TestBodySerializer(t *testing.T) {
	serializer := &serializerCounter{JSONSerializer: echo.DefaultJSONSerializer{}}
	e, h, err := echofx.MakeApp(echofx.Params{Echo: echo.Config{JSONSerializer: serializer}})
	if err != nil {
		t.Fatal(err)
	}
	e.POST("/", h.Body[int]().OK(func(_ context.Context, v int) (int, error) { return v, nil }))
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("42"))
	r.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	if w.Code != http.StatusOK || serializer.calls != 1 || !strings.Contains(w.Body.String(), "42") {
		t.Fatal(w.Code, serializer.calls, w.Body.String())
	}
}

func TestBindErrorMessage(t *testing.T) {
	var empty *echofx.BindError

	if empty.Error() != "bind request values" || empty.StatusCode() != 0 || empty.Unwrap() != nil {
		t.Fatal("unexpected nil binding error")
	}
	plain := &echofx.BindError{Source: echofx.BindSourceHeader}
	if plain.Error() != "bind header values" || plain.Unwrap() != nil {
		t.Fatal(plain)
	}

	app, _ := makeApp(t)
	c := app.NewContext(httptest.NewRequest(http.MethodGet, "/?id=bad", nil), httptest.NewRecorder())
	_, err := echofx.BindQuery[bindField[int]](c)
	bind, ok := errors.AsType[*echofx.BindError](err)
	if !ok || !errors.Is(err, strconv.ErrSyntax) || bind.Error() != "bind query values: "+bind.Unwrap().Error() {
		t.Fatalf("unexpected query error: %v", err)
	}
}
