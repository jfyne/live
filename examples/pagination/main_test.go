package main

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

var socketIDPattern = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

func TestGetPageOfItems(t *testing.T) {
	items := newItems(12)
	tests := []struct {
		name string
		page int
		want []string
	}{
		{"negative", -1, nil},
		{"first", 0, items[0:5]},
		{"middle", 1, items[5:10]},
		{"partial last", 2, items[10:12]},
		{"out of bounds", 3, nil},
		{"overflow max int", math.MaxInt, nil},
		{"overflow huge page", 1844674407370955162, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := getPageOfItems(items, tc.page)
			if !slices.Equal(got, tc.want) {
				t.Errorf("getPageOfItems(%d) = %v, want %v", tc.page, got, tc.want)
			}
		})
	}
}

func TestListPaginationBounds(t *testing.T) {
	tests := []struct {
		name     string
		l        list
		wantNext bool
		wantPage int
	}{
		{"first", list{Page: 0, TotalPages: 5}, true, 1},
		{"last", list{Page: 4, TotalPages: 5}, false, 4},
		{"empty", list{Page: 0, TotalPages: 0}, false, 0},
		{"negative", list{Page: -1, TotalPages: 5}, false, 4},
		{"max int", list{Page: math.MaxInt, TotalPages: 5}, false, 4},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.l.HasNext(); got != tc.wantNext {
				t.Errorf("HasNext() = %v, want %v", got, tc.wantNext)
			}
			if got := tc.l.NextPage(); got != tc.wantPage {
				t.Errorf("NextPage() = %d, want %d", got, tc.wantPage)
			}
		})
	}
}

func TestPaginationGetAndPatchURL(t *testing.T) {
	ctx := t.Context()

	mux, err := newMux(ctx)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "?page=2")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), "Showing page 2") || !strings.Contains(string(body), "This is item 10") {
		t.Fatalf("unexpected page 2 body: %s", body)
	}
	m := socketIDPattern.FindStringSubmatch(string(body))
	if m == nil {
		t.Fatalf("missing live-socket-id in %s", body)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?page=2&_psid=" + m[1]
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

	payload, _ := json.Marshal(map[string]int{"page": 3})
	msg, _ := json.Marshal(live.Event{T: nextPage, ID: 1, Data: payload})
	if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
		t.Fatal(err)
	}

	gotParams := ""
	for {
		ev := readEvent()
		if ev.T == live.EventParams {
			if err := json.Unmarshal(ev.Data, &gotParams); err != nil {
				t.Fatal(err)
			}
		}
		if ev.T == live.EventAck && ev.ID == 1 {
			break
		}
	}
	if gotParams != "page=3" {
		t.Errorf("params event = %q, want %q", gotParams, "page=3")
	}
}
