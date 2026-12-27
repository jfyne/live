# AGENTS.md

Guidance for contributors and coding agents working on `github.com/jfyne/live`.

## Repository Layout

| Path | Purpose |
| --- | --- |
| `/` (root) | Core Go module (`github.com/jfyne/live`, Go `1.25+`): engine, handlers, typed `View[S]`, sockets, rendering/diffing, pubsub, uploads |
| `page/` | Typed component API (`page.Component[S]`) with scoped events, child lifecycle, and `html/template` or `gomponents` composition |
| `web/` | Companion npm package `@jfyne/live` (ESM TypeScript client, Node `22+`, 0 runtime dependencies) and embedded `web/browser/auto.js` bundle |
| `examples/` | Separate Go module (`examples/go.mod`) containing runnable reference apps |
| `docs/knowledge/` | Architecture, conventions, dependencies, tech stack, and workflow notes |

## Backend (Go) Development

### Commands

Run these checks matching `.github/workflows/test.yaml`:

```bash
gofmt -l .
go vet ./...
go test -race ./...
cd examples && go mod tidy && go vet ./... && go build ./... && go test -race ./...
```

### Core Invariants

- **Per-socket actor model (`engine.go`, `socket.go`):** Socket state mutations and renders execute sequentially on the socket's actor goroutine. Do not mutate socket state concurrently from outside the actor or make an actor block waiting on its own mailbox.
- **Drain on write failure:** Keep the bounded drain path when socket writes fail so already-queued events are not silently dropped during disconnect/teardown.
- **Close codes:** Use `1001` for normal shutdown and deliberate `DeleteSocket`; reserve `1011` for unexpected failures (panic or mailbox overflow).
- **API compatibility:** Prefer the typed `live.View[S]` and `page.Component[S]` APIs for new examples/features while keeping the classic `live.Handler` API backwards compatible.

### Go Conventions

- **Stdlib-first, minimal dependencies:** Prefer the Go standard library (`html/template`, `net/http`, `context`, `encoding/json`, `testing`).
- **Errors:** Define sentinel errors in `errors.go` (`var ErrXxx = errors.New(...)`), wrap with `fmt.Errorf("context: %w", err)`, never swallow errors, and never panic in library code.
- **Imports:** Keep three alphabetical groups separated by blank lines: stdlib, external modules, local package imports.
- **Tests:** Co-locate `*_test.go` files in the same package as the code under test. Use `func TestXxx(t *testing.T)` and `func Example()` doc tests.

## Frontend (`web/`) Development

### Toolchain

Zero runtime dependencies; lean native dev toolchain requiring Node.js `22+`:

- **TypeScript 7 (`typescript`)** — native Go compiler (`tsc`) for type-checking and ESM/`.d.ts` emit
- **`esbuild`** — bundles `web/src/auto.ts` into `web/browser/auto.js` + `web/browser/auto.js.map`
- **`oxlint`** (`.oxlintrc.json`) — Rust linter run with `--deny-warnings`
- **`oxfmt`** (`.oxfmtrc.json`) — Rust formatter pinned to 4-space indentation and `printWidth: 100`
- **`node:test` + `node:assert/strict` + `happy-dom`** — runs `src/**/*.spec.ts` directly via Node native TypeScript type-stripping

### Commands

```bash
npm --prefix web run format        # Format web/ files with oxfmt
npm --prefix web run format:check  # Check formatting (run on Linux in CI)
npm --prefix web run lint          # Run oxlint --deny-warnings
npm --prefix web run typecheck     # Type-check library and tests with TS 7
npm --prefix web run build         # Type-check and rebuild browser/auto.js (+ sourcemap)
npm --prefix web run prepublishOnly # Emit dist/*.js and dist/*.d.ts
npm --prefix web test              # Run unit tests via node --test + happy-dom
go generate web/build.go           # Rebuild embedded browser bundle via go generate
```

### Architecture & Invariants

- **Instance-scoped client (`src/live.ts`):** `Live` owns its `AbortController`, `Forms`, `EventDispatch`, `Patcher`, `Socket`, and `Events`. Keep zero global static singletons and zero circular imports. `live.destroy()` must cleanly cancel timers, close the socket before aborting listeners (so `ack` clears loading classes), tear down hooks, and reset form/patch state.
- **Root-delegated events (`src/events.ts`):** Attach delegated listeners once on `document`/`window` via `{ signal }`. Do not reintroduce `live-*-wired` DOM mutations. Keep `focus`/`blur` and `submit` in capture phase (`submit` must read form values before target-phase hooks clear inputs, as in `examples/chat`).
- **DOM patching & hooks (`src/patch.ts`, `src/sync.ts`, `src/event.ts`):**
  - Preserve `SVG` and `MathML` namespaces when parsing patch HTML.
  - Tear down removed hook subtrees in reverse DOM order (children before parent) and auto-unsubscribe `handleEvent` cleanups.
  - Migrate hook subscriptions when replacing an element with the same `live-hook` name instead of remounting.
  - Track mounted hooks and cleanups with `WeakSet`/`WeakMap`, and guard hook lookups with `Object.hasOwn`.
- **WebSocket lifecycle (`src/socket.ts`):** Preserve exponential backoff with jitter, immediate retry on `window` `"online"`, stale-socket event guards (`this.conn !== conn`), malformed JSON handling, and flushing in-flight `trackedEvents` on `close` so `live-*-loading` classes do not stick.
- **Form preservation (`src/forms.ts`):** Escape attribute selectors for names such as `user[email]`, preserve caret selection (`selectionStart`/`selectionEnd`/`selectionDirection`), handle checkboxes/radios/`<select multiple>`, and skip controls untouched by a patch.
- **Uploads (`src/events.ts`):** Use `fetch` with `AbortSignal`, apply `live-submit-loading` immediately, and remove it on non-OK responses or errors.

### TypeScript & Generated-Asset Rules

- `web/tsconfig.json` targets `ES2022` (`lib: ["ES2022", "DOM", "DOM.Iterable"]`). Do not use ES2023+ array methods like `toReversed()`/`toSorted()` (their oxlint rules are disabled in `web/.oxlintrc.json` to match `ES2022`).
- Keep explicit relative `.ts` import extensions (`rewriteRelativeImportExtensions`) and erasable TypeScript syntax only (`erasableSyntaxOnly` — no `enum`, `namespace`, or parameter properties).
- Never hand-edit or format `web/browser/auto.js` or `web/browser/auto.js.map` (`oxfmt` and `oxlint` ignore `browser/**` and `dist/**`).
- Whenever you modify `web/src/`, run `npm --prefix web run build` and re-run Go tests so the embedded `web/browser/auto.js` and sourcemap stay in sync.
- Remove temporary `web/dist/` output if generated locally (it is gitignored; `npm pack`/`prepublishOnly` produces it).

## Docs, CI & Commit Hygiene

- Keep `[embedmd]` blocks in `README.md` (`example_test.go`, `page/example_test.go`, `web/src/interop.ts`) and files in `docs/knowledge/` in sync when public APIs or tooling change.
- Use Conventional Commits (`feat:`, `feat(scope):`, `fix:`, `fix(scope):`, `chore:`, `docs:`, `test:`).
- CI (`.github/workflows/test.yaml`) runs on both Linux and Windows across Go `1.25.x`–`1.27.x` and Node `22.x`–`24.x`. Formatting checks (`gofmt`, `oxfmt --check`) run on Linux.
