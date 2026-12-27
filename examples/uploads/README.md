# Uploads example

Demonstrates interactive multi-file uploads with client progress, validation errors, and safe server-side storage.

## Features demonstrated

- Typed `live.NewView[model]` with `s.AllowUploads` accepting up to 3 `image/png` files (max 1 MB each) under the `photos` field
- `live.WithMaxUploadSize` limiting total upload size to 10 MB
- `live.ValidateUploads` on `live-change="validate"` and rendering `.Uploads` progress/error entries
- `live.ConsumeUploads` on `live-submit="save"` with custom error formatting via template function `customError`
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
