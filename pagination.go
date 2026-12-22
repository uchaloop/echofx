package echofx

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v5"
)

type window struct {
	h      *Handler
	isPage bool
}

type filtered[F any] struct {
	window window
	input  Binder[F]
}

type pairWindow[A, B any] struct{ page filtered[values[A, B]] }

type bounds struct{ Limit, Offset int64 }

// Page converts a one-based page number into a zero-based offset.
// Finish with OK for a list or OKWithTotal for a [PageList].
func (h *Handler) Page() window { return window{h: h, isPage: true} }

// Offset accepts an explicit zero-based offset.
// Finish with OK for a list or OKWithTotal for a [PageList].
func (h *Handler) Offset() window { return window{h: h} }

// OK passes limit and offset to the service and writes the items without a total.
func (w window) OK[T any](run func(context.Context, int64, int64) ([]T, error)) echo.HandlerFunc {
	if run == nil {
		panic("OK requires non-nil callbacks")
	}

	return w.filtered().OK(func(ctx context.Context, _ struct{}, n, offset int64) ([]T, error) {
		return run(ctx, n, offset)
	})
}

// OKWithTotal writes the items and matching count as PageList[T].
func (w window) OKWithTotal[T any](run func(context.Context, int64, int64) ([]T, int64, error)) echo.HandlerFunc {
	if run == nil {
		panic("OKWithTotal requires non-nil callbacks")
	}

	return w.filtered().OKWithTotal(func(ctx context.Context, _ struct{}, n, offset int64) ([]T, int64, error) {
		return run(ctx, n, offset)
	})
}

func (w window) filtered() filtered[struct{}] {
	return filtered[struct{}]{window: w, input: bindEmpty}
}

// Page binds the input before converting the page number to an offset. Finish with OK or OKWithTotal.
func (i Input[F]) Page() filtered[F] { return filtered[F]{window: i.h.Page(), input: i.bind} }

// Offset binds the input before reading a zero-based offset. Finish with OK or OKWithTotal.
func (i Input[F]) Offset() filtered[F] { return filtered[F]{window: i.h.Offset(), input: i.bind} }

// OK passes the input, limit and offset to the service and writes the items without a total.
func (p filtered[F]) OK[T any](run func(context.Context, F, int64, int64) ([]T, error)) echo.HandlerFunc {
	if run == nil {
		panic("OK requires non-nil callbacks")
	}

	return p.serve(func(ctx context.Context, filter F, limit, offset int64) ([]T, error) {
		items, err := run(ctx, filter, limit, offset)
		if err != nil {
			return nil, err
		}

		return listItems(items), nil
	})
}

// OKWithTotal passes the filter to a service returning items and the matching count.
func (p filtered[F]) OKWithTotal[T any](
	run func(context.Context, F, int64, int64) ([]T, int64, error),
) echo.HandlerFunc {
	if run == nil {
		panic("OKWithTotal requires non-nil callbacks")
	}

	return p.serve(func(ctx context.Context, filter F, limit, offset int64) (PageList[T], error) {
		items, total, err := run(ctx, filter, limit, offset)
		if err != nil {
			return PageList[T]{}, err
		}
		if total < 0 {
			return PageList[T]{}, errors.New("negative total")
		}

		return PageList[T]{List: listItems(items), Total: total}, nil
	})
}

func (p filtered[F]) serve[R any](run func(context.Context, F, int64, int64) (R, error)) echo.HandlerFunc {
	h := p.window.h
	bind := join(p.input, func(c *echo.Context) (bounds, error) {
		return h.bounds(c, p.window.isPage)
	})
	call := func(ctx context.Context, input values[F, bounds]) (R, error) {
		return run(ctx, input.first, input.second.Limit, input.second.Offset)
	}

	return execute(bind, call, jsonWriter[R](h, http.StatusOK))
}

// Page binds a page after both inputs.
func (p Pair[A, B]) Page() pairWindow[A, B] {
	return pairWindow[A, B]{page: filtered[values[A, B]]{window: p.h.Page(), input: p.bind}}
}

// Offset binds a raw offset after both inputs.
func (p Pair[A, B]) Offset() pairWindow[A, B] {
	return pairWindow[A, B]{page: filtered[values[A, B]]{window: p.h.Offset(), input: p.bind}}
}

// OK supplies both inputs followed by limit and offset.
func (p pairWindow[A, B]) OK[T any](run func(context.Context, A, B, int64, int64) ([]T, error)) echo.HandlerFunc {
	if run == nil {
		panic("OK requires non-nil callbacks")
	}

	return p.page.OK(func(ctx context.Context, v values[A, B], limit, offset int64) ([]T, error) {
		return run(ctx, v.first, v.second, limit, offset)
	})
}

// OKWithTotal supplies both inputs and writes the matching count in PageList.Total.
func (p pairWindow[A, B]) OKWithTotal[T any](
	run func(context.Context, A, B, int64, int64) ([]T, int64, error),
) echo.HandlerFunc {
	if run == nil {
		panic("OKWithTotal requires non-nil callbacks")
	}

	return p.page.OKWithTotal(func(ctx context.Context, v values[A, B], limit, offset int64) ([]T, int64, error) {
		return run(ctx, v.first, v.second, limit, offset)
	})
}

func number(c *echo.Context, key string, def, minValue, maxValue int64) (int64, error) {
	values, ok := c.QueryParams()[key]
	if !ok {
		return def, nil
	}
	if len(values) != 1 {
		return 0, makeQueryBindError(key, "single", "must occur only once", nil)
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil {
		return 0, makeQueryBindError(key, "type", "must be an integer", err)
	}
	if n < minValue {
		return 0, makeQueryBindError(key, "min", "must be at least "+strconv.FormatInt(minValue, 10), nil)
	}
	if n > maxValue {
		return 0, makeQueryBindError(key, "max", "must be at most "+strconv.FormatInt(maxValue, 10), nil)
	}

	return n, nil
}

func (h *Handler) limit(c *echo.Context) (int64, error) {
	p := h.cfg.pagination

	return number(c, p.LimitParam, p.DefaultLimit, p.MinLimit, p.MaxLimit)
}

func (h *Handler) bounds(c *echo.Context, isPage bool) (bounds, error) {
	n, err := h.limit(c)
	if err != nil {
		return bounds{}, err
	}
	b := bounds{Limit: n}
	if isPage {
		page, err := number(c, h.cfg.pagination.PageParam, 1, 1, math.MaxInt64)
		if err != nil {
			return bounds{}, err
		}
		if page-1 > math.MaxInt64/n {
			return bounds{}, makeQueryBindError(h.cfg.pagination.PageParam, "max", "exceeds the supported range", nil)
		}
		b.Offset = (page - 1) * n
	} else {
		b.Offset, err = number(c, h.cfg.pagination.OffsetParam, 0, 0, math.MaxInt64)
		if err != nil {
			return bounds{}, err
		}
	}
	if maxOffset := h.cfg.pagination.MaxOffset; maxOffset > 0 && b.Offset > maxOffset {
		key := h.cfg.pagination.OffsetParam
		if isPage {
			key = h.cfg.pagination.PageParam
		}

		return bounds{}, makeQueryBindError(key, "max", "exceeds the maximum offset", nil)
	}

	return b, nil
}
