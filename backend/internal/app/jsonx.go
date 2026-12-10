package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// KV is one key of an ordered JSON object.
type KV struct {
	K string
	V any
}

// OM is a JSON object that keeps key order (like JavaScript objects).
type OM []KV

// Obj builds an ordered object from alternating keys and values.
func Obj(kv ...any) OM {
	o := make(OM, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		o = append(o, KV{kv[i].(string), kv[i+1]})
	}
	return o
}

// Get returns the value of key k (nil when absent).
func (o OM) Get(k string) any {
	for _, kv := range o {
		if kv.K == k {
			return kv.V
		}
	}
	return nil
}

// Set replaces or appends key k.
func (o *OM) Set(k string, v any) {
	for i := range *o {
		if (*o)[i].K == k {
			(*o)[i].V = v
			return
		}
	}
	*o = append(*o, KV{k, v})
}

// Has reports whether key k exists.
func (o OM) Has(k string) bool {
	for _, kv := range o {
		if kv.K == k {
			return true
		}
	}
	return false
}

// Delete removes key k.
func (o *OM) Delete(k string) {
	for i := range *o {
		if (*o)[i].K == k {
			*o = append((*o)[:i], (*o)[i+1:]...)
			return
		}
	}
}

func (o OM) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, kv := range o {
		if _, undef := kv.V.(undefined); undef {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		kb, _ := marshalNoEscape(kv.K)
		b.Write(kb)
		b.WriteByte(':')
		vb, err := marshalNoEscape(kv.V)
		if err != nil {
			return nil, err
		}
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON decodes an object keeping key order; nested objects become OM, numbers json.Number.
func (o *OM) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeOrdered(dec)
	if err != nil {
		return err
	}
	m, ok := v.(OM)
	if !ok {
		return fmt.Errorf("not an object")
	}
	*o = m
	return nil
}

// undefined marks a key omitted from JSON output, like a JavaScript `undefined` value.
type undefined struct{}

// Undefined is the JavaScript undefined value: keys holding it are not serialized.
var Undefined = undefined{}

func decodeOrdered(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := OM{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				v, err := decodeOrdered(dec)
				if err != nil {
					return nil, err
				}
				o.Set(kt.(string), v) // duplicate keys: last wins, like JSON.parse
			}
			_, err := dec.Token()
			return o, err
		case '[':
			a := []any{}
			for dec.More() {
				v, err := decodeOrdered(dec)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			_, err := dec.Token()
			return a, err
		}
	}
	return tok, nil
}

// ParseJSON decodes any JSON value with ordered objects (OM) and json.Number numbers.
func ParseJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeOrdered(dec)
	if err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("unexpected data after JSON value")
	}
	return v, nil
}

// marshalNoEscape is json.Marshal without HTML escaping and without trailing newline (like JSON.stringify).
func marshalNoEscape(v any) ([]byte, error) {
	switch x := v.(type) {
	case float64:
		return []byte(jsNumber(x)), nil
	case time.Time:
		return json.Marshal(isoTime(x))
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// JSONStringify mirrors JSON.stringify(v).
func JSONStringify(v any) string {
	b, err := marshalNoEscape(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

// JSONStringifyIndent mirrors JSON.stringify(v, null, 2).
func JSONStringifyIndent(v any) string {
	b, err := marshalNoEscape(v)
	if err != nil {
		return "null"
	}
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return string(b)
	}
	// json.Indent renders empty containers as "{}"/"[]" like JSON.stringify.
	return out.String()
}

// jsNumber formats a float like JavaScript's Number#toString for common values.
func jsNumber(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// isoTime mirrors Date#toISOString().
func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// nowISO mirrors new Date().toISOString().
func nowISO() string { return isoTime(time.Now()) }

// Truthy mirrors JavaScript truthiness for decoded JSON values.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil, undefined:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0 && !math.IsNaN(f)
	case float64:
		return x != 0 && !math.IsNaN(x)
	case int:
		return x != 0
	case int64:
		return x != 0
	}
	return true // objects and arrays
}

// Str returns v as a string when it is one ("" otherwise).
func Str(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// JSString mirrors String(v) for JSON values.
func JSString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case undefined:
		return "undefined"
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return jsNumber(f)
		}
		return x.String()
	case float64:
		return jsNumber(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				parts[i] = JSString(e)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// JSNumber mirrors Number(v); ok is false for NaN.
func JSNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, !math.IsNaN(x)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, true
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
				if n, err := strconv.ParseInt(s[2:], 16, 64); err == nil {
					return float64(n), true
				}
			}
			return math.NaN(), false
		}
		return f, true
	}
	return math.NaN(), false
}

// ParseIntJS mirrors parseInt(String(v), 10): leading integer digits, NaN otherwise.
func ParseIntJS(v any) (int64, bool) {
	s := strings.TrimSpace(JSString(v))
	end := 0
	if end < len(s) && (s[end] == '-' || s[end] == '+') {
		end++
	}
	start := end
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == start {
		return 0, false
	}
	n, err := strconv.ParseInt(s[:end], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// LooseEq mirrors JavaScript `a == b` for numbers and numeric strings.
func LooseEq(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	fa, okA := JSNumber(a)
	fb, okB := JSNumber(b)
	if _, sa := a.(string); sa {
		if _, sb := b.(string); sb {
			return a.(string) == b.(string)
		}
	}
	return okA && okB && fa == fb
}

// scanRows reads all rows as ordered objects, typed like node-sqlite3 (int64/float64/string/nil).
func scanRows(rows *sql.Rows) ([]OM, error) {
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []OM{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(OM, len(cols))
		for i, c := range cols {
			v := vals[i]
			switch x := v.(type) {
			case []byte:
				v = string(x)
			case time.Time:
				v = isoTime(x)
			}
			row[i] = KV{c, v}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// Int64 converts a DB or JSON value to int64 (0 when not numeric).
func Int64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		f, _ := x.Float64()
		return int64(f)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	case bool:
		if x {
			return 1
		}
	}
	return 0
}
