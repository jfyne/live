# ⚡ live

[![Go Reference](https://pkg.go.dev/badge/github.com/jfyne/live#.svg)](https://pkg.go.dev/github.com/jfyne/live#)

Real-time user experiences with server-rendered HTML in Go. Inspired by and
borrowing from Phoenix LiveViews.

Live is intended as a replacement for React, Vue, Angular etc. You can write
an interactive web app just using Go and its templates.

![](https://github.com/jfyne/live-examples/blob/main/chat.gif)

The structures provided in this package are compatible with `net/http`, so will play
nicely with middleware and other frameworks.

## Community

For bugs please use github issues. If you have a question about design or adding features, I
am happy to chat about it in the discussions tab.

Discord server is [here](https://discord.gg/TuMNaXJMUG).

## Getting Started

### Examples

- [Alpinejs](https://github.com/jfyne/live/tree/master/examples/alpine)
- [Buttons](https://github.com/jfyne/live/tree/master/examples/buttons)
- [Chart](https://github.com/jfyne/live/tree/master/examples/chart)
- [Chat](https://github.com/jfyne/live/tree/master/examples/chat)
- [Classic Handler](https://github.com/jfyne/live/tree/master/examples/classic)
- [Clock](https://github.com/jfyne/live/tree/master/examples/clock)
- [Cluster](https://github.com/jfyne/live/tree/master/examples/cluster)
- [Error](https://github.com/jfyne/live/tree/master/examples/error)
- [Observer](https://github.com/jfyne/live/tree/master/examples/observer)
- [Pagination](https://github.com/jfyne/live/tree/master/examples/pagination)
- [Prefill](https://github.com/jfyne/live/tree/master/examples/prefill)
- [Todo](https://github.com/jfyne/live/tree/master/examples/todo)
- [Uploads](https://github.com/jfyne/live/tree/master/examples/uploads)

#### Live components

- [World Clocks](https://github.com/jfyne/live/tree/master/examples/clocks)
- [Components](https://github.com/jfyne/live/tree/master/examples/components)

See the [examples README](https://github.com/jfyne/live/tree/master/examples) for run commands and an overview of every example (for example, `cd examples && go run ./buttons`).

### Install

```
go get github.com/jfyne/live
```

See the [examples](https://github.com/jfyne/live/tree/master/examples) for usage.

### First handler

Here is an example demonstrating how we would make a simple thermostat using the recommended typed `live.View[S]` API. Live is compatible
with `net/http`.

[embedmd]:# (example_test.go)
```go
package live

import (
	"context"
	"html/template"
	"net/http"
)

// ThermoModel holds the state of our thermostat.
type ThermoModel struct {
	C float32
}

var thermoTmpl = template.Must(template.New("thermo").Parse(`
	<div>{{.State.C}}</div>
	<button live-click="temp-up">+</button>
	<button live-click="temp-down">-</button>
	<!-- Include to make live work -->
	<script src="/live.js"></script>
`))

// Example shows a simple temperature control using the typed View API and the
// "live-click" event.
func Example() {
	// Create a typed View backed by a pre-parsed html/template.
	// WithViewMount initializes the state when a new page loads.
	v, err := NewView[ThermoModel](
		WithViewTemplate[ThermoModel](thermoTmpl),
		WithViewMount(func(_ context.Context, s *SocketOf[ThermoModel]) error {
			if !s.HasState() {
				s.Set(ThermoModel{C: 19.5})
			}
			return nil
		}),
	)
	if err != nil {
		panic(err)
	}

	// Update atomically modifies the socket's ThermoModel snapshot and Live
	// diffs and pushes the minimal DOM patch to the browser.
	v.HandleEvent("temp-up", func(_ context.Context, s *SocketOf[ThermoModel], _ Params) error {
		s.Update(func(m *ThermoModel) { m.C += 0.1 })
		return nil
	})

	v.HandleEvent("temp-down", func(_ context.Context, s *SocketOf[ThermoModel], _ Params) error {
		s.Update(func(m *ThermoModel) { m.C -= 0.1 })
		return nil
	})

	http.Handle("/thermostat", NewHttpHandler(context.Background(), v.Handler()))

	// This serves the JS needed to make live work.
	http.Handle("/live.js", Javascript{})

	http.ListenAndServe(":8080", nil)
}
```

Notice the `script` tag. Live's javascript is embedded within the library for ease of use, and
is required to be included for it to work. You can also use the companion
[npm package](https://www.npmjs.com/package/@jfyne/live) to add to any existing web app build
pipeline.

### Classic `live.Handler` API

The original untyped `live.NewHandler` + `live.WithTemplateRenderer` + `.Assigns` API remains fully supported for backwards compatibility. See the [classic handler example](https://github.com/jfyne/live/tree/master/examples/classic).

### Live components

When a page grows multiple independent stateful widgets or you want reusable interactive widgets across routes, use the `page` package. Each socket owns a typed `page.Component[S]` tree with scoped events, child `Mount`/`Unmount`, component-scoped `c.Go` goroutines, `WithBroadcast`, and safe `html/template` or `gomponents` composition.
The [components examples](https://github.com/jfyne/live/tree/master/examples/components) show how to create
components. Those are then used in the [world clocks example](https://github.com/jfyne/live/tree/master/examples/clocks).

[embedmd]:# (page/example_test.go)
```go
package page

import (
	"context"
	"net/http"

	"github.com/jfyne/live"
)

// NewGreeter creates a new greeter component.
func NewGreeter(id, name string) (*Component[string], error) {
	return New[string](
		id,
		WithState(name),
		WithHTML[string](`
			<div class="greeter">Hello {{.State}}</div>
			<script src="/live.js"></script>
		`),
	)
}

func Example() {
	h := live.NewHandler(
		WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
			return NewGreeter("hello-id", "World!")
		}),
	)

	http.Handle("/", live.NewHttpHandler(context.Background(), h))
	http.Handle("/live.js", live.Javascript{})
	http.ListenAndServe(":8080", nil)
}
```

## Navigation

Live provides functionality to use the browsers pushState API to update its query parameters. This can be done from
both the client side and the server side.

### Client side

The `live-patch` handler should be placed on an `a` tag element as it reads the `href` attribute in order to apply
the URL patch.

```html
<a live-patch href="?page=2">Next page</a>
```

Clicking on this tag will result in the browser URL being updated, and then an event sent to the backend which will
trigger the handler's `HandleParams` callback. With the query string being available in the params map of the handler.

```go
h.HandleParams(func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
    ...
    page := p.Int("page")
    ...
})
```

### Server side

Using the Socket's `PatchURL` func the serverside can make the client update the browsers URL, which will then trigger the `HandleParams` func.

See the [pagination example](https://github.com/jfyne/live/tree/master/examples/pagination) for both client-side `live-patch` and server-side `PatchURL` usage.

### Redirect

The server can also trigger a redirect if the Socket's `Redirect` func is called. This will simulate an HTTP redirect
using `window.location.replace`.

## Features

### Click Events

- [ ] live-capture-click
- [x] live-click
- [x] live-value-*

The `live-click` binding is used to send click events to the server.

```html
<div live-click="inc" live-value-myvar1="val1" live-value-myvar2="val2"></div>
```

See the [buttons example](https://github.com/jfyne/live/tree/master/examples/buttons) for usage.

### Focus / Blur Events

- [x] live-window-focus
- [x] live-window-blur
- [x] live-focus
- [x] live-blur

Focus and blur events may be bound to DOM elements that emit such events,
using the `live-blur`, and `live-focus` bindings, for example:

```html
<input name="email" live-focus="myfocus" live-blur="myblur"/>
```

### Key Events

- [x] live-window-keyup
- [x] live-window-keydown
- [x] live-keyup
- [x] live-keydown
- [x] live-key

The onkeydown, and onkeyup events are supported via the `live-keydown`, and `live-keyup`
bindings. Each binding supports a `live-key` attribute, which triggers the event for the
specific key press. If no `live-key` is provided, the event is triggered for any key press.
When pushed, the value sent to the server will contain the "key" that was pressed.

See the [buttons example](https://github.com/jfyne/live/tree/master/examples/buttons) for usage.

### Form Events

- [ ] live-auto-recover
- [ ] live-trigger-action
- [ ] live-disable-with
- [ ] live-feedback-for
- [x] live-submit
- [x] live-change

To handle form changes and submissions, use the `live-change` and `live-submit` events. In general,
it is preferred to handle input changes at the form level, where all form fields are passed to the
handler's event handler given any single input change. For example, to handle real-time form validation
and saving, your template would use both `live-change` and `live-submit` bindings.

See the [todo example](https://github.com/jfyne/live/tree/master/examples/todo) and [prefill example](https://github.com/jfyne/live/tree/master/examples/prefill) for usage.

### Rate Limiting

- [x] live-debounce
- [ ] live-throttle

All events can be rate-limited on the client by using the `live-debounce` and `live-throttle` bindings,
with the following behavior:

`live-debounce` accepts either an integer timeout value (in milliseconds),
or "blur". When an integer is provided, emitting the event is delayed by the specified milliseconds. When
"blur" is provided, emitting the event is delayed until the field is blurred by the user. Debouncing is typically
used for input elements.

`live-throttle` accepts an integer timeout value to throttle the event in milliseconds. Unlike debounce,
throttle will immediately emit the event, then rate limit it at once per provided timeout. Throttling is
typically used to rate limit clicks, mouse and keyboard actions.

### DOM Patching

- [x] live-update

A container can be marked with `live-update`, allowing the DOM patch operations
to avoid updating or removing portions of the view, or to append or prepend the
updates rather than replacing the existing contents. This is useful for client-side
interop with existing libraries that do their own DOM operations. The following
`live-update` values are supported:

- `replace` - replaces the element with the contents
- `ignore` - ignores updates to the DOM regardless of new content changes
- `append` - append the new DOM contents instead of replacing
- `prepend` - prepend the new DOM contents instead of replacing

When using `append` or `prepend`, a unique DOM `id` must be set on each child element.

See the [chat example](https://github.com/jfyne/live/tree/master/examples/chat) (`live-update="append"`) and [chart example](https://github.com/jfyne/live/tree/master/examples/chart) (`live-update="ignore"`) for usage.

### JS Interop

- [x] live-hook

### Hooks

Hooks take the following form. They allow additional javascript to hook into the live lifecycle.
These should be used to implement custom behavior and bind additional events which are not supported
out of the box.

[embedmd]:# (web/src/interop.ts)
```ts
import type { LiveEvent } from "./event.ts";

/**
 * Plain event payload accepted by HookContext.pushEvent.
 */
export interface PushEventPayload {
    t: string;
    d?: unknown;
    i?: number;
}

/**
 * Execution context bound to `this` when invoking a hook lifecycle callback.
 */
export interface HookContext {
    readonly el: Element;
    pushEvent: (e: LiveEvent | PushEventPayload) => void;
    handleEvent: (event: string, callback: (data: unknown) => void) => () => void;
}

/**
 * Hooks supplied for interop.
 */
export interface Hooks {
    [id: string]: Hook;
}

/**
 * A hook for running external JS.
 */
export interface Hook {
    /**
     * The element has been added to the DOM and its server
     * LiveHandler has finished mounting.
     */
    mounted?: (this: HookContext) => void;

    /**
     * The element is about to be updated in the DOM.
     * Note: any call here must be synchronous as the operation
     * cannot be deferred or cancelled.
     */
    beforeUpdate?: (this: HookContext) => void;

    /**
     * The element has been updated in the DOM by the server.
     */
    updated?: (this: HookContext) => void;

    /**
     * The element is about to be removed from the DOM.
     * Note: any call here must be synchronous as the operation
     * cannot be deferred or cancelled.
     */
    beforeDestroy?: (this: HookContext) => void;

    /**
     * The element has been removed from the page, either by
     * a parent update, or by the parent being removed entirely.
     */
    destroyed?: (this: HookContext) => void;

    /**
     * The element's parent LiveHandler has disconnected from
     * the server.
     */
    disconnected?: (this: HookContext) => void;

    /**
     * The element's parent LiveHandler has reconnected to the
     * server.
     */
    reconnected?: (this: HookContext) => void;
}

/**
 * The DOM management interface. This allows external JS libraries to
 * interop with Live.
 */
export interface DOM {
    /**
     * The fromEl and toEl DOM nodes are passed to the function
     * just before the DOM patch operation occurs in Live. This
     * allows external libraries to (re)initialize DOM elements
     * or copy attributes as necessary as Live performs its own
     * patch operations. The update operation cannot be cancelled
     * or deferred, and the return value is ignored.
     */
    onBeforeElUpdated?: (fromEl: Element, toEl: Element) => void;
}
```

When hook lifecycle callbacks are called, `this` is bound to `HookContext`:

- `this.el` (`Element`) - bound DOM node
- `this.pushEvent(event: LiveEvent | { t: string; d?: unknown; i?: number })` - method to push an event from the client to the Live server
- `this.handleEvent(event: string, cb: (payload: unknown) => void): () => void` - method to subscribe to an event pushed from the server; returns an unsubscribe function, and subscriptions registered on a hook are also automatically unsubscribed when the element is destroyed.

See the [chat example](https://github.com/jfyne/live/tree/master/examples/chat) for usage.

### Integrating with your app

There are two ways to integrate javascript into your applications. The first is the simplest, using the built
in javascript handler. This includes client side code to initialise the live handler and automatically looks for
hooks at `window.Hooks`. All of the examples except [alpine](https://github.com/jfyne/live/tree/master/examples/alpine) use this method.

To add a custom hook register it before including the `live.js` file.
```javascript
window.Hooks = window.Hooks || {};
window.Hooks['my-hook'] = {
	mounted: function() {
		// ...
	}
};
```

Use the `live-hook` attribute to wire the hook with live.
```html
<div live-hook="my-hook"></div>
```

See the [chat example](https://github.com/jfyne/live/tree/master/examples/chat), [chart example](https://github.com/jfyne/live/tree/master/examples/chart), and [error example](https://github.com/jfyne/live/tree/master/examples/error) for usage.

The second method is suited for more complex apps, there is a companion package published on npm. It is an ESM package with zero runtime dependencies and exports `Live`, `LiveEvent`, `Hooks`, `Hook`, `HookContext`, `DOM`, and `PushEventPayload`. The version should be kept in sync with the current go version. See [web/README.md](web/README.md) for package details.

```bash
> npm i @jfyne/live
```

This can then be used to initialise the live handler on a page

```typescript
import { Live } from "@jfyne/live";

const hooks = {};
const dom = {}; // Optional DOM interop callbacks, e.g. onBeforeElUpdated.

const live = new Live(hooks, dom);
live.init();

// Tear down listeners, timers, hooks, form snapshots, and the WebSocket:
live.destroy();
```

This allows more control over how hooks are passed to live, and when it should be initialised. It is expected
that you would then build your compiled javascript and serve it. See the
[alpine example](https://github.com/jfyne/live/tree/master/examples/alpine).

## Errors and exceptions

There are two types of errors in a live handler, and how these are handled are separate.

### Unexpected errors

Errors that occur during the initial mount, initial render and web socket
upgrade process are handled by the handler `ErrorHandler` func.

Errors that occur while handling incoming web socket messages will trigger
a response back with the error.

### Expected errors

In general errors which you expect to happen such as form validations etc.
should be handled by just updating the data on the socket and
re-rendering.

If you return an error in the event handler live will send an `"err"` event
to the socket. You can handle this with a hook. An example of this can be
seen in the [error example](https://github.com/jfyne/live/tree/master/examples/error).

##  Loading state and errors

By default, the following classes are applied to the handlers body:

- `live-connected` - applied when the view has connected to the server
- `live-disconnected` - applied when the view is not connected to the server
- `live-error` - applied when an error occurs on the server. Note, this class will be applied in conjunction with `live-disconnected` if connection to the server is lost.

All `live-` event bindings apply their own css classes when pushed. For example the following markup:

```html
<button live-click="clicked" live-window-keydown="key">...</button>
```

On click, it receives the `live-click-loading` class, and on window keydown it
receives the `live-window-keydown-loading` class. The css loading classes are maintained
until an acknowledgement is received on the client for the pushed event, the WebSocket
disconnects/closes, or a file upload fails.

The following events receive css loading classes (`<attribute>-loading`):

- `live-patch` - `live-patch-loading`
- `live-click` - `live-click-loading`
- `live-contextmenu` - `live-contextmenu-loading`
- `live-mousedown` - `live-mousedown-loading`
- `live-mouseup` - `live-mouseup-loading`
- `live-change` - `live-change-loading`
- `live-submit` - `live-submit-loading`
- `live-focus` - `live-focus-loading`
- `live-blur` - `live-blur-loading`
- `live-window-focus` - `live-window-focus-loading`
- `live-window-blur` - `live-window-blur-loading`
- `live-keydown` - `live-keydown-loading`
- `live-keyup` - `live-keyup-loading`
- `live-window-keydown` - `live-window-keydown-loading`
- `live-window-keyup` - `live-window-keyup-loading`

## Broadcasting to different nodes

In production it is often required to have multiple instances of the same application running, in order to handle this
live has a PubSub element. This allows nodes to publish onto topics and receive those messages as if they were all
running as the same instance. See the [cluster example](https://github.com/jfyne/live/tree/master/examples/cluster) for
usage.

## Uploads

Live supports interactive file uploads with progress indication. Files travel over the page's own websocket, so
uploads need no extra endpoint, reach the node that holds the socket in a multi-instance deployment, and are
checked as they arrive. See the [uploads example](https://github.com/jfyne/live/tree/master/examples/uploads)
for usage.

```go
s.AllowUploads(&live.UploadConfig{
    Name:     "photos",           // the file input's name
    MaxFiles: 3,                  // files per submit
    MaxSize:  10 * 1024 * 1024,   // bytes per file
    Accept:   []string{"image/*"}, // checked against the file's content
})
```

### Features

Accept specification - Define accepted file types, max number of entries, max file size, etc. When the client
selects file(s), the file metadata can be validated with a helper function. `Accept` takes media types such as
`image/png`, wildcards such as `image/*`, or `*/*`, ignoring parameters. Received files are checked against the type
detected from their content with `http.DetectContentType`; set `UploadConfig.DetectContentType` to recognise types it
cannot tell apart (office documents, CSV).

Reactive entries - Uploads are populated in the `.Uploads` template context. Entries automatically respond
to progress and errors.

Limits - `MaxFiles` and `MaxSize` apply per config, and the engine's `MaxUploadSize` (`live.WithMaxUploadSize`,
100MB by default) caps everything one socket has staged at once. Files are sent in chunks that fit the websocket's
`MaxMessageSize`, with a bounded number of unacknowledged chunks, so neither side buffers a whole file in memory.

### Entry validation

File selection triggers the usual form change event and there is a helper function to validate the uploads.
Use `live.ValidateUploads` to validate the incoming files. Any validation errors will be available in the `.Uploads`
context in the template. A validation that runs while files are uploading keeps the uploads the form still lists.

### Consume the uploads

When a form is submitted its files are first uploaded to the engine's upload store, then the submit event is
triggered. Within the event handler use the `live.ConsumeUploads` helper function to then move the uploaded files to
where you need them. The handler only sees files that arrived completely and passed validation; the errors of the
rest are returned. `Upload.File()` opens a file for reading (`Upload.Open(ctx)` to pass a context). A file is removed from the store once its handler
returns, so copy it, move it (with the default store, `os.Rename` its `Upload.Key()`, which is its path), or call
`Upload.Keep()` to leave it where it is. `Upload.Name` is the client's filename with any directories and control
characters removed: choose your own name when storing a file.

Files that are never consumed are removed when they are replaced, when a validation no longer lists them, and when
the socket disconnects.

### Storage

By default files are written to the local disk, in `live.WithUploadStagingLocation` (the OS temp directory by
default), named `live-upload-*`. To write them somewhere else, such as cloud storage, implement `live.UploadStore`
and pass it to `live.WithUploadStore`:

```go
type UploadStore interface {
    Create(ctx context.Context, info UploadInfo) (UploadWriter, error)
    Open(ctx context.Context, key string) (io.ReadCloser, error)
    Remove(ctx context.Context, key string) error // a missing key is not an error
}

type UploadWriter interface {
    io.Writer
    Commit(ctx context.Context) (key string, err error) // after the last byte
    Abort(ctx context.Context) error                    // discard the file
}
```

`Create` is only called once a file's content type has been checked against `Accept`, so refused content never
reaches the store, and `UploadInfo` carries the detected type. Its context ends when the file is complete or
discarded, or the client disconnects, and `Write` must return when it does, so a stalled write never holds up a
handler or the socket's teardown. `Abort` and `Remove` run synchronously when files are discarded, so keep them
quick. A failed `Remove` is logged and not retried: give a remote store's staging area a lifecycle rule that deletes
old files. A store backed by Google Cloud Storage, for example (a sketch, not compiled here):

```go
type gcsStore struct{ bucket *storage.BucketHandle }

func (s gcsStore) Create(ctx context.Context, info live.UploadInfo) (live.UploadWriter, error) {
    key := "staging/" + rand.Text()
    w := s.bucket.Object(key).NewWriter(ctx) // cancelling ctx abandons the upload
    w.ContentType = info.Type
    return &gcsWriter{w: w, key: key}, nil
}

func (s gcsStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
    return s.bucket.Object(key).NewReader(ctx)
}

func (s gcsStore) Remove(ctx context.Context, key string) error {
    if err := s.bucket.Object(key).Delete(ctx); err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
        return err
    }
    return nil
}

type gcsWriter struct {
    w   *storage.Writer
    key string
}

func (g *gcsWriter) Write(p []byte) (int, error)            { return g.w.Write(p) }
func (g *gcsWriter) Commit(context.Context) (string, error) { return g.key, g.w.Close() }
func (g *gcsWriter) Abort(context.Context) error            { return nil } // Create's ctx is already cancelled
```

Writes run on the socket's event processor, in order with its events, so a client uploads no faster than the store
accepts its writes. Store errors are logged; the client is only told that the upload failed.

### Errors on the client

When an upload fails (a refused file, a lost connection, or a server that does not take uploads) the client sends
no submit event, removes the form's `live-submit-loading` class, logs the error and dispatches a bubbling
`live:uploaderror` event from the form with `detail.error`. The same happens when the server refuses a submit
because one of its files is gone, for example after the selection changed while the files uploaded:

```js
document.addEventListener("live:uploaderror", (e) => alert(e.detail.error));
```

A second submit of a form while its files upload is ignored. The submit is sent with the action and values the form
had when it was submitted, even if a render changes the form meanwhile. A refused file keeps its error in
`.Uploads` until the next selection or upload, while the rest of its batch is removed.

### Protocol

Files are only accepted over the websocket; the engine answers `POST` with `405 Method Not Allowed`. The Go engine
and the `@jfyne/live` client must be upgraded together. For custom clients, the protocol is:

1. The `connect` event carries `{"uploads":{"chunk":N}}` when the server takes uploads.
2. The client sends `{"t":"live:upload","d":{"op":"start","files":[{"ref":1,"field":"photos","name":"a.png","size":1234,"type":"image/png"}]}}`.
   `ref` is a non-zero `uint32` the client picks, unique among its uploads in flight; reusing the ref of a finished
   file retires it, so a ref only ever names the latest file. A `start` replaces earlier entries of the fields it
   names. The server checks `MaxFiles`, `MaxSize`, `MaxUploadSize`, and `Accept` against the claimed `type` when
   the config has no `DetectContentType`; it does not reply for a file it accepts, and replies
   `{"ref":1,"error":"..."}` for a file it refuses. Files for fields without an `UploadConfig` are refused and not
   kept.
3. It sends each file as binary frames: the file's `ref` as a big-endian `uint32`, followed by at most `N` bytes.
   The client keeps at most four frames unacked.
4. The server replies to every frame with `{"t":"live:upload","d":{"ref":1,"bytes":n}}`, where `n` is the total
   received so far, adding `"done":true` to the reply for the frame that completes the file. An empty file is
   `done` straight after `start`. Refused content gets `{"ref":1,"error":"..."}`.
5. After every file is `done`, the client sends the form's submit event with the refs of its files:
   `{"t":"save","i":7,"d":{...},"u":[1]}`. The server runs it only if every one of those files is still staged;
   otherwise it sends `{"t":"live:upload","d":{"submit":7,"error":"..."}}`, drops the rest of the batch, and acks
   the event without running it.

`{"op":"cancel","refs":[1]}` abandons files, finished ones included; a file the server refused keeps its entry, and
its error, without the ref. A cancel, or a `start` that replaces a field, interrupts a store call for those files as
soon as it arrives, ahead of the events queued before it. The server also answers `{"ref":1,"error":"..."}` when it
drops a file the client sent, for example because a validation no longer lists it, or a frame arrives for a ref it
does not know. While the event queue stays full and a store call holds it up for 30 seconds, the server interrupts
the files being received.

`live:upload` is a reserved event name.

## Live Observer

Live ships an optional, zero-external-dependency runtime and socket observer package at [`github.com/jfyne/live/observer`](observer/) inspired by Erlang `:observer` and Phoenix LiveDashboard. It dogfoods `page.Component[S]` and monitors read-only `Engine.Snapshot()` / `Socket.Snapshot()` telemetry alongside Go runtime stats.

```go
logs := observer.NewLogBuffer(500)
slog.SetDefault(slog.New(logs.Wrap(slog.NewTextHandler(os.Stderr, nil))))
traffic := observer.NewTrafficTracker(200)

dash, err := observer.New(
	ctx,
	observer.WithEngine("app", appEngine),
	observer.WithLogBuffer(logs),
	observer.WithTrafficTracker(traffic),
	observer.WithScriptPath("/debug/live/live.js"),
)
if err != nil {
	return err
}

mux := http.NewServeMux()
mux.Handle("/", appEngine)
mux.Handle("/debug/live/", dash)
http.ListenAndServe(":8080", traffic.Middleware(mux))
```

Dashboard tabs:

- **Overview** — inline SVG sparklines (heap alloc, goroutines, GC pause, HTTP req/s), runtime memory breakdown bar, and per-engine counters
- **Sockets** — live actor mailbox depth, outgoing/backlog counts, event/self/render totals, last render time, uptime, and disconnect action
- **Goroutines** — grouped `pprof` stack traces by category with a slide-out stack drawer
- **Logs & Traffic** — live `slog` stream and normalized HTTP route latency/error table (WebSocket upgrades excluded)
- **System** — Go version, module info, dependencies, and build settings

For custom monitoring, call `engine.Snapshot()` or `socket.Snapshot()` directly (read-only snapshots safe to call from any goroutine, including inside event handlers). Key options include `WithTitle`, `WithEngine`, `WithIncludeSelf`, `WithLogBuffer`, `WithTrafficTracker`, `WithSampleInterval`, `WithActions(false)`, `WithScriptPath`, and `WithNavLink`. Keyboard shortcuts: `1`–`5` switch tabs, `/` focuses search, `p` pauses/resumes live ticks, and `Esc` closes the stack drawer.

> **Security:** The observer exposes runtime stack traces, logs, module metadata, and active socket IDs, and allows GC/disconnect actions by default. Protect it behind authentication or bind it to an internal interface in production; pass `observer.WithActions(false)` for read-only mode.

See the [observer example](https://github.com/jfyne/live/tree/master/examples/observer) for a runnable dashboard paired with a live workload playground (`cd examples && go run ./observer`).

## Development

For repository conventions and invariants across backend and frontend, see [AGENTS.md](AGENTS.md) and [web/README.md](web/README.md).

### Go backend

```bash
gofmt -l .
go vet ./...
go test -race ./...
cd examples && go test -race ./...
```

### Frontend client (`web/`)

Requires Node.js 22+:

```bash
npm --prefix web run format:check
npm --prefix web run lint
npm --prefix web run build
npm --prefix web test
go generate web/build.go
```
