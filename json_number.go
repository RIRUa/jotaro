package jotaro

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

var (
	errNotWhole   = errors.New("is not a whole number")
	errOutOfInt64 = errors.New("is out of the range of int64")
)

// maxExponent bounds the exponents that are normalized, so that adding the number
// of digits to one cannot overflow an int.
const maxExponent = 1 << 30

// decodeExact decodes data, which must be valid JSON, keeping numbers as json.Number.
func decodeExact(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

// jsonKind names the type of a decoded JSON value for error messages.
// A json.Number is called float64, as JSON returns it.
func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "<nil>"
	case bool:
		return "bool"
	case string:
		return "string"
	case float64, json.Number:
		return "float64"
	case []any:
		return "[]interface {}"
	default:
		return "map[string]interface {}"
	}
}

// decimal splits a JSON number into sign * digits * 10^exp, where digits has no
// leading or trailing zeros and is empty for zero. It works on the text, so a huge
// exponent costs nothing. ok is false when the exponent is too large to normalize.
func decimal(n json.Number) (sign, digits string, exp int, ok bool) {
	s := n.String()
	if rest, neg := strings.CutPrefix(s, "-"); neg {
		sign, s = "-", rest
	}
	mantissa, expText := s, ""
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mantissa, expText = s[:i], s[i+1:]
	}
	whole, frac, _ := strings.Cut(mantissa, ".")
	all := strings.TrimLeft(whole+frac, "0")
	if all == "" {
		return "", "", 0, true // 0, -0 and 0e99 are the same value
	}
	if expText != "" {
		e, err := strconv.Atoi(expText)
		if err != nil || e > maxExponent || e < -maxExponent {
			return "", "", 0, false
		}
		exp = e
	}
	digits = strings.TrimRight(all, "0")
	exp += len(all) - len(digits) - len(frac)
	return sign, digits, exp, true
}

// canonicalJSON returns a copy of a value from decodeExact in which equal numbers
// are written the same way, so that the marshaled forms can be compared.
func canonicalJSON(v any) any {
	switch v := v.(type) {
	case json.Number:
		sign, digits, exp, ok := decimal(v)
		switch {
		case !ok:
			return v // compared as written
		case digits == "":
			return json.Number("0")
		}
		return json.Number(sign + digits + "e" + strconv.Itoa(exp))
	case map[string]any:
		m := make(map[string]any, len(v))
		for k, e := range v {
			m[k] = canonicalJSON(e)
		}
		return m
	case []any:
		a := make([]any, len(v))
		for i, e := range v {
			a[i] = canonicalJSON(e)
		}
		return a
	}
	return v
}

// jsonInt converts a JSON number to an int64 without going through float64.
func jsonInt(n json.Number) (int64, error) {
	sign, digits, exp, ok := decimal(n)
	switch {
	case !ok && strings.Contains(strings.ToLower(n.String()), "e-"):
		return 0, errNotWhole
	case !ok:
		return 0, errOutOfInt64
	case digits == "":
		return 0, nil
	case exp < 0:
		return 0, errNotWhole
	case exp > 19-len(digits): // int64 has at most 19 digits
		return 0, errOutOfInt64
	}
	i, err := strconv.ParseInt(sign+digits+strings.Repeat("0", exp), 10, 64)
	if err != nil {
		return 0, errOutOfInt64
	}
	return i, nil
}
