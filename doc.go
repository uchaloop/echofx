// Package echofx connects Echo v5 routes to typed service functions through Uber Fx.
//
// # Application setup
//
// Provide [Config] and install [Module] to run one HTTP server under Fx.
// For tests, [MakeApp] builds the router and [Handler] without a listener.
// Both paths accept the dependencies described by [Params].
//
// # Routes
//
// Register routes before serving. Choose [Handler.Query] or [Handler.Body] for
// a specific binding operation, or [Handler.Bind] for the application's binder.
// These builders validate the decoded input. Use [Handler.Custom] to supply
// your own binding and validation. Combine two arguments with [Pair].
// Request helpers require a non-nil Echo context for the active request.
// Service functions and callbacks shared across requests must be concurrency-safe.
//
// # Responses and errors
//
// JSON results use [BaseResponse] by default. [Handler.WithOptions] scopes
// formatting and pagination to a set of routes. [MakeErrorHandler] maps
// service errors to Problem Details using ordered application rules.
package echofx
