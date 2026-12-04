package config

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// A small YAML subset parser for the system configuration file. It supports
// block mappings and sequences, flow mappings/sequences ({a: 1}, [1, 2]),
// quoted and plain scalars and comments — enough for config.yaml. (A full
// YAML library could not be used; see README "設計書との差分".)

type yline struct {
	indent int
	text   string
	no     int
}

// UnmarshalYAML decodes YAML text into v (via JSON tags).
func UnmarshalYAML(data []byte, v any) error {
	val, err := parseYAML(string(data))
	if err != nil {
		return err
	}
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("設定ファイルの内容が不正です: %w", err)
	}
	return nil
}

func parseYAML(src string) (any, error) {
	var lines []yline
	for i, raw := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		t := stripComment(raw)
		if strings.TrimSpace(t) == "" || strings.TrimSpace(t) == "---" {
			continue
		}
		if strings.Contains(t, "\t") && strings.TrimLeft(t, " \t") != strings.TrimLeft(t, " ") {
			return nil, fmt.Errorf("%d行目: インデントにタブは使えません", i+1)
		}
		ind := len(t) - len(strings.TrimLeft(t, " "))
		lines = append(lines, yline{ind, strings.TrimSpace(t), i + 1})
	}
	if len(lines) == 0 {
		return map[string]any{}, nil
	}
	p := &yparser{lines: lines}
	v, err := p.block(lines[0].indent)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.lines) {
		return nil, fmt.Errorf("%d行目: インデントが不正です", p.lines[p.pos].no)
	}
	return v, nil
}

func stripComment(s string) string {
	inS, inD := false, false
	for i, c := range s {
		switch c {
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case '#':
			if !inS && !inD && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
				return s[:i]
			}
		}
	}
	return s
}

type yparser struct {
	lines []yline
	pos   int
}

func (p *yparser) block(indent int) (any, error) {
	l := p.lines[p.pos]
	if strings.HasPrefix(l.text, "- ") || l.text == "-" {
		return p.seq(indent)
	}
	return p.mapping(indent)
}

