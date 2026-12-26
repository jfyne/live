# World Clocks example

Runnable application showcasing Live's `page` component API by wiring `page.WithComponentMount` and `page.WithComponentRenderer` to the reusable [`components`](../components) package.

## Features demonstrated

- Mounting a root page component with `page.WithComponentMount`
- Rendering component trees with `page.WithComponentRenderer`
- Dynamically adding independent ticking clock components by timezone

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
