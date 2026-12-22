package echofx

import (
	"github.com/labstack/echo/v5"
)

// BaseResponse wraps successful JSON results, including lists.
type BaseResponse[T any] struct {
	Data T `json:"data"`
}

// PageList carries a page or offset window and the total matching count.
type PageList[T any] struct {
	List  []T   `json:"list"`
	Total int64 `json:"total"`
}

// CursorList carries a window and its continuation. A codec sets C to string.
// Without a codec, numeric zero is a valid continuation but an empty string is not.
// Next is the zero value of C on the last page. Use IsNextAvailable to decide whether to continue.
type CursorList[T, C any] struct {
	List            []T  `json:"list"`
	Next            C    `json:"next"`
	IsNextAvailable bool `json:"isNextAvailable"`
}

type responseWriter[T any] func(*echo.Context, int, T) error

type responseSettings struct {
	isRaw    bool
	fallback responseWriter[any]
	formats  []any
}

func lookupWriter[W any](h *Handler) W {
	for j := len(h.cfg.response.formats) - 1; j >= 0; j-- {
		if write, ok := h.cfg.response.formats[j].(W); ok {
			return write
		}
	}

	var zero W

	return zero
}

func jsonWriter[T any](h *Handler, status int) func(*echo.Context, T) error {
	if write := lookupWriter[responseWriter[T]](h); write != nil {
		return func(c *echo.Context, value T) error { return write(c, status, value) }
	}
	if write := h.cfg.response.fallback; write != nil {
		return func(c *echo.Context, value T) error { return write(c, status, value) }
	}

	if h.cfg.response.isRaw {
		return func(c *echo.Context, value T) error { return c.JSON(status, value) }
	}

	return func(c *echo.Context, value T) error { return c.JSON(status, BaseResponse[T]{Data: value}) }
}

func locationWriter[T any](h *Handler, status int, location []func(T) string) func(*echo.Context, T) error {
	write := jsonWriter[T](h, status)
	if len(location) == 0 {
		return write
	}
	if len(location) != 1 || location[0] == nil {
		panic("expected at most one non-nil Location function")
	}

	build := location[0]

	return func(c *echo.Context, value T) error {
		header := c.Response().Header()
		previous, isLocationSet := header[echo.HeaderLocation]
		header.Set(echo.HeaderLocation, build(value))

		isWritten := false
		defer func() {
			if isWritten || isResponseCommitted(c) {
				return
			}
			if isLocationSet {
				header[echo.HeaderLocation] = previous

				return
			}
			header.Del(echo.HeaderLocation)
		}()

		if err := write(c, value); err != nil {
			return err
		}
		isWritten = true

		return nil
	}
}

func listItems[T any](items []T) []T {
	if items == nil {
		return []T{}
	}

	return items
}
