package echofx

import (
	"log/slog"
	"math"
	"net/http"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"
	"go.uber.org/zap/exp/zapslog"
)

// MakeApp builds the same Echo and Handler pair used by Module without opening a socket.
// GET /ping is registered automatically and returns 204 without a body.
// If OnAddRoute or the router rejects GET /ping, MakeApp returns two nil
// results and the registration error.
func MakeApp(p Params) (*echo.Echo, *Handler, error) {
	s, err := makeSettings(p)
	if err != nil {
		return nil, nil, err
	}

	e, err := makeEcho(s)
	if err != nil {
		return nil, nil, err
	}

	return e, makeHandler(s), nil
}

func makeSettings(p Params) (*settings, error) {
	if err := p.Config.resolve(); err != nil {
		return nil, err
	}

	s := &settings{Config: p.Config, native: p.Echo, rules: p.Rules}
	if s.native.Logger == nil && p.Logger != nil {
		s.logger = p.Logger.Named("http")
		s.native.Logger = slog.New(zapslog.NewHandler(
			s.logger.Core(),
			zapslog.WithName(s.logger.Name()),
			zapslog.AddStacktraceAt(slog.Level(math.MaxInt)),
		))
	}

	if s.native.Validator == nil {
		v, err := MakeValidator()
		if err != nil {
			return nil, err
		}

		s.native.Validator = v
	}

	return s, nil
}

func makeEcho(cfg *settings) (*echo.Echo, error) {
	native := cfg.native
	if native.HTTPErrorHandler == nil {
		mapper, err := makeProblemMapper(cfg.rules...)
		if err != nil {
			return nil, err
		}
		native.HTTPErrorHandler = makeErrorHandler(mapper, cfg.logger)
	}

	application := echo.NewWithConfig(native)

	if _, err := application.AddRoute(echo.Route{
		Method: http.MethodGet,
		Path:   "/ping",
		Handler: func(c *echo.Context) error {
			return c.NoContent(http.StatusNoContent)
		},
	}); err != nil {
		return nil, err
	}

	return application, nil
}

func makeServer(e *echo.Echo, cfg *settings) (*http.Server, error) {
	server := &http.Server{
		Addr:              cfg.Address,
		Handler:           e,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}
	if cfg.logger == nil {
		server.ErrorLog = slog.NewLogLogger(e.Logger.Handler(), slog.LevelError)

		return server, nil
	}

	errorLog, err := zap.NewStdLogAt(cfg.logger, zap.ErrorLevel)
	if err != nil {
		return nil, err
	}
	server.ErrorLog = errorLog

	return server, nil
}
