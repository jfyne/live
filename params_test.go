package live

import (
	"net/http"
	"net/url"
	"testing"
)

func TestParamString(t *testing.T) {
	p := Params{"test": "output"}
	out := p.String("test")
	if out != "output" {
		t.Error("unexpected output of ParamString", out)
	}

	empty := p.String("nokey")
	if empty != "" {
		t.Error("unexpected output of ParamString", empty)
	}
}

func TestParamCheckbox(t *testing.T) {
	p := Params{"test": "on"}
	state := p.Checkbox("test")
	if state != true {
		t.Error("unexpected output of ParamCheckbox", state)
	}
	p["test"] = "noton"
	state = p.Checkbox("test")
	if state != false {
		t.Error("unexpected output of ParamCheckbox", state)
	}
	state = p.Checkbox("nottest")
	if state != false {
		t.Error("unexpected output of ParamCheckbox", state)
	}
}

func TestParamInt(t *testing.T) {
	var out int

	p := Params{"test": 1}
	out = p.Int("test")
	if out != 1 {
		t.Error("unexpected output of ParamInt", out)
	}
	p["test"] = "1"
	out = p.Int("test")
	if out != 1 {
		t.Error("unexpected output of ParamInt", out)
	}
	p["test"] = "aaa"
	out = p.Int("test")
	if out != 0 {
		t.Error("unexpected output of ParamInt", out)
	}
	p["test"] = 1
	out = p.Int("nottest")
	if out != 0 {
		t.Error("unexpected output of ParamInt", out)
	}
}

func TestParamFloat32(t *testing.T) {
	var out float32

	p := Params{"test": 1.0}
	out = p.Float32("test")
	if out != 1.0 {
		t.Error("unexpected output of ParamFloat32", out)
	}
	p["test"] = "1.0"
	out = p.Float32("test")
	if out != 1.0 {
		t.Error("unexpected output of ParamFloat32", out)
	}
	p["test"] = "aaa"
	out = p.Float32("test")
	if out != 0.0 {
		t.Error("unexpected output of ParamFloat32", out)
	}
	p["test"] = 1.0
	out = p.Float32("nottest")
	if out != 0.0 {
		t.Error("unexpected output of ParamFloat32", out)
	}
}

func TestParamsFromRequest(t *testing.T) {
	var err error
	r := &http.Request{}
	r.URL, err = url.Parse("http://example.com?one=1&two=2&three=3&three=4")
	if err != nil {
		t.Fatal(err)
	}
	params := NewParamsFromRequest(r)
	var out int
	out = params.Int("one")
	if out != 1 {
		t.Error("did not get expected params", params)
	}
	out = params.Int("two")
	if out != 2 {
		t.Error("did not get expected params", params)
	}

	sliceout, ok := params["three"].([]string)
	if !ok {
		t.Error("did not get expected params", params)
	}
	if len(sliceout) != 2 {
		t.Error("did not get expected params", params)
	}
	if len(NewParamsFromRequest(nil)) != 0 {
		t.Error("expected empty params for nil request")
	}
	if len(NewParamsFromRequest(&http.Request{})) != 0 {
		t.Error("expected empty params for nil URL")
	}
}

func TestParamTypeConversions(t *testing.T) {
	p := Params{
		"nonStr": 123,
		"i32":    int32(32),
		"i64":    int64(64),
		"f32":    float32(3.5),
		"f64":    float64(7.9),
		"bad":    true,
		"badStr": "nope",
		"numStr": "42",
		"intVal": 9,
	}
	if got := p.String("nonStr"); got != "" {
		t.Errorf("String(nonStr) = %q, want empty", got)
	}
	if got := p.Checkbox("nonStr"); got {
		t.Error("Checkbox(nonStr) = true, want false")
	}
	if got := p.Int("i32"); got != 32 {
		t.Errorf("Int(i32) = %d, want 32", got)
	}
	if got := p.Int("i64"); got != 64 {
		t.Errorf("Int(i64) = %d, want 64", got)
	}
	if got := p.Int("f32"); got != 3 {
		t.Errorf("Int(f32) = %d, want 3", got)
	}
	if got := p.Int("f64"); got != 7 {
		t.Errorf("Int(f64) = %d, want 7", got)
	}
	if got := p.Int("bad"); got != 0 {
		t.Errorf("Int(bad) = %d, want 0", got)
	}
	if got := mapInt64(p, "missing"); got != 0 {
		t.Errorf("mapInt64(missing) = %d, want 0", got)
	}
	if got := mapInt64(p, "i64"); got != 64 {
		t.Errorf("mapInt64(i64) = %d, want 64", got)
	}
	if got := mapInt64(p, "intVal"); got != 9 {
		t.Errorf("mapInt64(intVal) = %d, want 9", got)
	}
	if got := mapInt64(p, "i32"); got != 32 {
		t.Errorf("mapInt64(i32) = %d, want 32", got)
	}
	if got := mapInt64(p, "numStr"); got != 42 {
		t.Errorf("mapInt64(numStr) = %d, want 42", got)
	}
	if got := mapInt64(p, "badStr"); got != 0 {
		t.Errorf("mapInt64(badStr) = %d, want 0", got)
	}
	if got := mapInt64(p, "f32"); got != 3 {
		t.Errorf("mapInt64(f32) = %d, want 3", got)
	}
	if got := mapInt64(p, "f64"); got != 7 {
		t.Errorf("mapInt64(f64) = %d, want 7", got)
	}
	if got := mapInt64(p, "bad"); got != 0 {
		t.Errorf("mapInt64(bad) = %d, want 0", got)
	}
	if got := p.Float32("f32"); got != 3.5 {
		t.Errorf("Float32(f32) = %v, want 3.5", got)
	}
	if got := p.Float32("intVal"); got != 9 {
		t.Errorf("Float32(intVal) = %v, want 9", got)
	}
	if got := p.Float32("bad"); got != 0 {
		t.Errorf("Float32(bad) = %v, want 0", got)
	}
}
