package live

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandler(t *testing.T) {
	output := `<html _l00=""><head _l000=""></head><body _l001="" live-rendered="">test</body></html>`

	h := NewHandler()
	h.RenderHandler = func(ctx context.Context, data *RenderContext) (io.Reader, error) {
		return strings.NewReader(output), nil
	}

	e := NewHttpHandler(context.Background(), h)

	req, err := http.NewRequest("GET", "/test", nil)
	if err != nil {
		t.Fatal(err)
	}

	rr := httptest.NewRecorder()
	ctx := httpContext(rr, req)
	e.get(ctx, rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("handler returned wrong status code: got %v want %v", rr.Code, http.StatusOK)
		return
	}
	want := strings.Replace(output, `live-rendered=""`, `live-rendered="" live-socket-id="`+rr.Result().Cookies()[0].Value+`"`, 1)
	if rr.Body.String() != want {
		t.Errorf("handler returned unexpected body: got %v want %v", rr.Body.String(), want)
	}
}

func TestHandlerErrorNoRenderer(t *testing.T) {
	h := NewHandler()

	e := NewHttpHandler(context.Background(), h)

	req, err := http.NewRequest("GET", "/test", nil)
	if err != nil {
		t.Fatal(err)
	}

	rr := httptest.NewRecorder()
	ctx := httpContext(rr, req)
	e.get(ctx, rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("handler returned wrong status code: got %v want %v", rr.Code, http.StatusInternalServerError)
		return
	}
}
