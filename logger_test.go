package echofx_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/uchaloop/echofx"
	"github.com/uchaloop/echofx/problem"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

type sliceError []string

type errorSerializer struct{ echo.DefaultJSONSerializer }

type errorWriter struct{ *httptest.ResponseRecorder }

func loggedServer(t *testing.T, logger *zap.Logger, opts ...fx.Option) *http.Server {
	t.Helper()

	var server *http.Server

	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{},
			logger,
		),

		echofx.Module,
		fx.Options(
			opts...,
		),

		fx.Populate(
			&server,
		),
	)
	if err := app.Err(); err != nil {
		t.Fatal(err)
	}

	return server
}

func serverEcho(t *testing.T, server *http.Server) *echo.Echo {
	t.Helper()

	app, ok := server.Handler.(*echo.Echo)
	if !ok {
		t.Fatalf("unexpected server handler %T", server.Handler)
	}

	return app
}

func (e sliceError) Error() string { return e[0] }

func TestHTTPErrorLogs(t *testing.T) {
	t.Parallel()

	errNotFound := errors.New("private missing")
	errPrivate := sliceError{"private failure"}

	tests := []struct {
		name      string
		handle    echo.HandlerFunc
		status    int
		calls     int
		messages  int
		isPanic   bool
		wantError string
	}{
		{
			name:     "wrapped",
			handle:   func(*echo.Context) error { return fmt.Errorf("lookup: %w", errNotFound) },
			status:   http.StatusNotFound,
			calls:    1,
			messages: 0,
			isPanic:  false,
		},
		{
			name:      "wrapped problem",
			wantError: errPrivate.Error(),
			handle: func(*echo.Context) error {
				return problem.Make(http.StatusServiceUnavailable, "service_busy").Wrap(errPrivate)
			},
			status:   http.StatusServiceUnavailable,
			calls:    0,
			messages: 1,
			isPanic:  false,
		},
		{
			name: "panic problem",
			handle: func(*echo.Context) error {
				panic(problem.Make(http.StatusConflict, "explicit").Wrap(errPrivate))
			},
			status:   http.StatusInternalServerError,
			calls:    0,
			messages: 1,
			isPanic:  true,
		},
		{
			name:     "noncomparable",
			handle:   func(*echo.Context) error { return errPrivate },
			status:   http.StatusInternalServerError,
			calls:    1,
			messages: 1,
			isPanic:  false,
		},
		{
			name: "manual",
			handle: func(c *echo.Context) error {
				c.Echo().HTTPErrorHandler(c, errPrivate)

				return errNotFound
			},
			status:   http.StatusInternalServerError,
			calls:    1,
			messages: 1,
			isPanic:  false,
		},
		{
			name:     "panic domain",
			handle:   func(*echo.Context) error { panic(errNotFound) },
			status:   http.StatusInternalServerError,
			calls:    0,
			messages: 1,
			isPanic:  true,
		},
		{
			name:     "panic HTTP",
			handle:   func(*echo.Context) error { panic(echo.NewHTTPError(http.StatusBadRequest, "private")) },
			status:   http.StatusInternalServerError,
			calls:    0,
			messages: 1,
			isPanic:  true,
		},
		{
			name: "panic after 404",
			handle: func(c *echo.Context) error {
				c.Echo().HTTPErrorHandler(c, errNotFound)
				panic(errPrivate)
			},
			status:   http.StatusNotFound,
			calls:    1,
			messages: 1,
			isPanic:  true,
		},
		{
			name: "panic after 500",
			handle: func(c *echo.Context) error {
				c.Echo().HTTPErrorHandler(c, errPrivate)
				panic(errNotFound)
			},
			status:   http.StatusInternalServerError,
			calls:    1,
			messages: 2,
			isPanic:  true,
		},
		{
			name: "stream",
			handle: func(c *echo.Context) error {
				if _, err := c.Response().Write([]byte("chunk")); err != nil {
					return err
				}
				flusher, ok := c.Response().(http.Flusher)
				if !ok {
					return errors.New("response does not support flushing")
				}
				flusher.Flush()

				return errPrivate
			},
			status:   http.StatusOK,
			calls:    0,
			messages: 1,
			isPanic:  false,
		},
		{
			name: "late panic",
			handle: func(c *echo.Context) error {
				if _, err := c.Response().Write([]byte("chunk")); err != nil {
					return err
				}
				panic(errPrivate)
			},
			status:   http.StatusOK,
			calls:    0,
			messages: 1,
			isPanic:  true,
		},
		{
			name:     "explicit",
			handle:   func(c *echo.Context) error { return c.NoContent(http.StatusInternalServerError) },
			status:   http.StatusInternalServerError,
			calls:    0,
			messages: 0,
			isPanic:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls int

			core, logs := observer.New(zap.DebugLevel)
			rule := problem.When(func(err error) (problem.Problem, bool) {
				calls++

				return problem.Make(http.StatusNotFound, "missing"), errors.Is(err, errNotFound)
			})
			access := middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
				HandleError: true,
				LogStatus:   true,
				LogValuesFunc: func(_ *echo.Context, v middleware.RequestLoggerValues) error {
					if v.Status != tt.status {
						t.Errorf("access status %d", v.Status)
					}

					return nil
				},
			})
			server := loggedServer(
				t,
				zap.New(core),
				fx.Supply(
					[]problem.Rule{rule},
				),
			)
			e := serverEcho(t, server)
			e.Use(
				middleware.RecoverWithConfig(middleware.RecoverConfig{DisableStackAll: true}),
				middleware.RequestID(),
				access,
			)
			e.GET("/products/:id", tt.handle)

			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/products/123?secret=hidden", nil))
			if w.Code != tt.status || calls != tt.calls || logs.Len() != tt.messages {
				t.Fatalf("status %d, mapper calls %d, logs %v", w.Code, calls, logs.All())
			}
			if strings.Contains(w.Body.String(), "private") || w.Code == http.StatusOK && w.Body.String() != "chunk" {
				t.Fatal(w.Body)
			}
			for i, entry := range logs.All() {
				fields := entry.ContextMap()
				if entry.LoggerName != "http" || entry.Level != zap.ErrorLevel ||
					fields["http.route"] != "/products/:id" ||
					fields["http.request.method"] != http.MethodGet ||
					fields["http.response.status_code"] != int64(w.Code) ||
					fields["http.request.id"] != w.Header().Get(echo.HeaderXRequestID) || fields["error"] == nil {
					t.Fatal(entry, fields)
				}
				if len(tt.wantError) != 0 && fields["error"] != tt.wantError {
					t.Fatal(fields)
				}
				if _, ok := fields["panic.stacktrace"]; ok != (tt.isPanic && i == tt.messages-1) {
					t.Fatal(fields)
				}
			}
		})
	}
}

