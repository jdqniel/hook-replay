package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// SetHeaders applies "Name: value" overrides to h. Each named header is
// replaced; repeating a name sends several values, and an empty value removes
// the header.
func SetHeaders(h http.Header, overrides []string) error {
	replaced := map[string]bool{}
	for _, o := range overrides {
		name, value, ok := strings.Cut(o, ":")
		name = http.CanonicalHeaderKey(strings.TrimSpace(name))
		if !ok || name == "" {
			return fmt.Errorf("header %q is not in Name:value form", o)
		}
		if !replaced[name] {
			h.Del(name)
			replaced[name] = true
		}
		if value = strings.TrimSpace(value); value != "" {
			h.Add(name, value)
		}
	}
	return nil
}

// SetJSON applies "path=value" overrides to a JSON body and re-encodes it.
// Paths are dotted ("data.object.id", "items.0.sku"). Values are parsed as
// JSON when possible and used as strings otherwise.
func SetJSON(body []byte, overrides []string) ([]byte, error) {
	doc, err := DecodeJSON(body)
	if err != nil {
		return nil, fmt.Errorf("recorded body is not JSON: %w", err)
	}
	for _, o := range overrides {
		path, raw, ok := strings.Cut(o, "=")
		if !ok || path == "" {
			return nil, fmt.Errorf("%q is not in key=value form", o)
		}
		value, err := DecodeJSON([]byte(raw))
		if err != nil {
			value = raw
		}
		if doc, err = set(doc, strings.Split(path, "."), value); err != nil {
			return nil, fmt.Errorf("cannot set %q: %w", path, err)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func set(node any, path []string, value any) (any, error) {
	if len(path) == 0 {
		return value, nil
	}
	key := path[0]
	switch n := node.(type) {
	case nil: // missing or null: create it
		child, err := set(nil, path[1:], value)
		return map[string]any{key: child}, err
	case map[string]any:
		child, err := set(n[key], path[1:], value)
		n[key] = child
		return n, err
	case []any:
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i >= len(n) {
			return nil, fmt.Errorf("%q is not an index into an array of %d", key, len(n))
		}
		n[i], err = set(n[i], path[1:], value)
		return n, err
	default:
		return nil, fmt.Errorf("%q is inside a value that is not an object or array", key)
	}
}

// DecodeJSON parses exactly one JSON value, keeping numbers as written.
func DecodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data")
	}
	return v, nil
}
