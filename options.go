package echofx

import (
	"errors"
	"slices"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx/problem"
	"go.uber.org/zap"
)

// HandlerOption configures a Handler through ConfigureHandler or Handler.WithOptions.
// Callbacks must be safe for concurrent requests.
type HandlerOption func(*handlerSettings) error

type settings struct {
	Config
	native echo.Config
	logger *zap.Logger
	rules  []problem.Rule
}

type handlerSettings struct {
	pagination PaginationConfig
	response   responseSettings
	codecs     []any
	parser     SortParser
}

func (s *handlerSettings) applyOptions(opts []HandlerOption) error {
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(s); err != nil {
			return err
		}
	}

	return nil
}

// WithOptions returns an independent handler inheriting the parent's settings.
// Exact response types take precedence over fallbacks across all scopes.
func (h *Handler) WithOptions(opts ...HandlerOption) (*Handler, error) {
	local := *h

	local.cfg.response.formats = slices.Clip(local.cfg.response.formats)
	local.cfg.codecs = slices.Clip(local.cfg.codecs)
	if err := local.cfg.applyOptions(opts); err != nil {
		return nil, err
	}

	return &local, nil
}

// WithPagination overrides nonzero fields of the current pagination policy.
func WithPagination(cfg PaginationConfig) HandlerOption {
	return func(s *handlerSettings) error {
		local := cfg
		if err := local.resolve(s.pagination); err != nil {
			return err
		}
		s.pagination = local

		return nil
	}
}

// WithSortParser replaces the sort syntax. Nil restores field:direction.
func WithSortParser(parser SortParser) HandlerOption {
	if parser == nil {
		parser = parseSort
	}

	return func(s *handlerSettings) error {
		s.parser = parser

		return nil
	}
}

// WithCursorCodec registers an opaque token format for cursor type C.
// The last registration for C wins. Formatted lists receive CursorList[T, string].
// When another page is available, encode must return a non-empty token.
// An encoding error or empty token fails the response before serialization.
// The decoder receives the URL-decoded query value. Return a raw token from encode.
func WithCursorCodec[C any](decode func(string) (C, error), encode func(C) (string, error)) HandlerOption {
	return func(s *handlerSettings) error {
		if decode == nil || encode == nil {
			return errors.New("cursor codec requires both decode and encode")
		}
		s.codecs = append(s.codecs, cursorCodec[C]{decode: decode, encode: encode})

		return nil
	}
}

// WithDefaultResponse clears earlier formatters and restores BaseResponse.
// Register any exceptions after this option.
func WithDefaultResponse() HandlerOption {
	return func(s *handlerSettings) error {
		s.response = responseSettings{}

		return nil
	}
}

// WithRawResponse clears earlier formatters and omits the outer data field.
// PageList and CursorList retain their count or continuation.
func WithRawResponse() HandlerOption {
	return func(s *handlerSettings) error {
		s.response = responseSettings{isRaw: true}

		return nil
	}
}

// WithResponse formats all JSON results without an exact registration.
// The value includes pagination when present. Nil clears the fallback.
func WithResponse[R any](format func(any) R) HandlerOption {
	return func(s *handlerSettings) error {
		s.response.fallback = nil
		if format != nil {
			s.response.fallback = func(c *echo.Context, status int, data any) error {
				return c.JSON(status, format(data))
			}
		}

		return nil
	}
}

// WithResponseFor formats the exact declared result T, including []T, PageList and CursorList.
// The last match wins. Nil restores the application fallback for that type.
func WithResponseFor[T, R any](format func(T) R) HandlerOption {
	var write responseWriter[T]

	if format != nil {
		write = func(c *echo.Context, status int, data T) error {
			return c.JSON(status, format(data))
		}
	}

	return func(s *handlerSettings) error {
		s.response.formats = append(s.response.formats, write)

		return nil
	}
}
