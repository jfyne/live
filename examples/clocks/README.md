# World Clocks example

Runnable application showcasing Live's typed `page` component API by wiring `page.WithRoot` to the reusable [`components`](../components) package.

## Features demonstrated

- Mounting a typed root component tree with `page.WithRoot`
- Rendering nested `html/template` clocks inside a `gomponents` root component with `rc.Node`
- Dynamically adding and removing independent ticking clock components with automatic goroutine cleanup

## Run

From `examples/`:

```bash
go run ./clocks
```

Then open `http://localhost:8080` and enter an IANA timezone such as `Europe/London` or `America/New_York`.

## Tests

Component unit and integration tests live in [`components`](../components):

```bash
go test -race ./components
```
