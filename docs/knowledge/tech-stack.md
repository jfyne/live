# Tech Stack

## Languages

- **Go 1.25+**: Backend framework implementation
- **TypeScript 7 / JavaScript (ESM)**: Browser client library for WebSocket communication, WeakMap-tracked event handling, and DOM patching

## Key Dependencies

### Go Dependencies (Minimal, stdlib-focused)
- `github.com/coder/websocket` - WebSocket protocol implementation
- `github.com/rs/xid` - Unique ID generation for sessions
- `golang.org/x/net` - HTML parsing utilities
- `golang.org/x/time` - Rate limiting support
- `github.com/google/go-cmp` - Testing comparisons

### TypeScript/JavaScript Dependencies (Dev-only, 0 runtime deps)
- **TypeScript 7** (native Go compiler) - Type-checking and `.d.ts`/ESM emit
- **esbuild** - Fast Go bundler and minifier
- **oxlint** - Fast Rust linter
- **oxfmt** - Fast Rust Prettier-compatible formatter
- **node:test** + **happy-dom** - Lightweight unit testing using Node 22+ native type-stripping

## Build Tools

- **go generate** - Embeds web assets into Go binary
- **esbuild** - Bundles TypeScript client library into `web/browser/auto.js`
- **just** - Build automation (`justfile`)
- **embedmd** - Embeds code examples in README

## External Integrations

None required - framework is storage-agnostic. Applications using Live choose their own database and external services. Optional PubSub interface available for multi-instance clustering.
