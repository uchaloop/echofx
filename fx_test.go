package echofx_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx"
	"github.com/uchaloop/echofx/problem"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type delayedShutdowner struct {
	entered chan struct{}
	release chan struct{}
}

func TestPingRegistrationError(t *testing.T) {
	denied := errors.New("ping denied")
	cfg := echo.Config{
		OnAddRoute: func(route echo.Route) error {
			if route.Method == http.MethodGet && route.Path == "/ping" {
				return denied
			}

			return nil
		},
	}

	t.Run("MakeApp", func(t *testing.T) {
		e, h, err := echofx.MakeApp(echofx.Params{Echo: cfg})
		if e != nil || h != nil || !errors.Is(err, denied) {
			t.Fatalf("expected nil results and registration error, got %v, %v, %v", e, h, err)
		}
	})

	t.Run("Fx", func(t *testing.T) {
		app := fx.New(
			fx.NopLogger,

			fx.Supply(
				echofx.Config{Address: "127.0.0.1:0"},
				cfg,
			),

			echofx.Module,
		)
		if !errors.Is(app.Err(), denied) {
			t.Fatalf("App.Err(): %v", app.Err())
		}
		if err := app.Start(t.Context()); !errors.Is(err, denied) {
			t.Fatalf("Start: %v", err)
		}
	})
}

func TestPingRouteConflict(t *testing.T) {
	tests := []struct {
		name           string
		allowOverwrite bool
		status         int
	}{
		{name: "reject", status: http.StatusAccepted},
		{name: "overwrite", allowOverwrite: true, status: http.StatusNoContent},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := echo.NewRouter(echo.RouterConfig{AllowOverwritingRoute: tt.allowOverwrite})
			cfg := echo.Config{Router: router}
			original := echo.NewWithConfig(cfg)
			original.GET("/ping", func(c *echo.Context) error {
				return c.NoContent(http.StatusAccepted)
			})

			e, h, err := echofx.MakeApp(echofx.Params{Echo: cfg})
			if tt.allowOverwrite {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				conflict, ok := errors.AsType[*echo.AddRouteError](err)
				if !ok || conflict.Method != http.MethodGet || conflict.Path != "/ping" {
					t.Fatalf("expected GET /ping conflict, got %v", err)
				}
				if e != nil || h != nil {
					t.Fatal("unexpected partial application")
				}
				e = original
			}

			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
			if w.Code != tt.status || w.Body.Len() != 0 {
				t.Fatalf("GET /ping: %d %q", w.Code, w.Body.String())
			}
		})
	}
}

func TestServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var server *http.Server

	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{Address: "127.0.0.1:0"},
		),

		echofx.Module,

		fx.Populate(
			&server,
		),
		fx.Invoke(
			func(e *echo.Echo, h *echofx.Handler) { register(e.Group("/v1"), h, service{}, auth) },
		),
		echofx.ConfigureHandler(
			echofx.WithResponse(respond),
		),
	)
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	isStopped := false
	defer func() {
		if isStopped {
			return
		}
		if err := app.Stop(ctx); err != nil {
			t.Error(err)
		}
	}()

	tests := []struct {
		path   string
		status int
		body   string
	}{
		{path: "/ping", status: http.StatusNoContent, body: ""},
		{path: "/v1/order/12", status: http.StatusOK, body: `{"data":{"id":12,"name":""}}`},
	}

	for _, tt := range tests {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+server.Addr+tt.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		if err := errors.Join(err, res.Body.Close()); err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != tt.status || strings.TrimSpace(string(body)) != tt.body {
			t.Fatalf("%d %s", res.StatusCode, body)
		}
	}
	addr := server.Addr
	conflict := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{Address: addr},
		),

		echofx.Module,
	)
	if err := conflict.Start(ctx); err == nil {
		_ = conflict.Stop(ctx)
		t.Fatal("expected listener conflict")
	}
	if err := app.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	isStopped = true
	if err := app.Start(ctx); !errors.Is(err, http.ErrServerClosed) {
		_ = app.Stop(ctx)
		t.Fatalf("restart after shutdown: %v", err)
	}

	if err := conflict.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conflict.Stop(ctx); err != nil {
			t.Error(err)
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("retry after listener conflict: %d", res.StatusCode)
	}
}

func TestServerRestartAfterRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	failure := errors.New("later hook failed")
	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{Address: "127.0.0.1:0"},
		),

		echofx.Module,

		fx.Invoke(
			func(lc fx.Lifecycle) {
				lc.Append(fx.Hook{
					OnStart: func(context.Context) error { return failure },
				})
			},
		),
	)
	if err := app.Start(ctx); !errors.Is(err, failure) {
		t.Fatalf("initial start: %v", err)
	}
	if err := app.Start(ctx); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("restart after rollback: %v", err)
	}
}

