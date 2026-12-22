package echofx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"github.com/labstack/echo/v5"
)

type cursorCodec[C any] struct {
	decode func(string) (C, error)
	encode func(C) (string, error)
}

type cursorInput[C any] struct {
	h     *Handler
	codec cursorCodec[C]
}

type filteredCursor[F, C any] struct {
	input  Binder[F]
	cursor cursorInput[C]
}

type cursorBounds[C any] struct {
	Cursor C
	Limit  int64
}

type pairCursor[A, B, C any] struct {
	page filteredCursor[values[A, B], C]
}

// Cursor uses echo.ParseValue unless [WithCursorCodec] is registered for C.
// An absent parameter passes the zero value of C without calling a decoder.
// Empty and repeated parameters are rejected. Finish with OK and return
// the items, next cursor, continuation flag and error from the service.
// The result passed to response formatters is CursorList[T, C] or CursorList[T, string] with a codec.
func (h *Handler) Cursor[C any]() cursorInput[C] {
	i := cursorInput[C]{h: h}
	for j := len(h.cfg.codecs) - 1; j >= 0; j-- {
		if codec, ok := h.cfg.codecs[j].(cursorCodec[C]); ok {
			i.codec = codec
			break
		}
	}

	return i
}

// Cursor binds a filter before the cursor and limit.
func (i Input[F]) Cursor[C any]() filteredCursor[F, C] {
	return filteredCursor[F, C]{input: i.bind, cursor: i.h.Cursor[C]()}
}

// Cursor appends cursor pagination to two inputs, including Query and SortMany.
func (p Pair[A, B]) Cursor[C any]() pairCursor[A, B, C] {
	return pairCursor[A, B, C]{page: filteredCursor[values[A, B], C]{
		input:  p.bind,
		cursor: p.h.Cursor[C](),
	}}
}

// OK passes the cursor and limit to the service and writes a CursorList.
func (i cursorInput[C]) OK[T any](run func(context.Context, C, int64) ([]T, C, bool, error)) echo.HandlerFunc {
	if run == nil {
		panic("OK requires non-nil callbacks")
	}

	p := filteredCursor[struct{}, C]{input: bindEmpty, cursor: i}

	return p.OK(func(ctx context.Context, _ struct{}, cursor C, n int64) ([]T, C, bool, error) {
		return run(ctx, cursor, n)
	})
}

// OK passes the filter, cursor and limit to the service and writes a CursorList.
func (p filteredCursor[F, C]) OK[T any](run func(context.Context, F, C, int64) ([]T, C, bool, error)) echo.HandlerFunc {
	if run == nil {
		panic("OK requires non-nil callbacks")
	}

	call := func(ctx context.Context, input values[F, cursorBounds[C]]) (CursorList[T, C], error) {
		b := input.second
		items, next, isNextAvailable, err := run(ctx, input.first, b.Cursor, b.Limit)
		if err != nil {
			return CursorList[T, C]{}, err
		}

		result := CursorList[T, C]{List: listItems(items), IsNextAvailable: isNextAvailable}
		if isNextAvailable {
			result.Next = next
		}

		return result, nil
	}

	return execute(join(p.input, p.cursor.bounds), call, cursorWriter[T](p.cursor))
}

// OK supplies both inputs followed by the cursor and limit.
func (p pairCursor[A, B, C]) OK[T any](
	run func(context.Context, A, B, C, int64) ([]T, C, bool, error),
) echo.HandlerFunc {
	if run == nil {
		panic("OK requires non-nil callbacks")
	}

	return p.page.OK(func(ctx context.Context, v values[A, B], cursor C, n int64) ([]T, C, bool, error) {
		return run(ctx, v.first, v.second, cursor, n)
	})
}

func cursorWriter[T, C any](i cursorInput[C]) func(*echo.Context, CursorList[T, C]) error {
	if encode := i.codec.encode; encode != nil {
		write := jsonWriter[CursorList[T, string]](i.h, http.StatusOK)

		return func(c *echo.Context, page CursorList[T, C]) error {
			result := CursorList[T, string]{List: page.List, IsNextAvailable: page.IsNextAvailable}
			if page.IsNextAvailable {
				token, err := encode(page.Next)
				if err != nil {
					return fmt.Errorf("encode next cursor: %w", err)
				}
				if len(token) == 0 {
					return errors.New("empty continuation token")
				}

				result.Next = token
			}

			return write(c, result)
		}
	}

	write := jsonWriter[CursorList[T, C]](i.h, http.StatusOK)
	if reflect.TypeFor[C]().Kind() != reflect.String {
		return write
	}

	return func(c *echo.Context, page CursorList[T, C]) error {
		if page.IsNextAvailable && reflect.ValueOf(page.Next).Len() == 0 {
			return errors.New("empty continuation token")
		}

		return write(c, page)
	}
}

func (i cursorInput[C]) bounds(c *echo.Context) (cursorBounds[C], error) {
	cursor, err := i.read(c)
	if err != nil {
		return cursorBounds[C]{}, err
	}

	limit, err := i.h.limit(c)
	if err != nil {
		return cursorBounds[C]{}, err
	}

	return cursorBounds[C]{Cursor: cursor, Limit: limit}, nil
}

func (i cursorInput[C]) read(c *echo.Context) (C, error) {
	var cursor C

	key := i.h.cfg.pagination.CursorParam
	values, ok := c.QueryParams()[key]
	if !ok {
		return cursor, nil
	}
	if len(values) != 1 || len(values[0]) == 0 {
		return cursor, makeQueryBindError(key, "format", "must contain one non-empty token", nil)
	}

	var err error

	if i.codec.decode != nil {
		cursor, err = i.codec.decode(values[0])
	} else {
		cursor, err = echo.ParseValue[C](values[0])
	}
	if err != nil {
		return cursor, makeQueryBindError(key, "format", "has an invalid format", err)
	}

	return cursor, nil
}
