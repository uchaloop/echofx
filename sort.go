package echofx

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/labstack/echo/v5"
)

type sortField interface {
	~string
	Enum
}

// SortParser splits one expression into a field and direction before enum validation.
type SortParser func(string) (field string, isDesc bool, err error)

// SortKey describes an endpoint default. Use Asc or Desc with a string type implementing Enum.
type SortKey[S sortField] struct {
	field  S
	isDesc bool
}

// Asc orders a field in ascending order.
func Asc[S sortField](field S) SortKey[S] { return SortKey[S]{field: field} }

// Desc orders a field in descending order.
func Desc[S sortField](field S) SortKey[S] { return SortKey[S]{field: field, isDesc: true} }

// Sort binds one expression, using fallback only when the query key is absent.
func (h *Handler) Sort[S sortField, T any](term func(S, bool) T, fallback SortKey[S]) Input[T] {
	checkSort(term, fallback)
	key := h.cfg.pagination.SortParam

	return h.Custom(func(c *echo.Context) (T, error) {
		var zero T

		expressions, ok := c.QueryParams()[key]
		if !ok {
			return term(fallback.field, fallback.isDesc), nil
		}
		if len(expressions) != 1 {
			return zero, makeQueryBindError(key, "single", "must occur only once", nil)
		}

		field, isDesc, err := parseField[S](h.cfg.parser, expressions[0])
		if err != nil {
			return zero, makeQueryBindError(key, "enum", "is not a supported sort expression", err)
		}

		return term(field, isDesc), nil
	})
}

// Sort appends a single domain criterion after the first input.
func (i Input[F]) Sort[S sortField, T any](term func(S, bool) T, fallback SortKey[S]) Pair[F, T] {
	return i.appendInput(i.h.Sort[S, T](term, fallback))
}

// SortMany preserves query order and duplicates. Explicit terms replace all
// defaults. Each request gets its own slice, or nil when neither is supplied.
func (h *Handler) SortMany[S sortField, T any](
	term func(S, bool) T,
	defaults ...SortKey[S],
) Input[[]T] {
	checkSort(term, defaults...)
	defaults = slices.Clone(defaults)
	key := h.cfg.pagination.SortParam

	return h.Custom(func(c *echo.Context) ([]T, error) {
		expressions, ok := c.QueryParams()[key]
		if !ok {
			if len(defaults) == 0 {
				return nil, nil
			}

			terms := make([]T, len(defaults))
			for j, d := range defaults {
				terms[j] = term(d.field, d.isDesc)
			}

			return terms, nil
		}

		terms := make([]T, len(expressions))
		for j, raw := range expressions {
			field, isDesc, err := parseField[S](h.cfg.parser, raw)
			if err != nil {
				return nil, makeQueryBindError(
					key+"."+strconv.Itoa(j),
					"enum",
					"is not a supported sort expression",
					err,
				)
			}
			terms[j] = term(field, isDesc)
		}

		return terms, nil
	})
}

// SortMany appends ordered domain criteria after the first input.
func (i Input[F]) SortMany[S sortField, T any](
	term func(S, bool) T,
	defaults ...SortKey[S],
) Pair[F, []T] {
	return i.appendInput(i.h.SortMany[S, T](term, defaults...))
}

func checkSort[S sortField, T any](term func(S, bool) T, defaults ...SortKey[S]) {
	if term == nil {
		panic("sort requires a non-nil constructor")
	}
	for _, key := range defaults {
		if !key.field.IsValid() {
			panic("invalid default sort field")
		}
	}
}

func parseField[S sortField](parser SortParser, raw string) (S, bool, error) {
	name, isDesc, err := parser(raw)
	if err != nil {
		return "", false, err
	}

	field := S(name)
	if !field.IsValid() {
		return "", false, errors.New("unknown sort field")
	}

	return field, isDesc, nil
}

func parseSort(raw string) (string, bool, error) {
	field, dir, _ := strings.Cut(raw, ":")
	if len(field) == 0 || (dir != "asc" && dir != "desc") {
		return "", false, errors.New("invalid sort")
	}

	return field, dir == "desc", nil
}
