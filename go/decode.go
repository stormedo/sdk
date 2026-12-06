package stormedo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// reader validates response JSON field by field and keeps the first failure,
// so mapping code can read every field without checking an error each time.
type reader struct {
	err error
}

func (r *reader) fail(path, problem string) {
	if r.err == nil {
		r.err = errors.New(path + ": " + problem)
	}
}

type object struct {
	r    *reader
	path string
	m    map[string]json.RawMessage
}

func (r *reader) object(raw json.RawMessage, path string) object {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		r.fail(path, "expected an object")
	}
	return object{r: r, path: path, m: m}
}

func (r *reader) array(raw json.RawMessage, path string) []json.RawMessage {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || items == nil {
		r.fail(path, "expected an array")
	}
	return items
}

func objects[T any](r *reader, raw json.RawMessage, path string, parse func(object) T) []T {
	items := r.array(raw, path)
	result := make([]T, 0, len(items))
	for i, item := range items {
		result = append(result, parse(r.object(item, fmt.Sprintf("%s[%d]", path, i))))
	}
	return result
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func (o object) key(name string) string {
	return o.path + "." + name
}

func (o object) get(name string) json.RawMessage {
	raw, ok := o.m[name]
	if !ok {
		o.r.fail(o.key(name), "missing")
		return nil
	}
	return raw
}

func (o object) present(name string) bool {
	raw, ok := o.m[name]
	if !ok {
		o.r.fail(o.key(name), "missing")
	}
	return ok && !isNull(raw)
}

func decodeValue[T any](o object, name, problem string) T {
	var value T
	raw := o.get(name)
	if raw == nil {
		return value
	}
	if isNull(raw) || json.Unmarshal(raw, &value) != nil {
		o.r.fail(o.key(name), problem)
	}
	return value
}

func optional[T any](o object, name string, read func(object, string) T) *T {
	if !o.present(name) {
		return nil
	}
	value := read(o, name)
	return &value
}

func (o object) str(name string) string {
	return decodeValue[string](o, name, "expected a string")
}

func (o object) integer(name string) int {
	return decodeValue[int](o, name, "expected an integer")
}

func (o object) boolean(name string) bool {
	return decodeValue[bool](o, name, "expected a boolean")
}

func (o object) strings(name string) map[string]string {
	raw := decodeValue[map[string]json.RawMessage](o, name, "expected an object of strings")
	values := make(map[string]string, len(raw))
	for key, value := range raw {
		text, ok := jsonString(value)
		if !ok {
			o.r.fail(o.key(name)+"."+key, "expected a string")
		}
		values[key] = text
	}
	return values
}

func (o object) time(name string) time.Time {
	text := o.str(name)
	if o.r.err != nil {
		return time.Time{}
	}
	value, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		o.r.fail(o.key(name), "expected an RFC 3339 timestamp")
	}
	return value
}

func (o object) optStr(name string) *string {
	return optional(o, name, object.str)
}

func (o object) optInt(name string) *int {
	return optional(o, name, object.integer)
}

func (o object) optTime(name string) *time.Time {
	return optional(o, name, object.time)
}

func optEnum[T ~string](value *string) *T {
	if value == nil {
		return nil
	}
	converted := T(*value)
	return &converted
}
