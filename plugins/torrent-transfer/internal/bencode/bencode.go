package bencode

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strconv"
)

const maxDepth = 128

// Decode parses a bencode value. Byte strings are represented as Go strings,
// matching the Python bencode/torrentool fallback used by TorrentTransfer.
func Decode(data []byte) (any, error) {
	if len(data) == 0 {
		return nil, errors.New("bencode: empty input")
	}
	d := decoder{data: data}
	v, err := d.value(0)
	if err != nil {
		return nil, err
	}
	if d.pos != len(data) {
		return nil, errors.New("bencode: trailing data")
	}
	return v, nil
}

type decoder struct {
	data []byte
	pos  int
}

func (d *decoder) value(depth int) (any, error) {
	if depth > maxDepth || d.pos >= len(d.data) {
		return nil, errors.New("bencode: invalid or too-deep value")
	}
	switch c := d.data[d.pos]; c {
	case 'i':
		return d.integer()
	case 'l':
		d.pos++
		out := make([]any, 0)
		for d.pos < len(d.data) && d.data[d.pos] != 'e' {
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		if d.pos >= len(d.data) {
			return nil, errors.New("bencode: unterminated list")
		}
		d.pos++
		return out, nil
	case 'd':
		d.pos++
		out := make(map[string]any)
		for d.pos < len(d.data) && d.data[d.pos] != 'e' {
			key, err := d.string()
			if err != nil {
				return nil, err
			}
			if _, exists := out[key]; exists {
				return nil, fmt.Errorf("bencode: duplicate key %q", key)
			}
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			out[key] = v
		}
		if d.pos >= len(d.data) {
			return nil, errors.New("bencode: unterminated dictionary")
		}
		d.pos++
		return out, nil
	default:
		if c >= '0' && c <= '9' {
			return d.string()
		}
		return nil, fmt.Errorf("bencode: invalid token %q", c)
	}
}

func (d *decoder) string() (string, error) {
	colon := bytes.IndexByte(d.data[d.pos:], ':')
	if colon <= 0 {
		return "", errors.New("bencode: invalid string length")
	}
	colon += d.pos
	raw := string(d.data[d.pos:colon])
	if len(raw) > 1 && raw[0] == '0' {
		return "", errors.New("bencode: leading zero in string length")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return "", errors.New("bencode: invalid string length")
	}
	start := colon + 1
	if n > len(d.data)-start {
		return "", errors.New("bencode: string exceeds input")
	}
	d.pos = start + n
	return string(d.data[start:d.pos]), nil
}

func (d *decoder) integer() (int64, error) {
	d.pos++
	end := bytes.IndexByte(d.data[d.pos:], 'e')
	if end < 0 {
		return 0, errors.New("bencode: unterminated integer")
	}
	end += d.pos
	raw := string(d.data[d.pos:end])
	if raw == "" || raw == "-0" || (len(raw) > 1 && raw[0] == '0') || (len(raw) > 2 && raw[:2] == "-0") {
		return 0, errors.New("bencode: invalid integer")
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, err
	}
	d.pos = end + 1
	return n, nil
}

// Encode serializes a decoded bencode value. It supports the value shapes
// returned by Decode and preserves byte strings represented as []byte too.
func Encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := encode(&buf, v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encode(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case string:
		buf.WriteString(strconv.Itoa(len(x)))
		buf.WriteByte(':')
		buf.WriteString(x)
	case []byte:
		buf.WriteString(strconv.Itoa(len(x)))
		buf.WriteByte(':')
		_, _ = buf.Write(x)
	case int:
		buf.WriteString("i" + strconv.Itoa(x) + "e")
	case int64:
		buf.WriteString("i" + strconv.FormatInt(x, 10) + "e")
	case uint64:
		buf.WriteString("i" + strconv.FormatUint(x, 10) + "e")
	case []any:
		buf.WriteByte('l')
		for _, item := range x {
			if err := encode(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte('e')
	case []string:
		buf.WriteByte('l')
		for _, item := range x {
			if err := encode(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte('e')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for key := range x {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		buf.WriteByte('d')
		for _, key := range keys {
			if err := encode(buf, key); err != nil {
				return err
			}
			if err := encode(buf, x[key]); err != nil {
				return err
			}
		}
		buf.WriteByte('e')
	default:
		return fmt.Errorf("bencode: unsupported type %T", v)
	}
	return nil
}
