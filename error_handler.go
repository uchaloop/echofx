package echofx

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/uchaloop/echofx/problem"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const errorStateKey = "echofx.error_state"

const (
	errorHandled = iota + 1
	panicHandled
)

type scopedError struct {
	cause    error
	document problem.Problem
}

func makeProblemMapper(rules ...problem.Rule) (*problem.Mapper, error) {
	configured := make([]problem.Rule, 0, len(rules)+2)
	configured = append(configured, rules...)
	configured = append(configured, problem.When(inputProblem), problem.When(nativeProblem))

	return problem.MakeMapper(configured...)
}

// MakeErrorHandler builds a native Echo handler with application rules followed by
// input and Echo fallbacks. Explicit *problem.Problem errors bypass rules. A recovered
// panic takes precedence over domain rules and is logged even after a response.
// For streaming, write the status or first chunk before flushing. Use HandleError
// on Echo's RequestLogger to observe the mapped status of domain errors.
// Echo can invoke this handler after the middleware chain returns. Problem
// rules and serializers must not rely on recovery middleware at that point.
func MakeErrorHandler(rules ...problem.Rule) (echo.HTTPErrorHandler, error) {
	mapper, err := makeProblemMapper(rules...)
	if err != nil {
		return nil, err
	}

	return makeErrorHandler(mapper, nil), nil
}

func makeErrorHandler(m *problem.Mapper, logger *zap.Logger) echo.HTTPErrorHandler {
	return func(c *echo.Context, err error) {
		recovered, isPanic := errors.AsType[*middleware.PanicStackError](err)
		state := errorHandled
		if isPanic {
			state = panicHandled
		}

		previous, _ := c.Get(errorStateKey).(int)
		if previous >= state {
			return
		}
		c.Set(errorStateKey, state)

		var writeErr error

		isCommitted := isResponseCommitted(c)
		if !isCommitted {
			var mapped problem.Problem

			if isPanic {
				mapped = problem.Internal(c.Request())
			} else {
				mapped = mapError(c.Request(), m, err)
			}
			writeErr = writeProblem(c, mapped)
			if writeErr == nil && mapped.Status < http.StatusInternalServerError {
				return
			}
		}

		logHTTPError(c, logger, err, writeErr, recovered, isCommitted)
	}
}

// MakeProblemMiddleware scopes rules to a native Echo route or group.
// The innermost matching scope wins. Place RequestLogger with HandleError outside
// this middleware so it sees the mapped status. Explicit problems bypass rules.
func MakeProblemMiddleware(rules ...problem.Rule) (echo.MiddlewareFunc, error) {
	mapper, err := problem.MakeMapper(rules...)
	if err != nil {
		return nil, err
	}

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			err := next(c)
			if err == nil {
				return nil
			}
			if _, ok := errors.AsType[*scopedError](err); ok {
				return err
			}
			if _, ok := errors.AsType[*problem.Problem](err); ok {
				return err
			}
			if _, ok := errors.AsType[*middleware.PanicStackError](err); ok {
				return err
			}
			if p, ok := mapper.MapKnown(c.Request(), err); ok {
				return &scopedError{cause: err, document: p}
			}

			return err
		}
	}, nil
}

func inputProblem(err error) (problem.Problem, bool) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return problem.Make(http.StatusRequestEntityTooLarge, ""), true
	}
	if validation, ok := errors.AsType[*ValidationError](err); ok && validation != nil {
		return problem.InvalidRequest(validation.StatusCode(), validation.fields...), true
	}
	if bind, ok := errors.AsType[*BindError](err); ok && bind != nil {
		if len(bind.Param.Path) == 0 {
			return problem.InvalidRequest(http.StatusBadRequest), true
		}

		return problem.InvalidRequest(http.StatusBadRequest, bind.Param), true
	}

	return problem.Problem{}, false
}

func nativeProblem(err error) (problem.Problem, bool) {
	native, ok := errors.AsType[*echo.ProblemError](err)
	if !ok {
		var provider echo.ProblemErrorer

		if errors.As(err, &provider) {
			native = provider.ProblemError()
			ok = true
		}
	}
	if ok {
		if native == nil {
			return problem.Problem{}, false
		}
		status := native.Status
		if status == 0 {
			status = http.StatusInternalServerError
		}
		p := problem.Make(status, "")
		p.Type, p.Title, p.Detail, p.Instance = native.Type, native.Title, native.Detail, native.Instance

		return p, true
	}
	status := echo.StatusCode(err)
	if status < http.StatusBadRequest || status > 599 || status == http.StatusInternalServerError {
		return problem.Problem{}, false
	}

	return problem.Make(status, ""), true
}

