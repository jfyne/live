package live

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func TestSocketHelpersAndEdgeCases(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	e := NewHttpHandler(ctx, staticHandler())
	s := NewSocket(ctx, e, "sock1")

	// Messages channel accessor.
	if s.Messages() != s.msgs {
		t.Error("Messages() returned unexpected channel")
	}

	// PatchURL and Redirect (valid and nil).
	s.PatchURL(url.Values{"page": {"2"}})
	ev := <-s.Messages()
	if ev.T != EventParams || string(ev.Data) != `"page=2"` {
		t.Errorf("PatchURL event = %+v", ev)
	}
	u, _ := url.Parse("/next")
	s.Redirect(u)
	ev = <-s.Messages()
	if ev.T != EventRedirect || string(ev.Data) != `"/next"` {
		t.Errorf("Redirect event = %+v", ev)
	}
	s.Redirect(nil) // no panic, no event

	// Send marshal error and EventConfig error.
	if err := s.Send("bad", make(chan int)); err == nil {
		t.Error("expected marshal error")
	}
	if err := s.Send("bad", nil, func(*Event) error { return errors.New("cfg fail") }); err == nil {
		t.Error("expected EventConfig error")
	}

	// Upload management: AssignUpload replace named vs append unnamed, ClearUpload, ClearUploads.
	s.ClearUpload("missing", &Upload{Name: "a"}) // nil map no panic
	u1 := &Upload{Name: "a.png"}
	u2 := &Upload{Name: "a.png", Size: 5}
	uErr1 := &Upload{Errors: []error{ErrUploadTooManyFiles}}
	uErr2 := &Upload{Errors: []error{ErrUploadNotFound}}
	s.AssignUpload("p", u1)
	s.AssignUpload("p", u2) // replaces u1
	s.AssignUpload("p", uErr1)
	s.AssignUpload("p", uErr2) // kept separate
	if got := s.Uploads()["p"]; len(got) != 3 || got[0].Size != 5 {
		t.Fatalf("unexpected uploads: %+v", got)
	}
	s.ClearUpload("missing", u2)
	s.ClearUpload("p", u2)
	if len(s.Uploads()["p"]) != 2 {
		t.Errorf("expected 2 uploads after clearing u2, got %d", len(s.Uploads()["p"]))
	}
	// Clear unnamed by pointer identity.
	s.ClearUpload("p", uErr1)
	if got := s.Uploads()["p"]; len(got) != 1 || got[0].Errors[0] != ErrUploadNotFound {
		t.Errorf("unexpected remaining upload: %+v", got)
	}
	s.ClearUploads()
	if len(s.Uploads()) != 0 {
		t.Errorf("expected empty uploads after ClearUploads")
	}

	// NewSocketFromRequest: missing, form value, cookie, existing.
	if _, err := NewSocketFromRequest(ctx, e, httptest.NewRequest(http.MethodGet, "/", nil)); err == nil {
		t.Error("expected error when socket id missing")
	}
	formReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(cookieSocketID+"=form-id"))
	formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	fs, err := NewSocketFromRequest(ctx, e, formReq)
	if err != nil || fs.ID() != "form-id" {
		t.Errorf("form socket = (%v, %v), want form-id", fs, err)
	}
	e.AddSocket(s)
	cookieReq := httptest.NewRequest(http.MethodGet, "/", nil)
	cookieReq.AddCookie(&http.Cookie{Name: cookieSocketID, Value: "sock1"})
	existing, err := NewSocketFromRequest(ctx, e, cookieReq)
	if err != nil || existing != s {
		t.Errorf("existing socket = (%v, %v), want s", existing, err)
	}
	queryReq := httptest.NewRequest(http.MethodGet, "/?_psid=query-id", nil)
	qs, err := NewSocketFromRequest(ctx, e, queryReq)
	if err != nil || qs.ID() != "query-id" {
		t.Errorf("query socket = (%v, %v), want query-id", qs, err)
	}

	// takeSocketID nil request / nil URL.
	if takeSocketID(nil) != nil {
		t.Error("expected nil from takeSocketID(nil)")
	}
	rNilURL := &http.Request{}
	if takeSocketID(rNilURL) != rNilURL {
		t.Error("expected unchanged request for nil URL")
	}

	// findBody nil and renderPage without <body>.
	if findBody(nil) != nil {
		t.Error("expected nil from findBody(nil)")
	}
	var buf bytes.Buffer
	noBody := &html.Node{Type: html.ElementNode, Data: "div"}
	if err := renderPage(&buf, noBody, "id"); err != nil {
		t.Errorf("renderPage error: %v", err)
	}
	if buf.String() != "<div></div>" {
		t.Errorf("renderPage = %q, want <div></div>", buf.String())
	}
}

func TestSocketSelfCanceledAndStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	e := NewHttpHandler(ctx, staticHandler())
	s := NewSocket(ctx, e, "self-sock")

	// Canceled caller context returns ctx.Err() without blocking.
	reqCtx, reqCancel := context.WithCancel(context.Background())
	reqCancel()
	if err := s.Self(reqCtx, "ev", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Self with canceled ctx = %v, want context.Canceled", err)
	}

	// Stopped socket returns ErrNoSocket.
	cancel()
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
		t.Fatal("socket did not stop")
	}
	if err := s.Self(context.Background(), "ev", nil); !errors.Is(err, ErrNoSocket) {
		t.Errorf("Self on stopped socket = %v, want ErrNoSocket", err)
	}
}
