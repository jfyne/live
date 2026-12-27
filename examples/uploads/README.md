# Uploads example

Demonstrates interactive multi-file uploads over the page's websocket, with progress, validation errors, and safe server-side storage.

## Features demonstrated

- Typed `live.NewView[model]` with `s.AllowUploads` accepting up to 3 `image/png` files (max 1 MB each) under the `photos` field
- `live.WithMaxUploadSize` limiting the bytes one socket can have staged at once to 10 MB
- `live.ValidateUploads` on `live-change="validate"` and rendering `.Uploads` progress/error entries
- Files sent over the websocket in acknowledged chunks when the form is submitted, with `.Uploads` progress rendered as they arrive and the content type checked against `Accept`
- `live.ConsumeUploads` on `live-submit="save"` with custom error formatting via template function `customError`; staged files are removed once consumed, or when the page disconnects
- Disabling the submit button until valid files are selected
- Safe temp-directory persistence using `safeFilename` and `os.OpenRoot`, served from `/static/` and cleaned up on exit

## Run

From `examples/`:

```bash
go run ./uploads
```

Then open `http://localhost:8080` and select up to three `.png` files under 1 MB each.

## Tests

From `examples/`:

```bash
go test -race ./uploads
```
