package preset

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseLRTemplate reads a Lightroom Classic .lrtemplate develop preset, a
// Lua table literal of the form
//
//	s = { title = "...", value = { settings = { Exposure2012 = 0.5, ToneCurvePV2012 = { 0, 0, 255, 255 }, ... } } }
//
// Only literals are accepted (strings, numbers, booleans, nested tables);
// nothing is evaluated.
func ParseLRTemplate(data []byte) (*Settings, error) {
	p := &luaParser{src: string(data)}
	p.skip()
	// Optional "name =" before the table.
	if id := p.ident(); id != "" {
		p.skip()
		if !p.eat('=') {
			return nil, p.errorf("expected '=' after %s", id)
		}
	}
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	root, ok := v.(*luaTable)
	if !ok {
		return nil, fmt.Errorf("lrtemplate: top level is not a table")
	}
	val, _ := root.keys["value"].(*luaTable)
	if val == nil {
		return nil, fmt.Errorf("lrtemplate: no value = { settings = {...} } table")
	}
	set, _ := val.keys["settings"].(*luaTable)
	if set == nil {
		return nil, fmt.Errorf("lrtemplate: no settings table")
	}
	s := newSettings()
	if t, ok := root.keys["title"].(string); ok {
		s.Fields["Name"] = t
	}
	for k, v := range set.keys {
		switch x := v.(type) {
		case string:
			s.Fields[k] = x
		case float64:
			s.Fields[k] = strconv.FormatFloat(x, 'g', -1, 64)
		case bool:
			s.Fields[k] = strconv.FormatBool(x)
		case *luaTable:
			if k == "Look" {
				s.Look = map[string]string{}
				for lk, lv := range x.keys {
					if str, ok := lv.(string); ok {
						s.Look[lk] = str
					}
				}
				if params, ok := x.keys["Parameters"].(*luaTable); ok {
					for pk := range params.keys {
						if pk == "RGBTable" || strings.HasPrefix(pk, "Table_") {
							s.Look["HasTable"] = "true"
						}
					}
				}
				continue
			}
			if len(x.keys) == 0 {
				var items []string
				allNum := true
				for _, it := range x.list {
					f, ok := it.(float64)
					allNum = allNum && ok
					items = append(items, strconv.FormatFloat(f, 'g', -1, 64))
				}
				if allNum {
					s.Lists[k] = items
					continue
				}
			}
			s.Extra = append(s.Extra, fmt.Sprintf("%s (structured setting, e.g. local adjustments or masks)", k))
		}
	}
	return s, nil
}

type luaTable struct {
	keys map[string]any
	list []any
}

type luaParser struct {
	src string
	pos int
}

func (p *luaParser) errorf(f string, a ...any) error {
	line := 1 + strings.Count(p.src[:min(p.pos, len(p.src))], "\n")
	return fmt.Errorf("lrtemplate line %d: %s", line, fmt.Sprintf(f, a...))
}

func (p *luaParser) skip() {
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			p.pos++
		case strings.HasPrefix(p.src[p.pos:], "--"):
			if i := strings.IndexByte(p.src[p.pos:], '\n'); i >= 0 {
				p.pos += i + 1
			} else {
				p.pos = len(p.src)
			}
		default:
			return
		}
	}
}

func (p *luaParser) eat(c byte) bool {
	if p.pos < len(p.src) && p.src[p.pos] == c {
		p.pos++
		return true
	}
	return false
}

func (p *luaParser) ident() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (p.pos > start && c >= '0' && c <= '9') {
			p.pos++
			continue
		}
		break
	}
	return p.src[start:p.pos]
}

func (p *luaParser) value() (any, error) {
	p.skip()
	if p.pos >= len(p.src) {
		return nil, p.errorf("unexpected end of file")
	}
	c := p.src[p.pos]
	switch {
	case c == '{':
		return p.table()
	case c == '"' || c == '\'':
		return p.str()
	case c == '-' || c == '+' || c == '.' || (c >= '0' && c <= '9'):
		start := p.pos
		p.pos++
		for p.pos < len(p.src) && strings.IndexByte("0123456789.eE+-xXabcdefABCDEF", p.src[p.pos]) >= 0 {
			p.pos++
		}
		f, err := strconv.ParseFloat(p.src[start:p.pos], 64)
		if err != nil {
			return nil, p.errorf("bad number %q", p.src[start:p.pos])
		}
		return f, nil
	}
	id := p.ident()
	switch id {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "nil":
		return nil, nil
	}
	return nil, p.errorf("unexpected %q (only literal tables, strings, numbers and booleans are allowed)", string(c))
}

func (p *luaParser) str() (string, error) {
	q := p.src[p.pos]
	p.pos++
	var b strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		p.pos++
		switch {
		case c == q:
			return b.String(), nil
		case c == '\\' && p.pos < len(p.src):
			e := p.src[p.pos]
			p.pos++
			switch e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(e)
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", p.errorf("unterminated string")
}

func (p *luaParser) table() (*luaTable, error) {
	p.pos++ // {
	t := &luaTable{keys: map[string]any{}}
	for {
		p.skip()
		if p.eat('}') {
			return t, nil
		}
		// key = value, ["key"] = value, or a positional value.
		save := p.pos
		key := ""
		if p.eat('[') {
			p.skip()
			k, err := p.value()
			if err != nil {
				return nil, err
			}
			p.skip()
			if !p.eat(']') {
				return nil, p.errorf("expected ']'")
			}
			key = fmt.Sprint(k)
			p.skip()
			if !p.eat('=') {
				return nil, p.errorf("expected '=' after [key]")
			}
		} else if id := p.ident(); id != "" && id != "true" && id != "false" && id != "nil" {
			p.skip()
			if !p.eat('=') {
				return nil, p.errorf("expected '=' after %s", id)
			}
			key = id
		} else {
			p.pos = save
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		if key != "" {
			t.keys[key] = v
		} else {
			t.list = append(t.list, v)
		}
		p.skip()
		if !p.eat(',') && !p.eat(';') {
			p.skip()
			if !p.eat('}') {
				return nil, p.errorf("expected ',' or '}'")
			}
			return t, nil
		}
	}
}
