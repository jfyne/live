# AGENTS.md

Guidance for contributors and coding agents working on `github.com/jfyne/live`.

## Repository Layout

| Path | Purpose |
| --- | --- |
| `/` (root) | Core Go module (`github.com/jfyne/live`, Go `1.26+`): engine, handlers, typed `View[S]`, sockets, rendering/diffing, pubsub, uploads |
| `page/` | Typed component API (`page.Component[S]`) with scoped events, child lifecycle, and `html/template` or `gomponents` composition |
| `observer/` | Optional stdlib-only runtime & socket observer dashboard (`github.com/jfyne/live/observer`) built with `page.Component[S]` and `Engine.Snapshot()` |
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
- **Close codes:** Use `1001` only for deliberate `DeleteSocket` (the client marks itself disconnected and stays away), `1012` (`StatusServiceRestart`) for a done request context (server shutdown, request deadline) and `Engine.DisconnectSocket` (deliberate kick), so the client reconnects, `1008` for mailbox overflow or slow sockets, and `1011` for unexpected internal errors or panics.
- **Uploads (`upload*.go`):** Upload frames (`live:upload` events and binary chunks) share the websocket's ordered `incoming` queue so a submit always runs after its files arrive; chunk writes happen on the event processor, never on the actor, and progress renders are throttled (`uploadRenderInterval`). Files are written through the engine's `UploadStore` (`upload_store.go`, default `DiskUploadStore`): buffer the first `sniffLen` bytes and check `Accept` before calling `Create`, so refused content never reaches the store; derive each file's store context from the connection's upload context (cancelled when the read side closes) and cancel it before taking the writer's lock in `abort`, so a stalled `Write` never blocks the actor or teardown; always `Abort` a writer that is not committed. Every stored file has one owner: it is removed when its entry is replaced, cleared, consumed (unless `Upload.Keep`, also when the consume handler panics), cancelled, or its socket is deleted (`Socket.closeUploads`). Entries have a stable `id`: `AssignUpload`/`ClearUpload` match copies from `Uploads()` by it, never by name, and a copy never changes the server's file state. A ref names one file at a time (a reused ref retires the old one); tell the client about every dropped ref, completed ones included. A submit carries its refs (`Event.uploads`, wire `u`): check them on the actor before the handler runs and, if any file is gone, refuse it (`{"submit":id,"error"}` before the ack) and drop the rest of its batch. The reader peeks at `cancel` and replacing `start` controls to interrupt store calls, keeping their intent until ordered dispatch so writers that start meanwhile are interrupted too, and interrupts stalled store calls when the queue stays full (`uploadStallTimeout`). Never keep entries for unknown fields, and never send panic or store details to the client. Enforce `MaxFiles`, per-file `MaxSize`, per-socket `MaxUploadSize`, and `Accept` (against sniffed content, not the client's claim) on the server. There is no HTTP upload endpoint: the engine answers `POST` with `405`. Never let a user callback (`DetectContentType`) panic the event processor, and never send OS error details to the client (log them, send `ErrUploadFailed`).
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
- **Event wiring (`src/events.ts`):** Track wired element listeners in a `WeakMap` (no `live-*-wired` DOM mutations) and attach single `window` listeners (`live-window-*`, `popstate`) via `{ signal }`. Key debounce timers by `(element, attribute)`. Wire `live-click` before `live-patch`, wire elements before `mountSubtree()` so `live-submit` reads form values before target-phase hooks clear inputs (as in `examples/chat`), suppress `live-focus`/`live-blur` while `forms.isHydrating()` is true, and immediately clear loading classes when `sendAndTrack` returns `false` (offline).
- **DOM patching & hooks (`src/patch.ts`, `src/sync.ts`, `src/event.ts`):**
  - Parse patch HTML in the new node's parent context (`target.parentElement` for `Replace`, `target` for `Append`/`Prepend`) using `importNode(parent, false)` for non-XHTML parents (`SVG`, `MathML`, `foreignObject`).
  - Tear down removed hook subtrees in reverse DOM order (children before parent) and auto-unsubscribe `handleEvent` cleanups.
  - On same-hook replacement, clean up the old element's `handleEvent` subscriptions (`cleanupElement`) without firing `beforeDestroy`/`destroyed`, then call `updated()` and remount (`mounted()`) after `forms.hydrate()` and `wireElements()`.
  - Store one unique subscription entry per `handleEvent` registration so shared callbacks fire and unsubscribe independently.
  - Track mounted hooks and cleanups with `WeakSet`/`WeakMap`, and guard hook lookups with `Object.hasOwn`.
- **WebSocket lifecycle (`src/socket.ts`):** Preserve exponential backoff with jitter (resetting on first `patch` or after `stableDelayMs`, not bare `open`), immediate retry on `window` `"online"`, clean close (`1000`, `"pagehide"`) on `window` `"pagehide"` (cancelling timers and ignoring the stale close event), reconnect on `window` `"pageshow"` after `pagehide` or BFCache `persisted` restore, stale-socket event guards (`this.conn !== conn`), malformed JSON handling, and flushing in-flight `trackedEvents` on `close` so `live-*-loading` classes do not stick.
- **Form preservation (`src/forms.ts`):** Match controls via `form.elements` (handling special names like `user[email]` and external `form="id"` inputs), skip untouched controls (`snap.el.isConnected && snap.el.form === form`) except user-selected radios (`checkedDirty && checked`), skip disabled controls during `dehydrate()` (including `<fieldset disabled>`, via `:disabled` + fieldset fallback) rather than `hydrate()`, skip non-editable inputs (`submit`, `button`, `reset`, `image`, `file`), restore checkboxes/radios only when user-dirty (`checked !== defaultChecked`), preserve caret selection (`selectionStart`/`selectionEnd`/`selectionDirection`), and expose `isHydrating()` during `hydrate()` so restored focus does not fire `live-focus`.
- **Uploads (`src/upload.ts`, `src/events.ts`):** When the `connect` event advertises `uploads.chunk` (`Uploader.status()` is `"ready"`), upload files over the websocket: a `live:upload` `start` event, then binary frames (big-endian `uint32` ref + at most `chunk` bytes) with at most 4 unacked frames per batch (counted in frames, not bytes), and send the submit event (with the action and values read at submit time, and the batch's refs in `LiveEvent.uploads`) only after every file is `done`; a `{"submit":id,"error"}` reply fails it with `live:uploaderror` before its ack. Apply `live-submit-loading` immediately (re-applied by form id after a patch), ignore a second submit of a form while its files upload, and on a refusal, `abort`, or lost connection fail the whole batch: remove the loading class without submitting, dispatch `live:uploaderror`, and cancel every server-side ref of the batch except on connection loss. There is no `fetch` fallback: when the server does not advertise uploads, log the failure and send nothing.

### TypeScript & Generated-Asset Rules

- `web/tsconfig.json` targets `ES2022` (`lib: ["ES2022", "DOM", "DOM.Iterable"]`). Do not use ES2023+ array methods like `toReversed()`/`toSorted()` (their oxlint rules are disabled in `web/.oxlintrc.json` to match `ES2022`).
- Keep explicit relative `.ts` import extensions (`rewriteRelativeImportExtensions`) and erasable TypeScript syntax only (`erasableSyntaxOnly` — no `enum`, `namespace`, or parameter properties).
- Never hand-edit or format `web/browser/auto.js` or `web/browser/auto.js.map` (`oxfmt` and `oxlint` ignore `browser/**` and `dist/**`).
- Whenever you modify `web/src/`, run `npm --prefix web run build` and re-run Go tests so the embedded `web/browser/auto.js` and sourcemap stay in sync.
- Remove temporary `web/dist/` output if generated locally (it is gitignored; `npm pack`/`prepublishOnly` produces it).

## Docs, CI & Commit Hygiene

- Keep `[embedmd]` blocks in `README.md` (`example_test.go`, `page/example_test.go`, `web/src/interop.ts`) and files in `docs/knowledge/` in sync when public APIs or tooling change.
- Use Conventional Commits (`feat:`, `feat(scope):`, `fix:`, `fix(scope):`, `chore:`, `docs:`, `test:`).
- CI (`.github/workflows/test.yaml`) runs on both Linux and Windows across Go `1.26.x`–`1.27.x` and Node `22.x`–`24.x`. Formatting checks (`gofmt`, `oxfmt --check`) run on Linux.
