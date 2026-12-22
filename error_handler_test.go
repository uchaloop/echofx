package echofx_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/uchaloop/echofx"
	"github.com/uchaloop/echofx/problem"
)

type allowInput struct{}

type nativeDetails struct{ value *echo.ProblemError }

type indirectProblem struct{ provider echo.ProblemErrorer }

func (indirectProblem) Error() string { return "private cause" }

func (e indirectProblem) As(target any) bool {
	provider, ok := target.(*echo.ProblemErrorer)
	if !ok {
		return false
	}
	*provider = e.provider

	return true
}

func TestProblems(t *testing.T) {
	type input struct {
		Name string `json:"name" query:"name" validate:"required"`
	}
	errNotFound := errors.New("private data")
	e, h := configuredApp(t, echofx.Params{Rules: []problem.Rule{problem.NotFound(errNotFound, "order_missing")}})
	e.Use(middleware.BodyLimit(20))
	run := func(context.Context, input) (int, error) { return 0, errNotFound }
	e.GET("/", h.Query[input]().OK(run))
	e.POST("/", h.Body[input]().OK(run))

	tests := []struct {
		method, path, body, media string
		status                    int
		want                      string
	}{
		{
			method: http.MethodGet,
			path:   "/",
			body:   "",
			media:  "",
			status: http.StatusBadRequest,
			want:   "invalid_request",
		},
		{
			method: http.MethodGet,
			path:   "/?name=order",
			body:   "",
			media:  "",
			status: http.StatusNotFound,
			want:   "order_missing",
		},
		{
			method: http.MethodPost,
			path:   "/",
			body:   "{}",
			media:  "application/json",
			status: http.StatusUnprocessableEntity,
			want:   "invalid_request",
		},
		{
			method: http.MethodPost,
			path:   "/",
			body:   "{",
			media:  "application/json",
			status: http.StatusBadRequest,
			want:   "Bad Request",
		},
		{
			method: http.MethodPost,
			path:   "/",
			body:   "{}",
			media:  "text/plain",
			status: http.StatusUnsupportedMediaType,
			want:   "Unsupported Media Type",
		},
		{
			method: http.MethodPost,
			path:   "/",
			body:   strings.Repeat("x", 21),
			media:  "application/json",
			status: http.StatusRequestEntityTooLarge,
			want:   "413",
		},
	}

	for _, tt := range tests {
		r := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		r.Header.Set("Content-Type", tt.media)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != tt.status || !strings.Contains(body, tt.want) || strings.Contains(body, errNotFound.Error()) ||
			!strings.HasPrefix(w.Header().Get("Content-Type"), echo.MIMEApplicationProblemJSON) {
			t.Errorf("%s %s got %d %v %s", tt.method, tt.path, w.Code, w.Header(), body)
		}
	}
}

func TestProblemScopes(t *testing.T) {
	errNotFound := errors.New("missing")
	e, h := configuredApp(t, echofx.Params{Rules: []problem.Rule{problem.NotFound(errNotFound, "app")}})
	group, err := echofx.MakeProblemMiddleware(problem.Conflict(errNotFound, "group"))
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := echofx.MakeProblemMiddleware(problem.Forbidden(errNotFound, "endpoint"))
	if err != nil {
		t.Fatal(err)
	}
	route := h.OK(func(context.Context) (int, error) { return 0, errNotFound })
	e.GET("/app", route)
	g := e.Group("/v1", group)
	g.GET("/group", route)
	g.GET("/endpoint", route, endpoint)

	tests := []struct {
		path   string
		status int
	}{
		{path: "/app", status: http.StatusNotFound},
		{path: "/v1/group", status: http.StatusConflict},
		{path: "/v1/endpoint", status: http.StatusForbidden},
	}

	for _, tt := range tests {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
		if w.Code != tt.status {
			t.Errorf("%s got %d", tt.path, w.Code)
		}
	}
}