func TestServerActiveRequest(t *testing.T) {
	tests := []struct {
		name     string
		timeout  time.Duration
		isForced bool
	}{
		{name: "drain", timeout: 2 * time.Second},
		{name: "deadline", timeout: 50 * time.Millisecond, isForced: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			var server *http.Server

			app := fx.New(
				fx.NopLogger,

				fx.Supply(
					echofx.Config{Address: "127.0.0.1:0", ShutdownTimeout: tt.timeout},
				),

				echofx.Module,

				fx.Populate(
					&server,
				),
			)
			if err := app.Err(); err != nil {
				t.Fatal(err)
			}
			entered := make(chan struct{})
			stopping := make(chan struct{})
			finished := make(chan error, 1)
			if !tt.isForced {
				server.RegisterOnShutdown(func() { close(stopping) })
			}
			server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-stopping:
					w.WriteHeader(http.StatusNoContent)
					finished <- nil
				case <-r.Context().Done():
					finished <- r.Context().Err()
				}
			})
			if err := app.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer server.Close()

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+server.Addr+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() {
				res, err := http.DefaultClient.Do(req)
				if err == nil {
					err = res.Body.Close()
					if res.StatusCode != http.StatusNoContent {
						err = errors.New(res.Status)
					}
				}
				result <- err
			}()
			select {
			case <-entered:
			case err := <-result:
				t.Fatalf("request ended before handler: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			stopErr := app.Stop(ctx)
			clientErr := <-result
			select {
			case handlerErr := <-finished:
				if tt.isForced {
					if ctx.Err() != nil || !errors.Is(stopErr, context.DeadlineExceeded) ||
						!errors.Is(handlerErr, context.Canceled) || clientErr == nil {
						t.Fatalf("stop=%v handler=%v client=%v", stopErr, handlerErr, clientErr)
					}

					return
				}
				if err := errors.Join(stopErr, handlerErr, clientErr); err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestModuleLifecycleOrder(t *testing.T) {
	const addr = "127.0.0.1:0"
	var isStarted, isStopped bool

	dependency := func(lc fx.Lifecycle, server *http.Server) {
		lc.Append(fx.Hook{
			OnStart: func(context.Context) error {
				isStarted = true
				if server.Addr != addr {
					return errors.New("HTTP already listening during dependency startup")
				}

				return nil
			},
			OnStop: func(context.Context) error {
				isStopped = true

				return nil
			},
		})
	}
	transport := func(lc fx.Lifecycle, server *http.Server) {
		lc.Append(fx.Hook{
			OnStart: func(context.Context) error {
				if !isStarted || server.Addr != addr {
					return errors.New("transport must start between database and HTTP listener")
				}

				return nil
			},
			OnStop: func(ctx context.Context) error {
				if isStopped || server.Addr == addr {
					return errors.New("transport must stop before database and after HTTP startup")
				}

				var config net.ListenConfig

				listener, err := config.Listen(ctx, "tcp", server.Addr)
				if err != nil {
					return err
				}

				return listener.Close()
			},
		})
	}

	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{Address: addr},
		),

		fx.Module(
			"database",

			fx.Invoke(
				dependency,
			),
		),
		echofx.Module,

		fx.Module(
			"http",

			fx.Invoke(
				transport,
			),
		),
	)
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := app.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !isStarted || !isStopped {
		t.Fatal("missing dependency hooks")
	}
}

func TestHandlerScopes(t *testing.T) {
	var router *echo.Echo

	registerPage := func(g *echo.Group, h *echofx.Handler) {
		g.GET(
			"/page",
			h.Page().OK(func(_ context.Context, limit, offset int64) ([]int64, error) {
				return []int64{limit, offset}, nil
			}),
		)
		g.GET("/item", h.OK(func(context.Context) (int, error) { return 1, nil }))
	}
	version := func(prefix string, opts ...echofx.HandlerOption) fx.Option {
		return fx.Module(
			prefix,

			fx.Provide(
				fx.Private,

				func(e *echo.Echo) *echo.Group { return e.Group(prefix) },
			),

			echofx.ConfigureHandler(opts...),

			fx.Invoke(
				registerPage,
			),
		)
	}

	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{Pagination: echofx.PaginationConfig{DefaultLimit: 5, PageParam: "p"}},
		),

		version("/raw", echofx.WithRawResponse()),
		version("/default", echofx.WithRawResponse(), echofx.WithDefaultResponse()),
		version(
			"/v1",
			echofx.WithPagination(echofx.PaginationConfig{DefaultLimit: 10}),
			echofx.WithResponse(func(any) string { return "fallback" }),
		),
		version(
			"/v2",
			nil,
			echofx.WithResponseFor(func(int) string { return "v2" }),
		),

		fx.Populate(
			&router,
		),
		fx.Invoke(
			func(e *echo.Echo, h *echofx.Handler) { registerPage(e.Group("/root"), h) },
		),

		echofx.Module,
		echofx.ConfigureHandler(
			nil,
			echofx.WithPagination(echofx.PaginationConfig{DefaultLimit: 15}),
			echofx.WithResponseFor(func(int) string { return "root" }),
			echofx.WithResponseFor(func(items []int64) []int64 { return items }),
		),
	)
	if err := app.Err(); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path string
		want string
	}{
		{path: "/raw/item", want: "1"},
		{path: "/default/item", want: `{"data":1}`},
		{path: "/default/page?p=2", want: `{"data":[15,15]}`},
		{path: "/root/page?p=2", want: `[15,15]`},
		{path: "/v1/page?p=2", want: `[10,10]`},
		{path: "/v2/page?p=2", want: `[15,15]`},
		{path: "/v1/item", want: `"root"`},
		{path: "/v2/item", want: `"v2"`},
		{path: "/root/item", want: `"root"`},
	}

	for _, tt := range tests {
		checkList(t, router, tt.path, http.StatusOK, tt.want)
	}
}