func isResponseCommitted(ctx *echo.Context) bool {
	response, _ := echo.UnwrapResponse(ctx.Response())

	return response != nil && response.Committed
}

func writeProblem(c *echo.Context, mapped problem.Problem) error {
	h := c.Response().Header()
	h.Del(echo.HeaderContentEncoding)
	h.Del(echo.HeaderContentDisposition)

	for name, values := range mapped.Header {
		h[http.CanonicalHeaderKey(name)] = slices.Clone(values)
	}
	h.Del(echo.HeaderContentLength)
	h.Set(echo.HeaderContentType, echo.MIMEApplicationProblemJSON)

	if c.Request().Method == http.MethodHead {
		if err := c.NoContent(mapped.Status); err != nil {
			return err
		}

		return nil
	}

	if err := c.JSON(mapped.Status, mapped); err != nil {
		if isResponseCommitted(c) {
			return err
		}

		for name := range mapped.Header {
			h.Del(name)
		}
		h.Del(echo.HeaderContentType)
		h.Del(echo.HeaderContentLength)
		if fallbackErr := c.NoContent(http.StatusInternalServerError); fallbackErr != nil {
			return errors.Join(err, fallbackErr)
		}

		return err
	}

	return nil
}

func logHTTPError(
	c *echo.Context,
	logger *zap.Logger,
	err, writeErr error,
	recovered *middleware.PanicStackError,
	isCommitted bool,
) {
	message := "HTTP request failed"
	switch {
	case recovered != nil:
		message = "HTTP handler panic"
		err = recovered.Err
	case writeErr != nil:
		message = "HTTP response write failed"
	case isCommitted:
		message = "HTTP request failed after response committed"
	}

	var entry *zapcore.CheckedEntry

	if logger != nil {
		entry = logger.Check(zap.ErrorLevel, message)
		if entry == nil {
			return
		}
	}

	r := c.Request()
	route := c.Path()
	id := c.Response().Header().Get(echo.HeaderXRequestID)
	_, status := echo.ResolveResponseStatus(c.Response(), nil)
	if entry != nil {
		fields := make([]zap.Field, 0, 7)
		fields = append(
			fields,
			zap.String("http.request.method", r.Method),
			zap.Int("http.response.status_code", status),
			zap.Error(err),
		)
		if writeErr != nil {
			fields = append(fields, zap.NamedError("write_error", writeErr))
		}
		if len(route) != 0 {
			fields = append(fields, zap.String("http.route", route))
		}
		if len(id) != 0 {
			fields = append(fields, zap.String("http.request.id", id))
		}
		if recovered != nil {
			fields = append(fields, zap.ByteString("panic.stacktrace", recovered.Stack))
		}
		entry.Write(fields...)

		return
	}

	attrs := []slog.Attr{
		slog.String("http.request.method", r.Method),
		slog.Int("http.response.status_code", status),
		slog.Any("error", err),
	}
	if len(route) != 0 {
		attrs = append(attrs, slog.String("http.route", route))
	}
	if len(id) != 0 {
		attrs = append(attrs, slog.String("http.request.id", id))
	}
	if writeErr != nil {
		attrs = append(attrs, slog.Any("write_error", writeErr))
	}
	if recovered != nil {
		attrs = append(attrs, slog.String("panic.stacktrace", string(recovered.Stack)))
	}
	c.Logger().LogAttrs(r.Context(), slog.LevelError, message, attrs...)
}

func mapError(r *http.Request, m *problem.Mapper, err error) problem.Problem {
	if scoped, ok := errors.AsType[*scopedError](err); ok {
		if _, isExplicit := errors.AsType[*problem.Problem](err); !isExplicit {
			return scoped.document
		}
	}

	return m.Map(r, err)
}

func (e *scopedError) Error() string { return e.cause.Error() }
func (e *scopedError) Unwrap() error { return e.cause }
