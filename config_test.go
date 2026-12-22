package echofx

import (
	"strings"
	"testing"
	"time"
)

func TestConfigValidationErrors(t *testing.T) {
	cfg := Config{
		ReadHeaderTimeout: -1,
		ReadTimeout:       -1,
		WriteTimeout:      -1,
		IdleTimeout:       -1,
		ShutdownTimeout:   -1,
		Pagination:        PaginationConfig{MinLimit: 100, MaxLimit: 10, DefaultLimit: 20, MaxOffset: -1},
	}
	before := cfg
	want := strings.Join([]string{
		"HTTP_READ_HEADER_TIMEOUT must be non-negative",
		"HTTP_READ_TIMEOUT must be non-negative",
		"HTTP_WRITE_TIMEOUT must be non-negative",
		"HTTP_IDLE_TIMEOUT must be non-negative",
		"HTTP_SHUTDOWN_TIMEOUT must be non-negative",
		"pagination: MaxLimit must be at least MinLimit (100)",
	}, "\n")

	if err := cfg.Validate(); err == nil || err.Error() != want {
		t.Fatalf("Validate() = %v, want %s", err, want)
	}
	if cfg != before {
		t.Fatal("Validate changed invalid configuration")
	}
	if _, _, err := MakeApp(Params{Config: cfg}); err == nil || err.Error() != want {
		t.Fatalf("MakeApp error = %v, want %s", err, want)
	}
}

func TestConfigDefaults(t *testing.T) {
	var cfg Config

	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg != (Config{}) {
		t.Fatal("Validate changed zero configuration")
	}
	if err := cfg.resolve(); err != nil {
		t.Fatal(err)
	}

	want := Config{
		Address:           ":8080",
		ReadHeaderTimeout: 5 * time.Second,
		ShutdownTimeout:   10 * time.Second,
		Pagination: PaginationConfig{
			PageParam:    "page",
			LimitParam:   "limit",
			OffsetParam:  "offset",
			CursorParam:  "cursor",
			SortParam:    "sort",
			MinLimit:     1,
			DefaultLimit: 20,
			MaxLimit:     100,
		},
	}
	if cfg != want {
		t.Fatalf("resolved config = %+v, want %+v", cfg, want)
	}
}

func TestPaginationInheritance(t *testing.T) {
	cfg := Config{Pagination: PaginationConfig{PageParam: "p", MaxOffset: 500}}
	_, h, err := MakeApp(Params{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}

	h, err = h.WithOptions(WithPagination(PaginationConfig{MaxLimit: 10}))
	if err != nil {
		t.Fatal(err)
	}

	local := h.cfg
	if err := WithPagination(PaginationConfig{MinLimit: 2, MaxLimit: 5})(&local); err != nil {
		t.Fatal(err)
	}

	want := h.cfg.pagination
	want.MinLimit = 2
	want.MaxLimit = 5
	want.DefaultLimit = 5
	if local.pagination != want || h.cfg.pagination.MaxLimit != 10 || h.cfg.pagination.DefaultLimit != 10 {
		t.Fatalf("global = %+v, local = %+v", h.cfg.pagination, local.pagination)
	}

	tests := []struct {
		cfg  PaginationConfig
		want string
	}{
		{cfg: PaginationConfig{MinLimit: -1}, want: "MinLimit"},
		{cfg: PaginationConfig{MinLimit: 6}, want: "MaxLimit"},
		{cfg: PaginationConfig{DefaultLimit: 6}, want: "DefaultLimit"},
		{cfg: PaginationConfig{MaxOffset: -1}, want: "MaxOffset"},
		{cfg: PaginationConfig{SortParam: "p"}, want: "duplicate query key"},
		{cfg: PaginationConfig{PageParam: " p"}, want: "invalid query key"},
	}

	for _, tt := range tests {
		err := WithPagination(tt.cfg)(&local)
		if err == nil || !strings.HasPrefix(err.Error(), "pagination: "+tt.want) {
			t.Errorf("%+v: unexpected error %v", tt.cfg, err)
		}
		if local.pagination != want {
			t.Fatalf("failed override changed pagination to %+v", local.pagination)
		}
	}
}

func BenchmarkConfig(b *testing.B) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{name: "Defaults"},
		{name: "Configured", cfg: Config{Address: ":9000", Pagination: PaginationConfig{MaxLimit: 10}}},
		{name: "Invalid", cfg: Config{ReadTimeout: -1, Pagination: PaginationConfig{MaxOffset: -1}}},
	}

	for _, tt := range tests {
		b.Run(tt.name+"/Validate", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = tt.cfg.Validate()
			}
		})
		b.Run(tt.name+"/Resolve", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				cfg := tt.cfg
				_ = cfg.resolve()
			}
		})
	}
}

func BenchmarkMakeApp(b *testing.B) {
	var shared Params

	validator, err := MakeValidator()
	if err != nil {
		b.Fatal(err)
	}
	shared.Echo.Validator = validator
	tests := []struct {
		name   string
		params Params
	}{
		{name: "Default"},
		{name: "SharedValidator", params: shared},
	}

	for _, tt := range tests {
		b.Run(tt.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := MakeApp(tt.params); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkHandlerOptions(b *testing.B) {
	_, h, err := MakeApp(Params{})
	if err != nil {
		b.Fatal(err)
	}
	cfg := PaginationConfig{DefaultLimit: 5}
	opt := WithPagination(cfg)
	b.Run("Reuse", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := h.WithOptions(opt); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Create", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := h.WithOptions(WithPagination(cfg)); err != nil {
				b.Fatal(err)
			}
		}
	})
}
