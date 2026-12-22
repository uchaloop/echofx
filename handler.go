package echofx

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v5"
)

// Handler builds immutable route functions. Configure it once before serving.
// Invalid route arguments, including nil callbacks, panic at registration.
// Created and Accepted accept an optional Location callback.
// JSON results use BaseResponse by default.
type Handler struct {
	cfg handlerSettings
}

// Binder reads and validates one value from the active request.
// Custom binders must be safe for concurrent use and must not retain the Echo context.
type Binder[T any] func(*echo.Context) (T, error)

// Input builds a handler with one typed argument.
type Input[T any] struct {
	h            *Handler
	bind         Binder[T]
	isBodyReader bool
}

// Pair binds two arguments in declaration order.
type Pair[A, B any] struct {
	h    *Handler
	bind Binder[values[A, B]]
}

type values[A, B any] struct {
	first  A
	second B
}

func makeHandler(s *settings) *Handler {
	return &Handler{cfg: handlerSettings{
		pagination: s.Pagination,
		parser:     parseSort,
	}}
}

// Bind uses the application's Echo binder, then validates the combined input.
// Echo may read the body even when T only declares path or query fields.
// Later sources can override earlier values. Use Query or Custom(BindPath[T])
// to restrict binding to one source and report source-specific errors.
func (h *Handler) Bind[T any]() Input[T] {
	return h.bodyInput[T]((*echo.Context).Bind)
}

// Body calls echo.BindBody directly and validates the decoded value.
// URL-encoded forms can include query parameters. Use [Handler.Bind]
// when the application needs its configured Echo binder.
func (h *Handler) Body[T any]() Input[T] {
	return h.bodyInput[T](echo.BindBody)
}

// Custom delegates decoding and validation to the application.
// A custom binder that reads the body must be the only body reader.
func (h *Handler) Custom[T any](bind Binder[T]) Input[T] {
	if bind == nil {
		panic("Custom requires a non-nil binder")
	}

	return Input[T]{h: h, bind: bind}
}

// Query binds and validates only query parameters.
func (h *Handler) Query[T any]() Input[T] { return h.Custom(BindQuery[T]) }

func (h *Handler) bodyInput[T any](bind func(*echo.Context, any) error) Input[T] {
	return Input[T]{
		h:            h,
		isBodyReader: true,
		bind: func(c *echo.Context) (T, error) {
			return bindAndValidate[T](c, "", bind)
		},
	}
}

// Handle serves a no-input operation with a custom writer.
func (h *Handler) Handle[T any](
	run func(context.Context) (T, error),
	write func(*echo.Context, T) error,
) echo.HandlerFunc {
	if run == nil || write == nil {
		panic("Handle requires non-nil callbacks")
	}

	return func(c *echo.Context) error {
		v, err := run(c.Request().Context())
		if err != nil {
			return err
		}

		return write(c, v)
	}
}

// OK serves an operation with no request arguments.
func (h *Handler) OK[T any](run func(context.Context) (T, error)) echo.HandlerFunc {
	return h.Handle(run, jsonWriter[T](h, http.StatusOK))
}

// Created executes a no-input operation with an optional Location.
func (h *Handler) Created[R any](run func(context.Context) (R, error), location ...func(R) string) echo.HandlerFunc {
	return h.Handle(run, locationWriter(h, http.StatusCreated, location))
}

// Accepted writes 202 with an optional Location header.
func (h *Handler) Accepted[R any](run func(context.Context) (R, error), location ...func(R) string) echo.HandlerFunc {
	return h.Handle(run, locationWriter(h, http.StatusAccepted, location))
}

// Empty executes a no-input command without a response body.
func (h *Handler) Empty(status int, run func(context.Context) error) echo.HandlerFunc {
	if run == nil {
		panic("Empty requires non-nil callbacks")
	}

	return func(c *echo.Context) error {
		if err := run(c.Request().Context()); err != nil {
			return err
		}

		return c.NoContent(status)
	}
}

// NoContent returns 204 after a successful no-input command.
func (h *Handler) NoContent(run func(context.Context) error) echo.HandlerFunc {
	return h.Empty(http.StatusNoContent, run)
}

func (i Input[A]) appendInput[B any](next Input[B]) Pair[A, B] {
	if i.isBodyReader && next.isBodyReader {
		panic("cannot read the request body twice")
	}

	return Pair[A, B]{h: i.h, bind: join(i.bind, next.bind)}
}

// Custom appends an application binder without additional validation.
// As with [Handler.Custom], the caller must avoid reading the body twice.
func (i Input[A]) Custom[B any](bind Binder[B]) Pair[A, B] {
	return i.appendInput(i.h.Custom(bind))
}

// Body appends a validated body decoded by Echo.
func (i Input[A]) Body[B any]() Pair[A, B] { return i.appendInput(i.h.Body[B]()) }

