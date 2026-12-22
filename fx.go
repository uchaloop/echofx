package echofx

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx/problem"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

// Module provides *echo.Echo, *Handler and one *http.Server from [Params].
// Fx reports GET /ping registration errors through App.Err before opening a listener.
// Each server supports one successful listen. Restarting after shutdown or
// rollback returns [http.ErrServerClosed]. A failed listen can be retried.
// Supply shared dependencies outside private sibling scopes.
// Register Module after root invokes whose dependencies must outlive HTTP.
// An optional *zap.Logger supplies the HTTP logger unless Echo has its own.
var Module = fx.Options(
	fx.Module(
		"echofx",

		fx.Provide(
			makeSettings,
			makeEcho,
			makeHandler,
			makeServer,
		),
	),

	fx.Invoke(
		registerLifecycle,
	),
)

// Params supplies the same dependencies to Module and MakeApp.
// Fx requires Config. Echo's explicit validator, logger and HTTP error handler
// take precedence over defaults. A custom HTTP error handler bypasses Rules.
// The first matching rule wins.
type Params struct {
	fx.In

	Config Config
	Echo   echo.Config    `optional:"true"`
	Logger *zap.Logger    `optional:"true"`
	Rules  []problem.Rule `optional:"true"`
}

func registerLifecycle(lc fx.Lifecycle, shutdown fx.Shutdowner, server *http.Server, cfg *settings) {
	timeout := cfg.ShutdownTimeout
	var results <-chan error

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			if results != nil {
				return http.ErrServerClosed
			}

			var config net.ListenConfig

			listener, err := config.Listen(ctx, "tcp", server.Addr)
			if err != nil {
				return err
			}
			server.Addr = listener.Addr().String()
			done := make(chan error, 2)
			results = done
			go func() {
				defer close(done)
				if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
					done <- err
					if err := shutdown.Shutdown(fx.ExitCode(1)); err != nil {
						done <- err
					}
				}
			}()

			return nil
		},
		OnStop: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			err := server.Shutdown(ctx)
			if err != nil {
				err = errors.Join(err, server.Close())
			}
			for {
				select {
				case failure, ok := <-results:
					if !ok {
						return err
					}
					err = errors.Join(err, failure)
				case <-ctx.Done():
					for len(results) > 0 {
						err = errors.Join(err, <-results)
					}
					if errors.Is(err, ctx.Err()) {
						return err
					}

					return errors.Join(err, ctx.Err())
				}
			}
		},
	})
}

// ConfigureHandler decorates the Handler in this Fx module and its children.
// Fx applies the decorator when a consumer requests the Handler.
// Combine the module's local overrides in one call.
func ConfigureHandler(opts ...HandlerOption) fx.Option {
	opts = slices.Clone(opts)

	return fx.Decorate(
		func(h *Handler) (*Handler, error) {
			return h.WithOptions(opts...)
		},
	)
}
