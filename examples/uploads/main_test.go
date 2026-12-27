package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

var socketIDPattern = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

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
}

func TestUploadsEndToEnd(t *testing.T) {
	ctx := t.Context()

	staticPath := t.TempDir()
	mux, err := newMux(ctx, staticPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	m := socketIDPattern.FindStringSubmatch(string(body))
	if m == nil {
		t.Fatalf("missing live-socket-id in %s", body)
	}
	sockID := m[1]

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?_psid=" + sockID
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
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

	if ev := readEvent(); ev.T != live.EventConnect {
		t.Fatalf("first event = %q, want %q", ev.T, live.EventConnect)
	}

	// Ensure mount has completed before POSTing the file.
	valPayload, _ := json.Marshal(map[string]any{})
	valMsg, _ := json.Marshal(live.Event{T: validate, ID: 1, Data: valPayload})
	if err := conn.Write(t.Context(), websocket.MessageText, valMsg); err != nil {
		t.Fatal(err)
	}
	for {
		ev := readEvent()
		if ev.T == live.EventAck && ev.ID == 1 {
			break
		}
	}

	// Build a valid 1x1 PNG multipart upload.
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	if err := mw.WriteField("_psid", sockID); err != nil {
		t.Fatal(err)
	}
	part, err := mw.CreateFormFile("photos", "../../dot.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(pngBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodPost, srv.URL+"?_psid="+sockID, &mpBuf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	postResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200", postResp.StatusCode)
	}

	// Trigger save event to consume the staged upload.
	saveMsg, _ := json.Marshal(live.Event{T: save, ID: 2})
	if err := conn.Write(t.Context(), websocket.MessageText, saveMsg); err != nil {
		t.Fatal(err)
	}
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
		if ev.T == live.EventAck && ev.ID == 2 {
			break
		}
	}

	if !strings.Contains(html.String(), `/static/dot.png`) {
		t.Errorf("save patch = %q, want /static/dot.png", html.String())
	}
	if _, err := os.Stat(filepath.Join(staticPath, "dot.png")); err != nil {
		t.Errorf("expected sanitized upload inside staticPath: %v", err)
	}
}
