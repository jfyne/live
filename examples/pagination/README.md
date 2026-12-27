# Pagination example

Demonstrates URL-driven zero-based pagination over 100 items (5 per page) using both client-side and server-side URL patching.

## Features demonstrated

- Typed `live.NewView[list]` with `v.HandleParams` running on initial mount and whenever query parameters change
- Client-side navigation with `<a live-patch href="?page=...">`
- Server-side navigation with `s.PatchURL(url.Values)` triggered from `live-click="next-page"` and `live-value-page`
- Bounds-safe pagination helpers (`HasPrev`, `HasNext`, `PrevPage`, `NextPage`) and negative/out-of-range page handling

## Run

From `examples/`:

```bash
go run ./pagination
```

Then open `http://localhost:8080`.

## Tests

From `examples/`:

```bash
go test -race ./pagination
```