func TestConfigureHandlerError(t *testing.T) {
	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{},
		),

		echofx.ConfigureHandler(
			echofx.WithCursorCodec[int](nil, nil),
		),

		fx.Invoke(
			func(*echofx.Handler) {},
		),

		echofx.Module,
	)
	if err := app.Err(); err == nil || !strings.Contains(err.Error(), "cursor codec") {
		t.Fatalf("expected cursor codec error, got %v", err)
	}
}

func TestServerWithoutHandler(t *testing.T) {
	var (
		server *http.Server
		logs   bytes.Buffer
	)

	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{Address: "127.0.0.1:0"},
		),

		echofx.ConfigureHandler(
			echofx.WithCursorCodec[int](nil, nil),
		),
		fx.Populate(
			&server,
		),

		fx.Supply(
			zap.New(zapcore.NewCore(
				zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
				zapcore.AddSync(&logs),
				zap.InfoLevel,
			)),
		),

		echofx.Module,
	)
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := app.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}

	if server.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("unexpected read header timeout %v", server.ReadHeaderTimeout)
	}
	if server.ErrorLog == nil {
		t.Fatal("missing HTTP error logger")
	}

	server.ErrorLog.Print("server diagnostic")
	if !strings.Contains(logs.String(), "server diagnostic") {
		t.Fatalf("unexpected server logs %q", logs.String())
	}
}

func TestServeFailureReachesStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var server *http.Server

	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{Address: "127.0.0.1:0"},
		),

		echofx.Module,

		fx.Populate(
			&server,
		),
	)
	if err := app.Err(); err != nil {
		t.Fatal(err)
	}
	server.BaseContext = func(listener net.Listener) context.Context {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}

		return context.Background()
	}
	signals := app.Wait()
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := app.Stop(ctx); !errors.Is(err, net.ErrClosed) {
			t.Errorf("stop error: %v", err)
		}
	}()
	select {
	case sig := <-signals:
		if sig.ExitCode != 1 {
			t.Errorf("exit code: %d", sig.ExitCode)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func (s delayedShutdowner) Shutdown(...fx.ShutdownOption) error {
	close(s.entered)
	<-s.release

	return nil
}

func TestServeFailureDuringShutdownTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	shutdown := delayedShutdowner{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(shutdown.release)

	var server *http.Server

	app := fx.New(
		fx.NopLogger,

		fx.Supply(
			echofx.Config{Address: "127.0.0.1:0", ShutdownTimeout: 20 * time.Millisecond},
		),
		fx.Decorate(
			func(fx.Shutdowner) fx.Shutdowner { return shutdown },
		),

		echofx.Module,

		fx.Populate(
			&server,
		),
	)
	if err := app.Err(); err != nil {
		t.Fatal(err)
	}
	server.BaseContext = func(listener net.Listener) context.Context {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}

		return context.Background()
	}
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-shutdown.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	err := app.Stop(ctx)
	if ctx.Err() != nil || !errors.Is(err, net.ErrClosed) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected serve failure and HTTP timeout before Fx deadline, got %v", err)
	}
}

func TestNativeDependencies(t *testing.T) {
	validator, err := echofx.MakeValidator()
	if err != nil {
		t.Fatal(err)
	}
	missing := errors.New("missing")
	for _, private := range []bool{false, true} {
		var e *echo.Echo

		deps := []any{echo.Config{Validator: validator}, []problem.Rule{
			problem.NotFound(missing, "first"),
			problem.NotFound(missing, "second"),
		}}
		if private {
			deps = append([]any{fx.Private}, deps...)
		}
		app := fx.New(
			fx.NopLogger,
			fx.Supply(
				echofx.Config{},
			),

			echofx.Module,
			fx.Module(
				"transport",

				fx.Supply(
					deps...,
				),
			),

			fx.Populate(
				&e,
			),
		)
		if err := app.Err(); err != nil {
			t.Fatal(err)
		}
		if (e.Validator == validator) == private {
			t.Errorf("unexpected validator for private=%t", private)
		}
		e.GET("/", func(*echo.Context) error { return missing })
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		want := http.StatusNotFound
		if private {
			want = http.StatusInternalServerError
		}
		if w.Code != want || (!private && !strings.Contains(w.Body.String(), "first")) {
			t.Errorf("private=%t: %d %s", private, w.Code, w.Body.String())
		}
	}
}
