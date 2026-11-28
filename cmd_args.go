package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The standard flag package stops at the first positional argument and
// has no long/short aliases; agents write flags after the files
// ("pixclia edit a.jpg -o b.jpg --json"), so pixclia uses this small
// parser instead: flags anywhere, --k v or --k=v, repeatable values, and
// "--" to end flags.

type flagKind int

const (
	flagBool flagKind = iota
	flagValue
)

// flagSet declares the flags a command accepts.
type flagSet struct {
	kinds   map[string]flagKind
	aliases map[string]string
}

func newFlags() *flagSet {
	fs := &flagSet{kinds: map[string]flagKind{}, aliases: map[string]string{}}
	fs.bool("json")
	return fs
}

func (fs *flagSet) bool(names ...string) *flagSet {
	for _, n := range names {
		fs.kinds[n] = flagBool
	}
	return fs
}

func (fs *flagSet) value(names ...string) *flagSet {
	for _, n := range names {
		fs.kinds[n] = flagValue
	}
	return fs
}

func (fs *flagSet) alias(short, long string) *flagSet {
	fs.aliases[short] = long
	return fs
}

// parsed holds parsed flags (each value in order) and positionals.
type parsed struct {
	vals map[string][]string
	pos  []string
}

func (fs *flagSet) parse(args []string) (*parsed, error) {
	p := &parsed{vals: map[string][]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			p.pos = append(p.pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" || isNumber(a) {
			p.pos = append(p.pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if l, ok := fs.aliases[name]; ok {
			name = l
		}
		kind, ok := fs.kinds[name]
		if !ok {
			return nil, usageErr("unknown option %s", a)
		}
		switch {
		case kind == flagBool && hasVal:
			b, err := strconv.ParseBool(val)
			if err != nil {
				return nil, usageErr("%s: want true or false", a)
			}
			if b {
				p.vals[name] = append(p.vals[name], "true")
			}
		case kind == flagBool:
			p.vals[name] = append(p.vals[name], "true")
		case hasVal:
			p.vals[name] = append(p.vals[name], val)
		default:
			if i+1 >= len(args) {
				return nil, usageErr("%s needs a value", a)
			}
			i++
			p.vals[name] = append(p.vals[name], args[i])
		}
	}
	return p, nil
}

func isNumber(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

func (p *parsed) has(name string) bool { return len(p.vals[name]) > 0 }

// str returns the last value of a flag ("" if absent).
func (p *parsed) str(name string) string {
	v := p.vals[name]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

func (p *parsed) all(name string) []string { return slices.Clone(p.vals[name]) }

func (p *parsed) int(name string, def int) (int, error) {
	s := p.str(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, usageErr("--%s %q: want an integer", name, s)
	}
	return n, nil
}

func (p *parsed) float(name string, def float64) (float64, error) {
	s := p.str(name)
	if s == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, usageErr("--%s %q: want a number", name, s)
	}
	return f, nil
}

// parseBox parses "x0,y0,x1,y1" fractions.
func parseBox(s string) (*[4]float64, error) {
	parts := strings.Split(s, ",")
	if len(parts) != 4 {
		return nil, usageErr("box %q: want x0,y0,x1,y1 as fractions 0..1", s)
	}
	var b [4]float64
	for i, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || v < 0 || v > 1 {
			return nil, usageErr("box %q: want x0,y0,x1,y1 as fractions 0..1", s)
		}
		b[i] = v
	}
	if b[2] <= b[0] || b[3] <= b[1] {
		return nil, usageErr("box %q: x1 must exceed x0 and y1 must exceed y0", s)
	}
	return &b, nil
}

func plural(n int, s string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, s)
	}
	return fmt.Sprintf("%d %ss", n, s)
}