func TestErrorHandlerCalledOnce(t *testing.T) {
	for _, status := range []int{0, http.StatusNotFound, http.StatusServiceUnavailable} {
		calls := 0
		e, _ := configuredApp(
			t,
			echofx.Params{
				Rules: []problem.Rule{{}},
				Echo: echo.Config{
					HTTPErrorHandler: func(c *echo.Context, err error) {
						calls++
						if status != 0 {
							if err := c.NoContent(status); err != nil {
								t.Error(err)
							}
						}
					},
				},
			},
		)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/missing", nil))
		if calls != 1 || status != 0 && w.Code != status {
			t.Fatal(status, calls, w.Code)
		}
	}
}

func TestWrappedDomainError(t *testing.T) {
	errExpired := errors.New("private session details")
	session := problem.Make(http.StatusUnauthorized, "session_expired")
	session.Header = http.Header{"WWW-Authenticate": {"Bearer"}}
	e, h := configuredApp(
		t,
		echofx.Params{
			Rules: []problem.Rule{
				problem.WhenIs(errExpired, session),
				problem.Forbidden(errExpired, "later_rule"),
			},
		},
	)
	route := h.OK(func(context.Context) (int, error) { return 0, fmt.Errorf("service: %w", errExpired) })
	e.GET("/", route)
	e.HEAD("/", route)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(method, "/", nil))
		if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != "Bearer" ||
			w.Header().Get("Content-Type") != echo.MIMEApplicationProblemJSON {
			t.Errorf("%s: %d %v", method, w.Code, w.Header())
		}
		if method == http.MethodHead {
			if w.Body.Len() != 0 {
				t.Errorf("HEAD body: %s", w.Body)
			}
			continue
		}
		if !strings.Contains(w.Body.String(), "session_expired") ||
			strings.Contains(w.Body.String(), errExpired.Error()) {
			t.Error(w.Body)
		}
	}
}

func TestInputTypeMessages(t *testing.T) {
	type input struct {
		Count int `json:"count" query:"count"`
	}

	app, h := makeApp(t)
	run := func(context.Context, input) (int, error) {
		t.Fatal("invalid input reached service")

		return 0, nil
	}

	app.GET("/", h.Query[input]().OK(run))
	app.POST("/", h.Body[input]().OK(run))

	tests := []struct {
		method string
		path   string
		body   string
		code   string
	}{
		{method: http.MethodGet, path: "/?count=secret", code: "invalid_request"},
		{method: http.MethodPost, path: "/", body: `{"count":"secret"}`, code: ""},
	}

	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			res := httptest.NewRecorder()
			app.ServeHTTP(res, req)

			var doc problem.Problem

			if err := json.Unmarshal(res.Body.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}

			want := problem.InvalidParam{Path: "count", Code: "type", Message: "count must be an integer"}
			if res.Code != http.StatusBadRequest ||
				doc.Code != tt.code ||
				tt.method == http.MethodGet && (len(doc.Errors) != 1 || doc.Errors[0] != want) ||
				tt.method == http.MethodPost && len(doc.Errors) != 0 {
				t.Fatalf("unexpected response %d %s", res.Code, res.Body)
			}
			if strings.Contains(res.Body.String(), "secret") {
				t.Fatal("response contains rejected value")
			}
		})
	}
}

func (allowInput) Validate(any) error { return nil }

