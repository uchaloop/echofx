# echofx

[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

**echofx integrates Echo v5 with Uber Fx and connects HTTP routes to typed Go functions.**

Echo handles routing and middleware. echofx manages one HTTP server per application, binds and validates input, and writes JSON responses. Service functions can work with `context.Context` and domain types.

[Installation](#installation) · [Quick start](#quick-start) · [Lifecycle](#lifecycle) · [Routes](#routes) · [Errors](#errors-and-diagnostics) · [Testing](#testing) · [Reference](#reference)

Requires Go 1.27.0 or later.

## Installation

```sh
go get github.com/uchaloop/echofx
```

## Quick start

In a Go module, add the example dependencies and save the program as `main.go`.

```sh
go get github.com/uchaloop/confx github.com/labstack/echo/v5 go.uber.org/fx
```

```go
package main

import (
	"context"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/uchaloop/confx"
	"github.com/uchaloop/echofx"
	"go.uber.org/fx"
)

type Product struct {
	ID int64 `json:"id"`
}

func fetch(_ context.Context, id int64) (Product, error) {
	return Product{ID: id}, nil
}

func register(e *echo.Echo, h *echofx.Handler) {
	e.Use(
		middleware.RecoverWithConfig(middleware.RecoverConfig{DisableStackAll: true}),
		middleware.BodyLimit(1<<20),
	)

	e.GET("/products/:id", h.Custom(echofx.BindID[int64]).OK(fetch))
}

var transport = fx.Module(
	"http",

	fx.Invoke(
		register,
	),
)

func main() {
	fx.New(
		confx.Module,
		confx.Provide[echofx.Config](),

		echofx.Module,

		transport,
	).Run()
}
```

Start the server and send a request from another terminal.

```sh
HTTP_ADDRESS=127.0.0.1:8080 go run .
```

```sh
curl -sS http://127.0.0.1:8080/products/42
```

```json
{"data":{"id":42}}
```

Try `curl -i http://127.0.0.1:8080/products/0`. The default validator rejects zero before calling `fetch`. The response is HTTP 400 with code `invalid_request` and an error for `id`.

## Lifecycle

1. Provide one `echofx.Config`. Supply optional `echo.Config`, `[]problem.Rule` and `*zap.Logger` through `fx.Supply` or `fx.Provide`. Keep them visible to echofx across module boundaries. A sibling module’s `fx.Private` values stay local.
2. Register dependencies that must outlive HTTP before `echofx.Module`. The module provides `*echo.Echo`, `*echofx.Handler` and `*http.Server`. Register routes during Fx initialization.
3. Fx starts the listener in `OnStart`. An unexpected serve failure requests application shutdown with exit code 1. On stop, the server drains active requests and closes connections if shutdown fails.

Use `fx.New(...).Run()` in services. When managing the lifecycle manually, wait for each `Start` or `Stop` call to finish before calling the next one. Create a new Fx application to restart HTTP after shutdown or rollback. See [Module](fx.go) for retry behavior.

The default address is `:8080`. The header timeout is 5s and the shutdown timeout is 10s. `GET /ping` returns 204.

Read and write timeouts default to zero. For a small JSON API, start with the following [configuration](config.go) and adjust it for your clients, proxy and request sizes. Long uploads and streaming responses may require longer deadlines.

```sh
export HTTP_READ_TIMEOUT=15s
export HTTP_WRITE_TIMEOUT=30s
export HTTP_IDLE_TIMEOUT=60s
```

echofx installs no middleware. The example registers recovery first and sets a 1 MiB body limit for this service. Choose limits per application or route.

## Routes

Use Echo groups and route middleware directly.

### Binding and validation

Choose the input source when registering the handler.

| Builder | Input |
| --- | --- |
| `h.Query[T]()` | Query parameters only |
| `h.Custom(echofx.BindID[int64])` | Positive integer from the id path parameter with the default validator |
| `h.Body[T]()` | Native `echo.BindBody` dispatch by content type |
| `h.Bind[T]()` | Application binder. With Echo defaults, later sources can overwrite earlier values. |
| `h.Custom(echofx.BindPath[T])` | Path parameters only |
| `h.Custom(echofx.BindHeaders[T])` | Request headers only |
| `h.Custom(bind)` | Application-defined binding and validation |

`Body` calls `echo.BindBody` directly, even with a custom `echo.Config.Binder`. URL-encoded forms can include query values. Use `Bind` to invoke the configured binder. With `Custom`, the supplied function owns validation.

Use separate inputs when a body must never override a path identifier. For example, `h.Custom(echofx.BindID[int64]).Body[Update]().OK(update)` passes the ID and the decoded update as separate arguments.

Validation paths use the first applicable field name in `json`, `query`, `param`, `header` order. Use consistent names or separate types when a field has different public names across sources.

### Pagination and sorting

| Parameter | Default behavior |
| --- | --- |
| `page` | Starts at 1. `Page` converts it to a zero-based offset. |
| `offset` | Starts at 0. `Offset` passes it through. |
| `limit` | Defaults to 20 with a maximum of 100. |
| `sort` | Use `field:asc` or `field:desc`. `SortMany` preserves repeated terms in order. |
| `cursor` | An absent token passes the cursor type's zero value. |

See [PaginationConfig](config.go) for overrides. Both `Page` and `Offset` pass limit and offset after the bound arguments. Use `OK` for a list or `OKWithTotal` for a list and matching count.

For example, add these declarations to the quick start and register `registerList` alongside `register` in the same `fx.Invoke`. The service returns the selected sort fields so you can inspect their order.

```go
type Filter struct {
	Name string `query:"name"`
}

type Field string

func (f Field) IsValid() bool { return f == "price" || f == "id" }

type Sort struct {
	Field  Field `json:"field"`
	IsDesc bool  `json:"isDesc"`
}

func makeSort(field Field, isDesc bool) Sort {
	return Sort{Field: field, IsDesc: isDesc}
}

func registerList(e *echo.Echo, h *echofx.Handler) {
	list := func(_ context.Context, _ Filter, terms []Sort, _, _ int64) ([]Sort, error) {
		return terms, nil
	}
	e.GET("/products", h.Query[Filter]().SortMany(makeSort).Page().OK(list))
}
```

Try `GET /products?name=tea&sort=price:desc&sort=id:asc&page=2&limit=5`. The service receives the filter, two sort terms, limit 5 and offset 5.

With `Cursor[C]()`, return the list, next cursor, continuation flag and error. Check `isNextAvailable` before using `next`. See [ExampleWithCursorCodec](example_test.go) for opaque string tokens.

### Responses

`BaseResponse` wraps successful JSON results in `data`, as in the quick start. A page with a total uses `PageList`.

```json
{"data":{"list":[],"total":0}}
```

A cursor response uses `CursorList`.

```json
{"data":{"list":[{"id":42}],"next":42,"isNextAvailable":true}}
```

Use `WithRawResponse()` to omit the envelope, `WithResponse` for a fallback formatter and `WithResponseFor` for an exact result type. Select raw or default output before registering exceptions. Call `ConfigureHandler` once per Fx scope with all local overrides. For a subset of routes, use `h.WithOptions(...)` and check the returned error. See [response options](options.go) for inheritance and reset behavior.

## Errors and diagnostics

Register domain mappings as an ordered `[]problem.Rule`. The first matching rule wins. An explicit `*problem.Problem` takes precedence. The default handler returns Problem Details and hides unclassified failures behind a generic 500 response.

To map a domain error in the quick start, import `errors` and `github.com/uchaloop/echofx/problem`. Declare the sentinel at package scope and return it from `fetch` for a missing product.

```go
var errMissing = errors.New("product missing")
```

Add this option to `fx.New` before `echofx.Module`. Keep the rules visible to the HTTP module.

```go
fx.Supply(
	[]problem.Rule{
		problem.NotFound(errMissing, "product_missing"),
	},
),
```

Application rules run before the built-in mappings. With default validation and error handling, common outcomes include the following.

| Failure | Status |
| --- | --- |
| Invalid path, query or header parameter from a source-specific binder | 400 |
| Body limit exceeded (`*http.MaxBytesError`) | 413 |
| Unsupported media type reported by Echo | 415 |
| Body validation failure | 422 |
| Unclassified application failure | 500 |

Clients should use the HTTP status and the problem's `code` when present to decide how to handle a failure. For validation errors, use `errors[].path` to locate the field and `errors[].code` when present to identify the failed rule. Treat `errors[].message` as human-readable text. Its wording can change when the application overrides a translation or updates the validator.

Echo selects the decoder by Content-Type. Its default JSON decoder ignores unknown fields. Use validation tags for required fields and route middleware for media type restrictions. To change decoding, supply `echo.Config.JSONSerializer`. A custom `echo.Config.HTTPErrorHandler` takes over error mapping and logging, bypassing the supplied rules.

An optional Fx `*zap.Logger` supplies HTTP logging unless `echo.Config.Logger` is set.

## Testing

Use `echofx.MakeApp(echofx.Params{})` or pass the same dependencies in `Params` to build the router and handler without a listener. Register routes and call `ServeHTTP` with an `httptest.ResponseRecorder`. See [ExampleMakeApp](example_test.go) and the [route tests](routes_test.go).

## Reference

[Configuration](config.go) · [Handler](handler.go) · [Options](options.go) · [Problem mapping](problem/mapper.go) · [Fx integration](fx.go)

[Examples](example_test.go) · [Changelog](CHANGELOG.md) · [Contributing](CONTRIBUTING.md) · [MIT License](LICENSE)
