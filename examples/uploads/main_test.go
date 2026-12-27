package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

func TestSafeFilename(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"plain", "photo.png", "photo.png", false},
		{"uppercase ext", "photo.PNG", "photo.png", false},
		{"html ext replaced", "x.html", "x.png", false},
		{"no ext", "photo", "photo.png", false},
		{"ext only", ".html", "", true},
		{"unix traversal", "../../evil.png", "evil.png", false},
		{"windows traversal", `..\..\evil.png`, "evil.png", false},
		{"dot", ".", "", true},
		{"dotdot", "..", "", true},
		{"empty", "", "", true},
		{"slash only", "/", "", true},
		{"backslash only", "\\", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := safeFilename(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Errorf("safeFilename(%q) = %q, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("safeFilename(%q) unexpected error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("safeFilename(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCustomError(t *testing.T) {
	u := &live.Upload{Name: "pic.png"}
	if got := customError(u, live.ErrUploadTooLarge); !strings.Contains(got, "pic.png") || !strings.Contains(got, "custom too large") {
		t.Errorf("got %q", got)
	}
	if got := customError(u, live.ErrUploadTooManyFiles); !strings.Contains(got, "custom too many files") {
		t.Errorf("got %q", got)
	}
	if got := customError(&live.Upload{}, errors.New("boom")); got != "boom" {
		t.Errorf("got %q, want boom", got)
	}
	// An error that names the file already does not name it twice.
	named := fmt.Errorf("pic.png: %w", live.ErrUploadNotAccepted)
	if got := customError(u, named); got != "pic.png - upload not accepted" {
		t.Errorf("got %q, want the file named once", got)
	}
}

// TestUploadsOverWebsocket drives the upload protocol the browser client
// speaks: a start event, binary chunks prefixed with the file's ref, then the
// form's submit event.
func TestUploadsOverWebsocket(t *testing.T) {
	staticPath := t.TempDir()
	mux, err := newMux(t.Context(), staticPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+"?_psid=ws-upload", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(-1)

	readEvent := func() live.Event {
		t.Helper()
		rctx, rcancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer rcancel()
		_, b, err := conn.Read(rctx)
		if err != nil {
			t.Fatal(err)
		}
		var ev live.Event
		if err := json.Unmarshal(b, &ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	send := func(typ string, id int, data any) {
		t.Helper()
		d, _ := json.Marshal(data)
		msg, _ := json.Marshal(live.Event{T: typ, ID: id, Data: d})
		if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
			t.Fatal(err)
		}
	}
	type reply struct {
		Ref   uint32 `json:"ref"`
		Bytes int64  `json:"bytes"`
		Done  bool   `json:"done"`
		Error string `json:"error"`
	}
	readReply := func() reply {
		t.Helper()
		for {
			ev := readEvent()
			if ev.T == "live:upload" {
				var r reply
				if err := json.Unmarshal(ev.Data, &r); err != nil {
					t.Fatal(err)
				}
				return r
			}
		}
	}

	connect := readEvent()
	var cd struct {
		Uploads struct {
			Chunk int `json:"chunk"`
		} `json:"uploads"`
	}
	if err := json.Unmarshal(connect.Data, &cd); err != nil || cd.Uploads.Chunk <= 0 {
		t.Fatalf("connect data %s does not offer uploads", connect.Data)
	}

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 300, 300))); err != nil {
		t.Fatal(err)
	}
	photo := pngBuf.Bytes()

	send("live:upload", 0, map[string]any{"op": "start", "files": []map[string]any{
		{"ref": 1, "field": "photos", "name": "../../ws.png", "size": len(photo), "type": "image/png"},
	}})
	for off := 0; off < len(photo); off += cd.Uploads.Chunk {
		end := min(off+cd.Uploads.Chunk, len(photo))
		frame := make([]byte, 4+end-off)
		binary.BigEndian.PutUint32(frame, 1)
		copy(frame[4:], photo[off:end])
		if err := conn.Write(t.Context(), websocket.MessageBinary, frame); err != nil {
			t.Fatal(err)
		}
		r := readReply()
		if r.Error != "" {
			t.Fatalf("upload refused: %s", r.Error)
		}
		if end == len(photo) && !r.Done {
			t.Fatalf("last reply %+v, want done", r)
		}
	}

	send(save, 1, map[string]any{})
	var html strings.Builder
	for {
		ev := readEvent()
		if ev.T == live.EventPatch {
			var patches []live.Patch
			if err := json.Unmarshal(ev.Data, &patches); err != nil {
				t.Fatal(err)
			}
			for _, p := range patches {
				html.WriteString(p.HTML)
			}
		}
		if ev.T == live.EventAck && ev.ID == 1 {
			break
		}
	}
	if !strings.Contains(html.String(), `/static/ws.png`) {
		t.Errorf("save patch = %q, want /static/ws.png", html.String())
	}
	got, err := os.ReadFile(filepath.Join(staticPath, "ws.png"))
	if err != nil {
		t.Fatalf("expected sanitized upload inside staticPath: %v", err)
	}
	if !bytes.Equal(got, photo) {
		t.Fatal("stored file does not match the upload")
	}
}
