package jotaro

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"testing"
)

func newResp(code int, body string) *Response {
	return &Response{Code: code, Header: http.Header{"X-A": {"b"}}, Body: []byte(body)}
}

func TestExpectHelpers(t *testing.T) {
	r := newResp(201, `{"data":{"items":[{"id":"x1"},{"id":"x2"}],"n":3}}`)
	ok := []error{
		r.ExpectStatusIn(200, 201),
		r.ExpectHeader("X-A", "b"),
		r.ExpectBodyContains("x2"),
		r.ExpectJSON("data.items.1.id", "x2"),
		r.ExpectJSON("data.n", 3),
	}
	for i, err := range ok {
		if err != nil {
			t.Errorf("case %d: unexpected error %v", i, err)
		}
	}
	bad := []error{
		r.ExpectStatusIn(200),
		r.ExpectHeader("X-A", "c"),
		r.ExpectBodyContains("zzz"),
		r.ExpectJSON("data.items.0.id", "x2"),
		r.ExpectJSON("data.missing", 1),
		r.ExpectJSON("data.items.9", 1),
		newResp(200, "not json").ExpectJSON("a", 1),
	}
	for i, err := range bad {
		var ee *ExpectError
		if !errors.As(err, &ee) {
			t.Errorf("case %d: want *ExpectError, got %v", i, err)
		}
	}
}

func TestJSONExtract(t *testing.T) {
	r := newResp(200, `{"data":{"items":[{"id":"x1"}]}}`)
	v, err := r.JSON("data.items.0.id")
	if err != nil || v != "x1" {
		t.Fatalf("got %v, %v", v, err)
	}
	if _, err := r.JSON("data.items.a"); err == nil {
		t.Fatal("want error for non-numeric index")
	}
}

func TestExpectJSONExactNumbers(t *testing.T) {
	type pair struct {
		Z int `json:"z"`
		A int `json:"a"`
	}
	r := newResp(200, `{"id":9007199254740993,"three":3.0,"big":1e400,"zero":-0,"f":0.10,"obj":{"a":1,"z":2},"list":[10,"10"]}`)
	ok := map[string]error{
		"large int":    r.ExpectJSON("id", int64(9007199254740993)),
		"json.Number":  r.ExpectJSON("id", json.Number("9007199254740993")),
		"3.0 == 3":     r.ExpectJSON("three", 3),
		"beyond float": r.ExpectJSON("big", json.Number("10e399")),
		"-0 == 0":      r.ExpectJSON("zero", 0),
		"fraction":     r.ExpectJSON("f", 0.1),
		"struct order": r.ExpectJSON("obj", pair{Z: 2, A: 1}),
		"nested":       r.ExpectJSON("list", []any{10.0, "10"}),
	}
	for name, err := range ok {
		if err != nil {
			t.Errorf("%s: unexpected error %v", name, err)
		}
	}
	bad := map[string]error{
		"neighbor":         r.ExpectJSON("id", int64(9007199254740992)),
		"float64 rounding": r.ExpectJSON("id", float64(9007199254740993)),
		"number vs string": r.ExpectJSON("three", "3"),
		"fraction":         r.ExpectJSON("three", 3.5),
	}
	for name, err := range bad {
		var ee *ExpectError
		if !errors.As(err, &ee) {
			t.Errorf("%s: want *ExpectError, got %v", name, err)
		}
	}
	want := `jotaro: unexpected JSON at "id" (want 9007199254740992, got 9007199254740993)`
	if got := bad["neighbor"].Error(); got != want {
		t.Errorf("message = %s, want %s", got, want)
	}
}

func TestJSONString(t *testing.T) {
	r := newResp(200, `{"id":9007199254740993,"small":1234567,"s":"abc","b":true,"n":null,"o":{}}`)
	for path, want := range map[string]string{"id": "9007199254740993", "small": "1234567", "s": "abc"} {
		if got, err := r.JSONString(path); err != nil || got != want {
			t.Errorf("JSONString(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
	for _, path := range []string{"b", "n", "o", "missing", "s.x"} {
		if got, err := r.JSONString(path); err == nil {
			t.Errorf("JSONString(%q) = %q, want an error", path, got)
		}
	}
	for _, body := range []string{"not json", `{"a":1} trailing`, ""} {
		if _, err := newResp(200, body).JSONString("a"); err == nil {
			t.Errorf("body %q: want an error", body)
		}
	}
}

func TestJSONInt(t *testing.T) {
	ok := map[string]int64{
		"9007199254740993":     9007199254740993,
		"9223372036854775807":  math.MaxInt64,
		"-9223372036854775808": math.MinInt64,
		"3.0":                  3,
		"1.5e1":                15,
		"1200e-2":              12,
		"0e999999999999999999": 0,
	}
	for body, want := range ok {
		if got, err := newResp(200, body).JSONInt(""); err != nil || got != want {
			t.Errorf("JSONInt(%s) = %d, %v; want %d", body, got, err, want)
		}
	}
	bad := []string{
		"3.5", "1e-1", "9223372036854775808", "1e19", "1e999999999999999999",
		"1e-999999999999999999", `"3"`, "true", "null",
	}
	for _, body := range bad {
		if got, err := newResp(200, body).JSONInt(""); err == nil {
			t.Errorf("JSONInt(%s) = %d, want an error", body, got)
		}
	}
}
