# Changelog

All notable changes to this module are documented in this file.

Entries are grouped by version and change type, with the newest version first.

## [Unreleased]

## [0.1.0] - 2026-12-22

### Added

- HTTP server startup and graceful shutdown through Fx, with optional zap logging and a built-in `GET /ping` route.
- Shared configuration for `Module` and `MakeApp` through `Params`, including native `echo.Config` and ordered error rules. `MakeApp` builds a router without opening a listener.
- Typed handlers with Echo request binding, validation and field-level diagnostics for path, query and header values.
- Page, offset and cursor pagination, custom cursor codecs and sorting by multiple fields.
- Configurable response formats and domain error mappings to HTTP Problem Details.

[Unreleased]: https://github.com/uchaloop/echofx/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/uchaloop/echofx/releases/tag/v0.1.0