func (p *yparser) seq(indent int) (any, error) {
	var out []any
	for p.pos < len(p.lines) {
		l := p.lines[p.pos]
		isItem := strings.HasPrefix(l.text, "- ") || l.text == "-"
		if l.indent < indent || (l.indent == indent && !isItem) {
			break
		}
		if l.indent > indent {
			return nil, fmt.Errorf("%d行目: リストの書き方が不正です", l.no)
		}
		rest := strings.TrimSpace(strings.TrimPrefix(l.text, "-"))
		p.pos++
		if rest == "" {
			if p.pos < len(p.lines) && p.lines[p.pos].indent > indent {
				v, err := p.block(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			} else {
				out = append(out, nil)
			}
			continue
		}
		if k, v, ok := splitKey(rest); ok && !strings.HasPrefix(rest, "{") && !strings.HasPrefix(rest, "[") && !isQuoted(rest) {
			// "- key: value" starts an inline mapping
			m := map[string]any{}
			child := indent + 2
			if err := p.mapEntry(m, k, v, child, l.no); err != nil {
				return nil, err
			}
			if p.pos < len(p.lines) && p.lines[p.pos].indent == child && !strings.HasPrefix(p.lines[p.pos].text, "- ") {
				more, err := p.mapping(child)
				if err != nil {
					return nil, err
				}
				for mk, mv := range more.(map[string]any) {
					m[mk] = mv
				}
			}
			out = append(out, m)
			continue
		}
		v, err := scalarOrFlow(rest, l.no)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (p *yparser) mapping(indent int) (any, error) {
	m := map[string]any{}
	for p.pos < len(p.lines) {
		l := p.lines[p.pos]
		if l.indent < indent {
			break
		}
		if l.indent > indent {
			return nil, fmt.Errorf("%d行目: インデントが不正です", l.no)
		}
		k, v, ok := splitKey(l.text)
		if !ok {
			return nil, fmt.Errorf("%d行目: 「キー: 値」の形式ではありません", l.no)
		}
		p.pos++
		if err := p.mapEntry(m, k, v, indent, l.no); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (p *yparser) mapEntry(m map[string]any, k, v string, indent, no int) error {
	if _, dup := m[k]; dup {
		return fmt.Errorf("%d行目: キー %q が重複しています", no, k)
	}
	if v != "" {
		x, err := scalarOrFlow(v, no)
		if err != nil {
			return err
		}
		m[k] = x
		return nil
	}
	if p.pos < len(p.lines) && (p.lines[p.pos].indent > indent ||
		(p.lines[p.pos].indent == indent && strings.HasPrefix(p.lines[p.pos].text, "- "))) {
		x, err := p.block(p.lines[p.pos].indent)
		if err != nil {
			return err
		}
		m[k] = x
		return nil
	}
	m[k] = nil
	return nil
}

func isQuoted(s string) bool { return strings.HasPrefix(s, "\"") || strings.HasPrefix(s, "'") }

// splitKey splits "key: value" (the colon must be followed by space or EOL).
func splitKey(s string) (string, string, bool) {
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case '{', '[':
			if !inS && !inD {
				return "", "", false
			}
		case ':':
			if !inS && !inD && (i+1 == len(s) || s[i+1] == ' ') {
				k := strings.TrimSpace(s[:i])
				if isQuoted(k) {
					uq, err := unquote(k)
					if err != nil {
						return "", "", false
					}
					k = uq
				}
				return k, strings.TrimSpace(s[i+1:]), k != ""
			}
		}
	}
	return "", "", false
}

func scalarOrFlow(s string, no int) (any, error) {
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
		f := &flow{s: s}
		v, err := f.value()
		if err != nil {
			return nil, fmt.Errorf("%d行目: %v", no, err)
		}
		f.skip()
		if f.i != len(f.s) {
			return nil, fmt.Errorf("%d行目: 余分な文字があります", no)
		}
		return v, nil
	}
	return scalar(s, no)
}

func unquote(s string) (string, error) {
	if strings.HasPrefix(s, "'") {
		if len(s) < 2 || !strings.HasSuffix(s, "'") {
			return "", fmt.Errorf("引用符が閉じていません")
		}
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	return strconv.Unquote(s)
}

func scalar(s string, no int) (any, error) {
	if isQuoted(s) {
		u, err := unquote(s)
		if err != nil {
			return nil, fmt.Errorf("%d行目: 文字列 %s が不正です", no, s)
		}
		return u, nil
	}
	switch s {
	case "true", "True", "TRUE", "yes", "on":
		return true, nil
	case "false", "False", "FALSE", "no", "off":
		return false, nil
	case "null", "~", "Null", "NULL":
		return nil, nil
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && strings.ContainsAny(s, ".eE") {
		return f, nil
	}
	return s, nil
}

type flow struct {
	s string
	i int
}

func (f *flow) skip() {
	for f.i < len(f.s) && f.s[f.i] == ' ' {
		f.i++
	}
}

func (f *flow) value() (any, error) {
	f.skip()
	if f.i >= len(f.s) {
		return nil, fmt.Errorf("値がありません")
	}
	switch f.s[f.i] {
	case '{':
		f.i++
		m := map[string]any{}
		for {
			f.skip()
			if f.i < len(f.s) && f.s[f.i] == '}' {
				f.i++
				return m, nil
			}
			k, err := f.token(true)
			if err != nil {
				return nil, err
			}
			f.skip()
			if f.i >= len(f.s) || f.s[f.i] != ':' {
				return nil, fmt.Errorf("「:」がありません")
			}
			f.i++
			v, err := f.value()
			if err != nil {
				return nil, err
			}
			m[fmt.Sprint(k)] = v
			f.skip()
			if f.i < len(f.s) && f.s[f.i] == ',' {
				f.i++
			}
		}
	case '[':
		f.i++
		var a []any
		for {
			f.skip()
			if f.i < len(f.s) && f.s[f.i] == ']' {
				f.i++
				if a == nil {
					a = []any{}
				}
				return a, nil
			}
			v, err := f.value()
			if err != nil {
				return nil, err
			}
			a = append(a, v)
			f.skip()
			if f.i < len(f.s) && f.s[f.i] == ',' {
				f.i++
			}
		}
	}
	return f.token(false)
}

func (f *flow) token(key bool) (any, error) {
	f.skip()
	start := f.i
	if f.i < len(f.s) && (f.s[f.i] == '"' || f.s[f.i] == '\'') {
		q := f.s[f.i]
		f.i++
		for f.i < len(f.s) && f.s[f.i] != q {
			if f.s[f.i] == '\\' && q == '"' {
				f.i++
			}
			f.i++
		}
		if f.i >= len(f.s) {
			return nil, fmt.Errorf("引用符が閉じていません")
		}
		f.i++
		u, err := unquote(f.s[start:f.i])
		return u, err
	}
	for f.i < len(f.s) {
		c := f.s[f.i]
		if c == ',' || c == '}' || c == ']' || (key && c == ':') || (c == ':' && f.i+1 < len(f.s) && f.s[f.i+1] == ' ') {
			break
		}
		f.i++
	}
	t := strings.TrimSpace(f.s[start:f.i])
	if key {
		return t, nil
	}
	return scalar(t, 0)
}