// Query appends validated query parameters.
func (i Input[A]) Query[B any]() Pair[A, B] { return i.appendInput(i.h.Query[B]()) }

// Handle adapts a service to a custom typed writer, bypassing WithResponse.
func (i Input[A]) Handle[R any](
	run func(context.Context, A) (R, error),
	write func(*echo.Context, R) error,
) echo.HandlerFunc {
	if run == nil || write == nil {
		panic("Handle requires non-nil callbacks")
	}

	return execute(i.bind, run, write)
}

// OK writes a successful result as JSON.
func (i Input[A]) OK[R any](run func(context.Context, A) (R, error)) echo.HandlerFunc {
	return i.Handle(run, jsonWriter[R](i.h, http.StatusOK))
}

// Created writes 201 and optionally derives Location from the result.
func (i Input[A]) Created[R any](run func(context.Context, A) (R, error), location ...func(R) string) echo.HandlerFunc {
	return i.Handle(run, locationWriter(i.h, http.StatusCreated, location))
}

// Accepted writes 202 with an optional Location header.
func (i Input[A]) Accepted[R any](
	run func(context.Context, A) (R, error),
	location ...func(R) string,
) echo.HandlerFunc {
	return i.Handle(run, locationWriter(i.h, http.StatusAccepted, location))
}

// Empty writes a status without a response body.
func (i Input[A]) Empty(status int, run func(context.Context, A) error) echo.HandlerFunc {
	if run == nil {
		panic("Empty requires non-nil callbacks")
	}

	return executeEmpty(i.bind, status, run)
}

// NoContent returns 204 on success.
func (i Input[A]) NoContent(run func(context.Context, A) error) echo.HandlerFunc {
	return i.Empty(http.StatusNoContent, run)
}

// Handle calls a two-argument service and its typed writer.
func (p Pair[A, B]) Handle[R any](
	run func(context.Context, A, B) (R, error),
	write func(*echo.Context, R) error,
) echo.HandlerFunc {
	if run == nil || write == nil {
		panic("Handle requires non-nil callbacks")
	}

	return execute(p.bind, func(ctx context.Context, v values[A, B]) (R, error) {
		return run(ctx, v.first, v.second)
	}, write)
}

// OK writes a two-argument service result with status 200.
func (p Pair[A, B]) OK[R any](run func(context.Context, A, B) (R, error)) echo.HandlerFunc {
	return p.Handle(run, jsonWriter[R](p.h, http.StatusOK))
}

// Created writes 201 and an optional Location.
func (p Pair[A, B]) Created[T any](
	run func(context.Context, A, B) (T, error),
	location ...func(T) string,
) echo.HandlerFunc {
	return p.Handle(run, locationWriter(p.h, http.StatusCreated, location))
}

// Accepted writes 202 with an optional Location header.
func (p Pair[A, B]) Accepted[T any](
	run func(context.Context, A, B) (T, error),
	location ...func(T) string,
) echo.HandlerFunc {
	return p.Handle(run, locationWriter(p.h, http.StatusAccepted, location))
}

// Empty executes a two-argument command without serializing a result.
func (p Pair[A, B]) Empty(status int, run func(context.Context, A, B) error) echo.HandlerFunc {
	if run == nil {
		panic("Empty requires non-nil callbacks")
	}

	return executeEmpty(p.bind, status, func(ctx context.Context, v values[A, B]) error {
		return run(ctx, v.first, v.second)
	})
}

// NoContent returns 204 on success.
func (p Pair[A, B]) NoContent(run func(context.Context, A, B) error) echo.HandlerFunc {
	return p.Empty(http.StatusNoContent, run)
}

func join[A, B any](first Binder[A], second Binder[B]) Binder[values[A, B]] {
	return func(c *echo.Context) (values[A, B], error) {
		a, err := first(c)
		if err != nil {
			return values[A, B]{}, err
		}

		b, err := second(c)
		if err != nil {
			return values[A, B]{}, err
		}

		return values[A, B]{first: a, second: b}, nil
	}
}

func execute[A, R any](
	bind Binder[A],
	run func(context.Context, A) (R, error),
	write func(*echo.Context, R) error,
) echo.HandlerFunc {
	return func(c *echo.Context) error {
		a, err := bind(c)
		if err != nil {
			return err
		}

		result, err := run(c.Request().Context(), a)
		if err != nil {
			return err
		}

		return write(c, result)
	}
}

func executeEmpty[A any](bind Binder[A], status int, run func(context.Context, A) error) echo.HandlerFunc {
	return func(c *echo.Context) error {
		input, err := bind(c)
		if err != nil {
			return err
		}
		if err := run(c.Request().Context(), input); err != nil {
			return err
		}

		return c.NoContent(status)
	}
}

func bindEmpty(*echo.Context) (struct{}, error) {
	return struct{}{}, nil
}
