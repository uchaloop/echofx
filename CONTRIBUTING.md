# Contributing

Describe the behavior your change affects and how you verified it in the pull request. Update GoDoc and the relevant examples when a public contract changes.

## Source map

| Area | Files |
| --- | --- |
| Router construction and Fx lifecycle | [app.go](app.go), [fx.go](fx.go) |
| Server settings and handler overrides | [config.go](config.go), [options.go](options.go) |
| Route builders and request binding | [handler.go](handler.go), [bind.go](bind.go) |
| Validation and translations | [validator.go](validator.go) |
| List arguments and continuation tokens | [pagination.go](pagination.go), [cursor.go](cursor.go), [sort.go](sort.go) |
| JSON response formats | [response.go](response.go) |
| HTTP error handling and domain rules | [error_handler.go](error_handler.go), [problem](problem/) |

## Design guidelines

- Use Echo's routing, binding and middleware directly. Leave recovery, body limits and media type policies to the application.
- Build dependencies in Fx providers and register lifecycle hooks in an invoke. Keep router construction independent of opening a listener.
- Pass context and typed arguments to services. Keep Echo request state in the transport layer.
- Use public problem fields for client responses. Keep private causes out of response bodies and exercise error paths before and after the first write.

## Tests and examples

Keep Go tests next to the code they exercise. Use `echofx_test` for consumer-facing behavior. For a public API example, add a runnable function with expected output to [example_test.go](example_test.go).

Start with [route tests](routes_test.go) for request and response behavior. Use [lifecycle tests](fx_test.go) for startup and shutdown and [HTTP error tests](error_handler_test.go) for checks that require a real connection. These tests need access to local loopback sockets.

Keep [scenario files](tests/) and regression tests in sync. Reference the Go test with `# TestName` above each scenario. Match the setup, action and assertions to Given, When and Then. Describe independent guarantees separately and check references in both directions when renaming tests.

## Local checks

Run from the module root with Go 1.27.0 or newer. Use the Go and Staticcheck versions in [CI](.github/workflows/ci.yml) to reproduce the build job.

```sh
export GOWORK=off
go mod tidy -diff
go build ./...
go vet ./...
staticcheck ./...
go test -count=1 -race -cover -timeout=3m ./...
```

Run examples or measure allocations separately when relevant.

```sh
go test -run '^Example' -v ./...
go test -run '^$' -bench=. -benchmem ./...
```
