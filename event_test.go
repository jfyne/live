package live

import (
	"testing"
)

func TestEventParams(t *testing.T) {
	e := Event{}
	p, err := e.Params()
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if len(p) != 0 {
		t.Fatal("expected zero length map, got", p)
	}

	e.Data = []byte("wrong")
	_, err = e.Params()
	if err != ErrMessageMalformed {
		t.Error("expected ErrMessageMalformed, got", err)
	}

	e.Data = []byte{}
	p, err = e.Params()
	if err != nil || p == nil || len(p) != 0 {
		t.Errorf("empty data Params() = (%v, %v), want empty non-nil map", p, err)
	}

	e.Data = []byte("null")
	p, err = e.Params()
	if err != nil || p == nil || len(p) != 0 {
		t.Errorf("null data Params() = (%v, %v), want empty non-nil map", p, err)
	}

	e.Data = []byte(`{"a":"b"}`)
	p, err = e.Params()
	if err != nil || p.String("a") != "b" {
		t.Errorf("valid Params() = (%v, %v)", p, err)
	}
}
