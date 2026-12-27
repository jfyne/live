# Dependencies

## Core Framework Dependencies (Go)

### WebSocket Communication
- `github.com/coder/websocket` - WebSocket protocol implementation for real-time client-server communication

### Utilities
- `github.com/rs/xid` - Fast unique ID generation for session tracking
- `golang.org/x/net` - HTML parsing utilities for DOM manipulation
- `golang.org/x/time` - Rate limiting support for event throttling/debouncing

### Testing
- `github.com/google/go-cmp` - Deep comparison utilities for test assertions

## Client Library Dependencies (TypeScript/JavaScript)

Zero runtime dependencies. All dev dependencies are lean and native (Go/Rust/Node):

### Build & Bundle
- `typescript` (v7+, native Go compiler) - Type-checking and ESM/declaration emit
- `esbuild` (Go bundler) - Bundles and minifies `browser/auto.js` + sourcemap

### Linting & Formatting
- `oxlint` (Rust linter) - Fast static analysis for source and tests
- `oxfmt` (Rust formatter) - Prettier-compatible formatting and CI check

### Testing
- Node.js built-in `node:test` and `node:assert/strict` (with native TypeScript type-stripping on Node 22+)
- `happy-dom` - Lightweight DOM implementation for unit tests

## Standard Library Usage

Heavy reliance on Go stdlib:
- `html/template` - Server-side HTML rendering
- `net/http` - HTTP server and routing (framework is `http.Handler` compatible)
- `context` - Request scoping and cancellation
- `encoding/json` - WebSocket message serialization
- `sync` - Concurrency primitives

## External Service Integrations

**None required by default.** The framework is intentionally storage and service agnostic.

### Optional Integrations
- **PubSub Transport**: Pluggable interface for multi-instance clustering (users can implement with Redis, NATS, etc.)
- **State Store**: Pluggable interface for distributed state (default is in-memory)