func (errorSerializer) Serialize(c *echo.Context, _ any, _ string) error {
	c.Response().Header().Set("Content-Length", "99")

	return errors.New("bad encoder")
}

func (w errorWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(data[:min(3, len(data))])
	if err != nil {
		return n, err
	}

	return n, io.ErrClosedPipe
}

func TestProblemWriteFailures(t *testing.T) {
	t.Parallel()

	errPrivate := errors.New("private")
	unauthorized := problem.Make(http.StatusUnauthorized, "denied")
	unauthorized.Header = http.Header{"Www-Authenticate": {"Bearer"}}
	rule := problem.WhenIs(errPrivate, unauthorized)

	tests := []struct {
		name       string
		serializer echo.JSONSerializer
		status     int
		size       int
	}{
		{name: "before write", serializer: errorSerializer{}, status: http.StatusInternalServerError, size: 0},
		{name: "partial", serializer: nil, status: http.StatusUnauthorized, size: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zap.InfoLevel)
			server := loggedServer(
				t,
				zap.New(core),
				fx.Supply(
					echo.Config{JSONSerializer: tt.serializer},
					[]problem.Rule{rule},
				),
			)
			e := serverEcho(t, server)
			e.GET(
				"/",
				func(c *echo.Context) error {
					c.Echo().HTTPErrorHandler(c, errPrivate)

					return errPrivate
				},
			)
			w := httptest.NewRecorder()
			e.ServeHTTP(errorWriter{ResponseRecorder: w}, httptest.NewRequest(http.MethodGet, "/", nil))
			if w.Code != tt.status || w.Body.Len() != tt.size || logs.Len() != 1 {
				t.Fatal(w, logs.All())
			}
			if tt.size == 0 {
				for _, key := range []string{"Content-Type", "Content-Length", "WWW-Authenticate"} {
					if len(w.Header().Get(key)) != 0 {
						t.Fatal(w.Header())
					}
				}
			}
			fields := logs.All()[0].ContextMap()
			if fields["error"] != "private" || fields["write_error"] == nil {
				t.Fatal(fields)
			}
		})
	}
}

