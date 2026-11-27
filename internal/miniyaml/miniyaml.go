// Package miniyaml parses the small YAML subset that profiles use: nested
// maps of scalar values, with comments. It keeps the tool dependency-free.
// Lists, flow collections, anchors, block scalars and multiple documents are
// rejected with an error instead of being guessed at.
package miniyaml

import (
	"fmt"
	"strconv"
	"strings"
)

type line struct {
	no     int
	indent int
	key    string
	value  string
	hasVal bool
}

// Parse returns the document as nested map[string]any with float64, bool,
// string or nil leaves.
func Parse(data []byte) (map[string]any, error) {
	var lines []line
	for i, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		no := i + 1
		if strings.ContainsRune(raw, '\t') {
			return nil, fmt.Errorf("line %d: tabs are not allowed, indent with spaces", no)
		}
		text := stripComment(raw)
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			continue
		}
		if trimmed == "---" || trimmed == "..." {
			return nil, fmt.Errorf("line %d: multiple documents are not supported", no)
		}
		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			return nil, fmt.Errorf("line %d: lists are not supported in profiles", no)
		}
		colon := strings.Index(trimmed, ":")
		if colon <= 0 || (colon+1 < len(trimmed) && trimmed[colon+1] != ' ') {
			return nil, fmt.Errorf("line %d: expected \"key: value\"", no)
		}
		l := line{no: no, indent: len(text) - len(strings.TrimLeft(text, " ")), key: trimmed[:colon]}
		l.value = strings.TrimSpace(trimmed[colon+1:])
		l.hasVal = l.value != ""
		if strings.ContainsAny(l.key, " \"'{}[]&*!|>") {
			return nil, fmt.Errorf("line %d: unsupported key %q", no, l.key)
		}
		lines = append(lines, l)
	}
	if len(lines) == 0 {
		return map[string]any{}, nil
	}
	out, rest, err := parseBlock(lines, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if len(rest) > 0 {
		return nil, fmt.Errorf("line %d: unexpected indentation", rest[0].no)
	}
	return out, nil
}

func parseBlock(lines []line, indent int) (map[string]any, []line, error) {
	out := map[string]any{}
	for len(lines) > 0 {
		l := lines[0]
		if l.indent < indent {
			break
		}
		if l.indent > indent {
			return nil, nil, fmt.Errorf("line %d: unexpected indentation", l.no)
		}
		if _, dup := out[l.key]; dup {
			return nil, nil, fmt.Errorf("line %d: duplicate key %q", l.no, l.key)
		}
		lines = lines[1:]
		if l.hasVal {
			v, err := scalar(l.value)
			if err != nil {
				return nil, nil, fmt.Errorf("line %d: %w", l.no, err)
			}
			out[l.key] = v
			continue
		}
		if len(lines) == 0 || lines[0].indent <= indent {
			out[l.key] = nil
			continue
		}
		child, rest, err := parseBlock(lines, lines[0].indent)
		if err != nil {
			return nil, nil, err
		}
		out[l.key] = child
		lines = rest
	}
	return out, lines, nil
}

func scalar(s string) (any, error) {
	switch s[0] {
	case '"':
		v, err := strconv.Unquote(s)
		if err != nil {
			return nil, fmt.Errorf("bad quoted string %s", s)
		}
		return v, nil
	case '\'':
		if len(s) < 2 || s[len(s)-1] != '\'' {
			return nil, fmt.Errorf("bad quoted string %s", s)
		}
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	case '[', '{', '&', '*', '!', '|', '>':
		return nil, fmt.Errorf("unsupported YAML syntax %q", s)
	}
	switch s {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null", "~":
		return nil, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f, nil
	}
	return s, nil
}

// stripComment removes a trailing comment that is outside quotes.
func stripComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || s[i-1] == ' '):
			return s[:i]
		}
	}
	return s
}