func TestModelValidationHTTP(t *testing.T) {
	run := func(context.Context, checkedInput) (int, error) { return 1, nil }
	app, h := makeApp(t)
	app.GET("/query", h.Query[checkedInput]().OK(run))
	app.GET("/headers", h.Custom(echofx.BindHeaders[checkedInput]).OK(run))
	app.GET("/path", h.Custom(echofx.BindPath[checkedInput]).OK(run))
	app.POST("/json", h.Body[checkedInput]().OK(run))
	app.POST("/bind", h.Bind[checkedInput]().OK(run))
	app.POST(
		"/batch",
		h.Body[[]checkedInput]().OK(func(context.Context, []checkedInput) (int, error) {
			return 1, nil
		}),
	)

	custom, ch := configuredApp(t, echofx.Params{Echo: echo.Config{Validator: allowInput{}}})
	custom.POST("/json", ch.Body[checkedInput]().OK(run))

	mapped, mh := configuredApp(t, echofx.Params{Rules: []problem.Rule{problem.Conflict(errModel, "model_conflict")}})
	mapped.GET("/query", mh.Query[checkedInput]().OK(run))
	mapped.POST("/json", mh.Body[checkedInput]().OK(run))

	tests := []struct {
		name   string
		app    *echo.Echo
		path   string
		body   string
		status int
		want   string
	}{
		{name: "query", app: app, path: "/query", body: "", status: http.StatusBadRequest, want: "invalid_request"},
		{name: "header", app: app, path: "/headers", body: "", status: http.StatusBadRequest, want: "invalid_request"},
		{name: "path", app: app, path: "/path", body: "", status: http.StatusBadRequest, want: "invalid_request"},
		{
			name:   "body",
			app:    app,
			path:   "/json",
			body:   "{}",
			status: http.StatusUnprocessableEntity,
			want:   "invalid_request",
		},
		{
			name:   "combined",
			app:    app,
			path:   "/bind",
			body:   "{}",
			status: http.StatusUnprocessableEntity,
			want:   "invalid_request",
		},
		{
			name:   "collection",
			app:    app,
			path:   "/batch",
			body:   `[{"count":1},{}]`,
			status: http.StatusUnprocessableEntity,
			want:   `"path":"[1]"`,
		},
		{name: "custom validator", app: custom, path: "/json", body: "{}", status: http.StatusOK, want: "1"},
		{
			name:   "query override",
			app:    mapped,
			path:   "/query",
			body:   "",
			status: http.StatusConflict,
			want:   "model_conflict",
		},
		{
			name:   "body override",
			app:    mapped,
			path:   "/json",
			body:   "{}",
			status: http.StatusConflict,
			want:   "model_conflict",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method := http.MethodGet
			if len(tt.body) != 0 {
				method = http.MethodPost
			}

			req := httptest.NewRequest(method, tt.path, strings.NewReader(tt.body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			res := httptest.NewRecorder()
			tt.app.ServeHTTP(res, req)

			body := res.Body.String()
			if res.Code != tt.status || !strings.Contains(body, tt.want) || strings.Contains(body, errModel.Error()) {
				t.Fatalf("unexpected response %d %s", res.Code, body)
			}
		})
	}
}

func (e nativeDetails) Error() string                    { return "private cause" }
func (e nativeDetails) ProblemError() *echo.ProblemError { return e.value }

func TestNativeProblemFallback(t *testing.T) {
	app := echo.New()
	handler, err := echofx.MakeErrorHandler()
	if err != nil {
		t.Fatal(err)
	}
	app.HTTPErrorHandler = handler
	native := &echo.ProblemError{
		Status:   http.StatusConflict,
		Type:     "/conflict",
		Title:    "Taken",
		Detail:   "public",
		Instance: "/case",
	}

	tests := []struct {
		name   string
		err    error
		status int
		detail string
	}{
		{name: "native", err: echo.ErrBadRequest.Wrap(native), status: http.StatusConflict, detail: "public"},
		{
			name: "provider",
			err: fmt.Errorf(
				"outer: %w",
				nativeDetails{
					value: native,
				},
			),
			status: http.StatusConflict,
			detail: "public",
		},
		{
			name:   "custom As",
			err:    indirectProblem{provider: nativeDetails{value: native}},
			status: http.StatusConflict,
			detail: "public",
		},
		{name: "nil provider", err: nativeDetails{}, status: http.StatusInternalServerError},
		{
			name:   "hidden message",
			err:    echo.NewHTTPError(http.StatusBadRequest, "private"),
			status: http.StatusBadRequest,
		},
		{name: "custom status", err: echo.NewHTTPError(499, "private"), status: 499},
		{name: "invalid status", err: echo.NewHTTPError(600, "private"), status: http.StatusInternalServerError},
		{
			name:   "invalid problem",
			err:    &echo.ProblemError{Status: http.StatusOK, Detail: "private"},
			status: http.StatusInternalServerError,
		},
		{
			name:   "invalid explicit",
			err:    problem.Make(http.StatusOK, "private").Wrap(nil),
			status: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler(app.NewContext(httptest.NewRequest(http.MethodGet, "/test?secret=private", nil), w), tt.err)
			var got problem.Problem

			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if w.Code != tt.status || got.Status != tt.status ||
				got.Detail != tt.detail ||
				strings.Contains(w.Body.String(), "private") {
				t.Fatal(w.Code, w.Body)
			}
			if len(tt.detail) != 0 &&
				(got.Title != native.Title || got.Type != native.Type || got.Instance != native.Instance) {
				t.Fatal(got)
			}
		})
	}
	if _, err := echofx.MakeErrorHandler(problem.Rule{}); err == nil {
		t.Fatal("expected invalid rule error")
	}
}

