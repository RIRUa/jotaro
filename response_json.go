package jotaro

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// JSON extracts the value at path from the JSON body.
// path is dot-separated; object keys are looked up by name and array
// elements by index, e.g. "data.items.0.id". An empty path returns the whole body.
// Numbers come back as float64, as with encoding/json, so integers above 2^53
// (for example snowflake IDs) are rounded. Use JSONString or JSONInt to read them exactly.
func (r *Response) JSON(path string) (any, error) {
	return r.lookupJSON(path, false)
}

// JSONString returns the string or number at path as a string, e.g. to build the next request.
// A string is returned as its value, and a number exactly as it is written in the response,
// without rounding or conversion to exponent notation. Any other value is an error.
// path is the same as for JSON.
func (r *Response) JSONString(path string) (string, error) {
	v, err := r.lookupJSON(path, true)
	if err != nil {
		return "", err
	}
	switch v := v.(type) {
	case string:
		return v, nil
	case json.Number:
		return v.String(), nil
	}
	return "", fmt.Errorf("jotaro: JSON path %q: want a string or a number, got %s", path, jsonKind(v))
}

// JSONInt returns the integer at path without rounding.
// Any form of a whole number is accepted (3, 3.0 and 3e0 are the same). A fraction,
// a number outside the range of int64 and a value that is not a number (including a
// numeric string; read that with JSONString) are errors. path is the same as for JSON.
func (r *Response) JSONInt(path string) (int64, error) {
	v, err := r.lookupJSON(path, true)
	if err != nil {
		return 0, err
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("jotaro: JSON path %q: want a number, got %s", path, jsonKind(v))
	}
	i, err := jsonInt(n)
	if err != nil {
		return 0, fmt.Errorf("jotaro: JSON path %q: %s %w", path, n, err)
	}
	return i, nil
}

// ExpectJSON checks that the value at path in the JSON body equals want.
// Both sides are compared in their JSON form, so ExpectJSON("n", 3) matches {"n": 3}.
// Numbers are compared by their exact decimal value (3, 3.0 and 3e0 are equal),
// so large integers are not rounded. The order of object keys does not matter.
func (r *Response) ExpectJSON(path string, want any) error {
	got, err := r.lookupJSON(path, true)
	if err != nil {
		if r.err != nil {
			return err
		}
		return &ExpectError{Got: r.Code, Detail: err.Error()[len("jotaro: "):]}
	}
	w, err := json.Marshal(want)
	if err != nil {
		return fmt.Errorf("jotaro: ExpectJSON want is not JSON-encodable: %w", err)
	}
	wantValue, err := decodeExact(w)
	if err != nil {
		return fmt.Errorf("jotaro: ExpectJSON want is not JSON-encodable: %w", err)
	}
	// Marshal cannot fail for values that were just decoded from JSON.
	cg, _ := json.Marshal(canonicalJSON(got))
	cw, _ := json.Marshal(canonicalJSON(wantValue))
	if !bytes.Equal(cg, cw) {
		// Report the numbers as they were written, not in the canonical form.
		g, _ := json.Marshal(got)
		return &ExpectError{Got: r.Code, Detail: fmt.Sprintf("unexpected JSON at %q (want %s, got %s)", path, w, g)}
	}
	return nil
}

// lookupJSON decodes the body and walks to path.
// With exact set, numbers are json.Number instead of float64.
func (r *Response) lookupJSON(path string, exact bool) (any, error) {
	if r.err != nil {
		return nil, r.err
	}
	var v any
	var err error
	// An invalid body goes through json.Unmarshal as well, for its error message.
	if exact && json.Valid(r.Body) {
		v, err = decodeExact(r.Body)
	} else {
		err = json.Unmarshal(r.Body, &v)
	}
	if err != nil {
		return nil, fmt.Errorf("jotaro: failed to decode response (status %d): %w", r.Code, err)
	}
	if path == "" {
		return v, nil
	}
	for _, key := range strings.Split(path, ".") {
		switch cur := v.(type) {
		case map[string]any:
			next, ok := cur[key]
			if !ok {
				return nil, fmt.Errorf("jotaro: JSON path %q: key %q not found", path, key)
			}
			v = next
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(cur) {
				return nil, fmt.Errorf("jotaro: JSON path %q: bad index %q (len %d)", path, key, len(cur))
			}
			v = cur[i]
		default:
			return nil, fmt.Errorf("jotaro: JSON path %q: cannot descend into %s at %q", path, jsonKind(v), key)
		}
	}
	return v, nil
}
