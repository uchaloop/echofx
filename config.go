package echofx

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/uchaloop/validate"
)

var _ validate.Validator = Config{}

// Config is provided by the application, typically via confx.
// Zero values select :8080, 5s header and 10s shutdown timeouts.
type Config struct {
	Address           string           `env:"HTTP_ADDRESS" envDoc:"HTTP listen address, default :8080."`
	ReadHeaderTimeout time.Duration    `env:"HTTP_READ_HEADER_TIMEOUT" envDoc:"Time allowed to read headers, default 5s."`
	ReadTimeout       time.Duration    `env:"HTTP_READ_TIMEOUT" envDoc:"Request read timeout, zero disables it."`
	WriteTimeout      time.Duration    `env:"HTTP_WRITE_TIMEOUT" envDoc:"Response write timeout, zero disables it."`
	IdleTimeout       time.Duration    `env:"HTTP_IDLE_TIMEOUT" envDoc:"Keep-alive idle timeout, zero follows ReadTimeout."`
	ShutdownTimeout   time.Duration    `env:"HTTP_SHUTDOWN_TIMEOUT" envDoc:"Graceful shutdown timeout, default 10s."`
	Pagination        PaginationConfig `env:"prefix=HTTP_PAGINATION_"`
}

// PaginationConfig sets the default and maximum page size (20 and 100 by default).
// A zero MaxOffset in Config.Pagination leaves the offset uncapped.
// In [WithPagination], zero inherits the current offset cap.
type PaginationConfig struct {
	PageParam    string `env:"PAGE_PARAM" envDoc:"Page number query key, default page."`
	LimitParam   string `env:"LIMIT_PARAM" envDoc:"Page size query key, default limit."`
	OffsetParam  string `env:"OFFSET_PARAM" envDoc:"Row offset query key, default offset."`
	CursorParam  string `env:"CURSOR_PARAM" envDoc:"Continuation query key, default cursor."`
	SortParam    string `env:"SORT_PARAM" envDoc:"Sort expression query key, default sort."`
	MinLimit     int64  `env:"MIN_LIMIT" envDoc:"Minimum page size, default 1."`
	DefaultLimit int64  `env:"DEFAULT_LIMIT" envDoc:"Default page size, at most 20 unless configured."`
	MaxLimit     int64  `env:"MAX_LIMIT" envDoc:"Maximum page size, default 100."`
	MaxOffset    int64  `env:"MAX_OFFSET" envDoc:"Maximum offset, zero disables it."`
}

// Validate reports all HTTP setting errors and the first pagination error without modifying cfg.
func (cfg Config) Validate() error { return cfg.resolve() }

func (cfg *Config) resolve() error {
	var errs validate.Errors

	errs.Require(cfg.ReadHeaderTimeout >= 0, "HTTP_READ_HEADER_TIMEOUT must be non-negative")
	errs.Require(cfg.ReadTimeout >= 0, "HTTP_READ_TIMEOUT must be non-negative")
	errs.Require(cfg.WriteTimeout >= 0, "HTTP_WRITE_TIMEOUT must be non-negative")
	errs.Require(cfg.IdleTimeout >= 0, "HTTP_IDLE_TIMEOUT must be non-negative")
	errs.Require(cfg.ShutdownTimeout >= 0, "HTTP_SHUTDOWN_TIMEOUT must be non-negative")

	if len(cfg.Address) == 0 {
		cfg.Address = ":8080"
	}
	if cfg.ReadHeaderTimeout == 0 {
		cfg.ReadHeaderTimeout = 5 * time.Second
	}
	if cfg.ShutdownTimeout == 0 {
		cfg.ShutdownTimeout = 10 * time.Second
	}

	errs.Add(cfg.Pagination.resolve(PaginationConfig{
		PageParam:    "page",
		LimitParam:   "limit",
		OffsetParam:  "offset",
		CursorParam:  "cursor",
		SortParam:    "sort",
		MinLimit:     1,
		DefaultLimit: 20,
		MaxLimit:     100,
	}))

	return errs.Err()
}

func (p *PaginationConfig) resolve(parent PaginationConfig) error {
	p.MinLimit = cmp.Or(p.MinLimit, parent.MinLimit)
	p.MaxLimit = cmp.Or(p.MaxLimit, parent.MaxLimit)
	p.MaxOffset = cmp.Or(p.MaxOffset, parent.MaxOffset)
	if p.DefaultLimit == 0 {
		p.DefaultLimit = max(p.MinLimit, min(parent.DefaultLimit, p.MaxLimit))
	}
	switch {
	case p.MinLimit < 1:
		return fmt.Errorf("pagination: MinLimit must be positive")
	case p.MaxLimit < p.MinLimit:
		return fmt.Errorf("pagination: MaxLimit must be at least MinLimit (%d)", p.MinLimit)
	case p.DefaultLimit < p.MinLimit || p.DefaultLimit > p.MaxLimit:
		return fmt.Errorf("pagination: DefaultLimit must be between %d and %d", p.MinLimit, p.MaxLimit)
	case p.MaxOffset < 0:
		return fmt.Errorf("pagination: MaxOffset must be non-negative")
	}

	p.PageParam = cmp.Or(p.PageParam, parent.PageParam)
	p.LimitParam = cmp.Or(p.LimitParam, parent.LimitParam)
	p.OffsetParam = cmp.Or(p.OffsetParam, parent.OffsetParam)
	p.CursorParam = cmp.Or(p.CursorParam, parent.CursorParam)
	p.SortParam = cmp.Or(p.SortParam, parent.SortParam)

	keys := [...]string{p.PageParam, p.LimitParam, p.OffsetParam, p.CursorParam, p.SortParam}
	for i, key := range keys {
		if strings.TrimSpace(key) != key {
			return fmt.Errorf("pagination: invalid query key %q", key)
		}
		for _, previous := range keys[:i] {
			if previous == key {
				return fmt.Errorf("pagination: duplicate query key %q", key)
			}
		}
	}

	return nil
}