func TestExplicitProblemPriority(t *testing.T) {
	errCause := errors.New("private cause")
	app, _ := configuredApp(t, echofx.Params{Rules: []problem.Rule{problem.Conflict(errCause, "global")}})
	local, err := echofx.MakeProblemMiddleware(problem.NotFound(errCause, "local"))
	if err != nil {
		t.Fatal(err)
	}
	logger := middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		HandleError: true,
		LogStatus:   true,
		LogValuesFunc: func(_ *echo.Context, v middleware.RequestLoggerValues) error {
			if v.Status != http.StatusUnprocessableEntity {
				t.Errorf("logged status %d", v.Status)
			}

			return nil
		},
	})
	app.GET(
		"/",
		func(*echo.Context) error {
			explicit := problem.Make(http.StatusUnprocessableEntity, "explicit").Wrap(errCause)

			return fmt.Errorf("outer: %w", errors.Join(echo.ErrForbidden, explicit))
		},
		logger,
		local,
	)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"code":"explicit"`) ||
		strings.Contains(w.Body.String(), "private") {
		t.Fatal(w.Code, w.Body)
	}
}

func TestInputRulesCanBeOverridden(t *testing.T) {
	type params struct {
		ID int `query:"id" validate:"gt=0"`
	}
	app, h := configuredApp(t, echofx.Params{Rules: []problem.Rule{
		problem.WhenAs(func(e *echofx.ValidationError) problem.Problem {
			return problem.Make(e.StatusCode(), "validation")
		}),
		problem.WhenAs(func(e *echofx.BindError) problem.Problem {
			return problem.Make(e.StatusCode(), "bind")
		}),
		problem.WhenAs(func(e *json.SyntaxError) problem.Problem {
			return problem.Make(http.StatusBadRequest, "decode")
		}),
	}})
	run := func(context.Context, params) (int, error) { return 1, nil }
	app.GET("/", h.Query[params]().OK(run))
	app.POST("/", h.Body[params]().OK(run))

	tests := []struct {
		method, path, body, code string
		status                   int
	}{
		{method: http.MethodGet, path: "/?id=0", code: "validation", status: http.StatusBadRequest},
		{method: http.MethodGet, path: "/?id=x", code: "bind", status: http.StatusBadRequest},
		{method: http.MethodPost, path: "/", body: "{}", code: "validation", status: http.StatusUnprocessableEntity},
		{method: http.MethodPost, path: "/", body: "{", code: "decode", status: http.StatusBadRequest},
	}

	for _, tt := range tests {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		r.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		app.ServeHTTP(w, r)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), `"code":"`+tt.code+`"`) {
			t.Fatal(w.Code, w.Body)
		}
	}
}

func TestQueryProblemDetails(t *testing.T) {
	app, h := makeApp(t, echofx.WithResponse(respond))
	local, err := h.WithOptions(echofx.WithPagination(echofx.PaginationConfig{
		LimitParam:  "size",
		SortParam:   "by",
		CursorParam: "after",
	}))
	if err != nil {
		t.Fatal(err)
	}
	app.GET(
		"/list",
		local.SortMany(makeCriterion).Page().OK(func(context.Context, []criterion, int64, int64) ([]int, error) {
			return nil, nil
		}),
	)
	app.GET("/cursor", local.Cursor[int64]().OK(service{}.History))
	type orderKey struct {
		Key int64 `param:"key"`
	}
	app.GET(
		"/order/:key",
		local.Custom(echofx.BindPath[orderKey]).OK(
			func(ctx context.Context, p orderKey) (order, error) { return service{}.Get(ctx, p.Key) },
		),
	)

	tests := []struct{ url, key, code string }{
		{url: "/list?size=101", key: "size", code: "max"},
		{url: "/list?by=id:asc&by=private:asc", key: "by.1", code: "enum"},
		{url: "/list?size=1&size=2", key: "size", code: "single"},
		{url: "/cursor?after=private", key: "after", code: "format"},
		{url: "/order/bad", key: "key", code: "type"},
	}

	for _, tt := range tests {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.url, nil))
		var p problem.Problem

		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadRequest ||
			p.Code != "invalid_request" ||
			len(p.Errors) != 1 ||
			p.Errors[0].Path != tt.key ||
			p.Errors[0].Code != tt.code ||
			strings.Contains(w.Body.String(), "private") {
			t.Errorf("%s got %d %s", tt.url, w.Code, w.Body)
		}
	}
}

func TestProblemResponseBoundary(t *testing.T) {
	app, _ := makeApp(t)
	app.GET(
		"/committed",
		func(c *echo.Context) error {
			if err := c.String(http.StatusOK, "already sent"); err != nil {
				return err
			}

			return errors.New("private failure")
		},
	)
	app.HEAD(
		"/protected",
		func(*echo.Context) error {
			p := problem.Make(http.StatusUnauthorized, "")
			p.Header = http.Header{"WWW-Authenticate": {`Bearer realm="orders"`}}

			return &p
		},
	)
	app.GET(
		"/private",
		func(*echo.Context) error {
			return echo.NewHTTPError(599, "private failure")
		},
	)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/committed", nil))
	if w.Code != http.StatusOK || w.Body.String() != "already sent" {
		t.Fatal(w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/protected", nil))
	if w.Code != http.StatusUnauthorized ||
		w.Body.Len() != 0 ||
		w.Header().Get("WWW-Authenticate") != `Bearer realm="orders"` {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	w = httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/private", nil))
	if w.Code != 599 || strings.Contains(w.Body.String(), "private failure") {
		t.Fatal(w.Code, w.Body)
	}
}

func TestProblemHeaderPrecedence(t *testing.T) {
	app, _ := makeApp(t)
	app.GET("/", func(c *echo.Context) error {
		h := c.Response().Header()
		h.Set(echo.HeaderContentEncoding, "gzip")
		h.Set(echo.HeaderContentDisposition, "attachment")
		h.Set(echo.HeaderContentLength, "1")
		p := problem.Make(http.StatusUnauthorized, "denied")
		p.Header = http.Header{
			"content-length":      {"2"},
			"Content-Type":        {"text/plain"},
			"Content-Encoding":    {"identity"},
			"Content-Disposition": {"inline"},
			"WWW-Authenticate":    {"Bearer"},
		}

		return &p
	})

	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	h := w.Header()
	if w.Code != http.StatusUnauthorized || h.Get(echo.HeaderContentLength) != "" ||
		h.Get(echo.HeaderContentType) != echo.MIMEApplicationProblemJSON ||
		h.Get(echo.HeaderContentEncoding) != "identity" || h.Get(echo.HeaderContentDisposition) != "inline" ||
		h.Get("WWW-Authenticate") != "Bearer" {
		t.Fatal(w.Code, h)
	}
}

func TestProblemHTTP(t *testing.T) {
	tests := []struct {
		name     string
		protocol int
	}{
		{name: "HTTP1", protocol: 1},
		{name: "HTTP2", protocol: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, _ := makeApp(t)
			app.GET("/", problemWithHeaders)
			app.HEAD("/", problemWithHeaders)
			app.GET("/gzip", problemWithHeaders, middleware.Gzip())
			app.GET("/inline", func(c *echo.Context) error {
				c.Echo().HTTPErrorHandler(c, problemWithHeaders(c))

				return nil
			}, middleware.Gzip())
			failed, _ := configuredApp(t, echofx.Params{Echo: echo.Config{JSONSerializer: errorSerializer{}}})
			failed.GET("/failure", problemWithHeaders)
			mux := http.NewServeMux()
			mux.Handle("/failure", failed)
			mux.Handle("/", app)

			server := httptest.NewUnstartedServer(mux)
			server.EnableHTTP2 = tt.protocol == 2
			if server.EnableHTTP2 {
				server.StartTLS()
			} else {
				server.Start()
			}
			defer server.Close()
			server.Client().Timeout = 5 * time.Second
			checkProblemHTTP(t, server, tt.protocol)
		})
	}
}

func problemWithHeaders(c *echo.Context) error {
	h := c.Response().Header()
	h.Set(echo.HeaderXRequestID, "request")
	h.Add("Vary", "Origin")
	if length := c.QueryParam("length"); length != "" {
		h.Set(echo.HeaderContentLength, length)
	}
	if c.QueryParam("stale") != "" {
		h.Set(echo.HeaderContentEncoding, "gzip")
		h.Set(echo.HeaderContentDisposition, "attachment")
	}
	p := problem.InvalidRequest(http.StatusBadRequest, problem.InvalidParam{Path: "id", Code: "type"})
	p.Header = http.Header{"Retry-After": {"30"}}
	if c.QueryParam("mapped") != "" {
		p.Header.Set(echo.HeaderContentLength, "1")
	}

	return &p
}

func checkProblemHTTP(t *testing.T, server *httptest.Server, protocol int) {
	t.Helper()

	tests := []struct {
		name, method, path string
		status             int
		encoding           string
	}{
		{name: "short", method: http.MethodGet, path: "/?length=1", status: http.StatusBadRequest},
		{name: "zero", method: http.MethodGet, path: "/?length=0", status: http.StatusBadRequest},
		{name: "long", method: http.MethodGet, path: "/?length=1000", status: http.StatusBadRequest},
		{name: "stale", method: http.MethodGet, path: "/?stale=1", status: http.StatusBadRequest},
		{name: "mapped", method: http.MethodGet, path: "/?mapped=1", status: http.StatusBadRequest},
		{name: "head", method: http.MethodHead, path: "/?length=1&stale=1", status: http.StatusBadRequest},
		{name: "gzip", method: http.MethodGet, path: "/gzip?length=1", status: http.StatusBadRequest},
		{
			name:     "inline",
			method:   http.MethodGet,
			path:     "/inline?length=1",
			status:   http.StatusBadRequest,
			encoding: "gzip",
		},
		{name: "serializer", method: http.MethodGet, path: "/failure?length=1", status: http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tt.method, server.URL+tt.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(echo.HeaderAcceptEncoding, "gzip")
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()

			h := res.Header
			if res.ProtoMajor != protocol || res.StatusCode != tt.status ||
				h.Get(echo.HeaderContentEncoding) != tt.encoding ||
				h.Get(echo.HeaderContentDisposition) != "" || h.Get(echo.HeaderXRequestID) != "request" ||
				!strings.Contains(strings.Join(h.Values("Vary"), ","), "Origin") {
				t.Fatal(res.Proto, res.Status, h)
			}
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if tt.status == http.StatusInternalServerError {
				if len(body) != 0 || h.Get("Retry-After") != "" || h.Get(echo.HeaderContentType) != "" {
					t.Fatal(h, string(body))
				}

				return
			}
			if h.Get(echo.HeaderContentType) != echo.MIMEApplicationProblemJSON || h.Get("Retry-After") != "30" {
				t.Fatal(h)
			}
			if tt.method == http.MethodHead {
				if len(body) != 0 || h.Get(echo.HeaderContentLength) != "" {
					t.Fatal(h, string(body))
				}

				return
			}
			if res.ContentLength >= 0 && res.ContentLength != int64(len(body)) {
				t.Fatal(res.ContentLength, len(body))
			}
			if tt.encoding == "gzip" {
				reader, err := gzip.NewReader(bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				defer reader.Close()
				body, err = io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}
			}

			var doc problem.Problem

			if err := json.Unmarshal(body, &doc); err != nil {
				t.Fatal(err)
			}
			if doc.Status != tt.status || doc.Code != "invalid_request" ||
				len(doc.Errors) != 1 || doc.Errors[0].Path != "id" {
				t.Fatal(string(body))
			}
		})
	}
}