func TestHTTPLoggerPriority(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer

	core, logs := observer.New(zap.DebugLevel)
	logger := zap.New(core, zap.AddCaller(), zap.AddStacktrace(zap.ErrorLevel))
	custom := slog.New(slog.NewJSONHandler(&output, nil))
	server := loggedServer(
		t,
		logger,
		fx.Supply(
			echo.Config{Logger: custom},
		),
	)
	e := serverEcho(t, server)
	if e.Logger != custom {
		t.Fatal("custom logger replaced")
	}
	e.GET("/", func(*echo.Context) error { return errors.New("request error") })
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	server.ErrorLog.Print("server diagnostic")
	if logs.Len() != 0 || !strings.Contains(output.String(), "request error") ||
		!strings.Contains(output.String(), "server diagnostic") {
		t.Fatal(output.String(), logs.All())
	}

	router := serverEcho(t, loggedServer(t, logger.With(zap.String("component", "shop"))))
	router.GET(
		"/",
		func(c *echo.Context) error {
			c.Logger().Error("echo diagnostic")

			return errors.New("request error")
		},
	)
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	entries := logs.All()
	if len(entries) != 2 || entries[0].Caller.Defined || len(entries[0].Stack) != 0 ||
		!entries[1].Caller.Defined || len(entries[1].Stack) == 0 {
		t.Fatal(entries)
	}
	for _, entry := range entries {
		if entry.LoggerName != "http" || entry.ContextMap()["component"] != "shop" {
			t.Fatal(entry)
		}
	}
}

func TestSharedHTTPSampler(t *testing.T) {
	t.Parallel()

	core, logs := observer.New(zap.InfoLevel)
	server := loggedServer(t, zap.New(zapcore.NewSamplerWithOptions(core, time.Hour, 1, 0)))
	e := serverEcho(t, server)
	e.GET(
		"/",
		func(c *echo.Context) error {
			c.Logger().Error("HTTP request failed")

			return errors.New("private")
		},
	)
	for range 4 {
		e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	if logs.Len() != 1 {
		t.Fatal(logs.All())
	}
}

func TestConcurrentHTTPErrorState(t *testing.T) {
	t.Parallel()

	var (
		calls atomic.Int64
		wg    sync.WaitGroup
	)

	core, logs := observer.New(zap.InfoLevel)
	rule := problem.When(func(error) (problem.Problem, bool) {
		calls.Add(1)

		return problem.Problem{}, false
	})
	server := loggedServer(
		t,
		zap.New(core),
		fx.Supply(
			[]problem.Rule{rule},
		),
	)
	e := serverEcho(t, server)
	e.HEAD(
		"/",
		func(c *echo.Context) error {
			err := errors.New("failure")
			c.Echo().HTTPErrorHandler(c, err)

			return err
		},
	)
	const workers = 8
	const requests = 50
	for range workers {
		wg.Go(func() {
			for range requests {
				w := httptest.NewRecorder()
				e.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/", nil))
				if w.Code != http.StatusInternalServerError || w.Body.Len() != 0 {
					t.Errorf("HEAD status %d, body %s", w.Code, w.Body)

					return
				}
			}
		})
	}
	wg.Wait()
	if calls.Load() != workers*requests || logs.Len() != workers*requests {
		t.Fatal(calls.Load(), logs.Len())
	}
}
