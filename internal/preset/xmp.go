package preset

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

const (
	nsCRS = "http://ns.adobe.com/camera-raw-settings/1.0/"
	nsRDF = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
)

// node is a minimal XML element tree.
type node struct {
	name     xml.Name
	attr     []xml.Attr
	children []*node
	text     strings.Builder
}

func parseXML(data []byte) (*node, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	root := &node{}
	stack := []*node{root}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("xmp: %w", err)
		}
		top := stack[len(stack)-1]
		switch t := tok.(type) {
		case xml.StartElement:
			n := &node{name: t.Name, attr: t.Attr}
			top.children = append(top.children, n)
			stack = append(stack, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			top.text.Write(t)
		}
	}
	return root, nil
}

func isCRS(n xml.Name) bool { return n.Space == nsCRS || n.Space == "crs" }
func isRDF(n xml.Name, local string) bool {
	return (n.Space == nsRDF || n.Space == "rdf") && n.Local == local
}

func (n *node) find(pred func(*node) bool) *node {
	if pred(n) {
		return n
	}
	for _, c := range n.children {
		if f := c.find(pred); f != nil {
			return f
		}
	}
	return nil
}

// items returns the text of the rdf:li children of an rdf:Seq/Alt/Bag.
func (n *node) items() []string {
	var out []string
	for _, c := range n.children {
		if isRDF(c.name, "li") {
			out = append(out, strings.TrimSpace(c.text.String()))
		}
	}
	return out
}

// ParseXMP reads the crs: settings of an XMP preset or sidecar. Settings
// may be attributes of the rdf:Description or child elements; tone curves
// are rdf:Seq lists; the profile is the nested crs:Look description.
func ParseXMP(data []byte) (*Settings, error) {
	root, err := parseXML(data)
	if err != nil {
		return nil, err
	}
	// The settings Description is the first rdf:Description carrying crs
	// content (attributes or children).
	desc := root.find(func(n *node) bool {
		if !isRDF(n.name, "Description") {
			return false
		}
		for _, a := range n.attr {
			if isCRS(a.Name) {
				return true
			}
		}
		for _, c := range n.children {
			if isCRS(c.name) {
				return true
			}
		}
		return false
	})
	if desc == nil {
		return nil, fmt.Errorf("xmp: no rdf:Description with Camera Raw (crs:) settings")
	}
	s := newSettings()
	for _, a := range desc.attr {
		if isCRS(a.Name) {
			s.Fields[a.Name.Local] = a.Value
		}
	}
	for _, c := range desc.children {
		if !isCRS(c.name) {
			continue
		}
		k := c.name.Local
		switch {
		case k == "Look":
			s.Look = map[string]string{}
			if d := c.find(func(n *node) bool { return isRDF(n.name, "Description") }); d != nil {
				for _, a := range d.attr {
					if isCRS(a.Name) {
						s.Look[a.Name.Local] = a.Value
					}
				}
				isTable := func(n xml.Name) bool {
					return isCRS(n) && (n.Local == "RGBTable" || strings.HasPrefix(n.Local, "Table_") || n.Local == "Table")
				}
				if d.find(func(n *node) bool {
					if isTable(n.name) {
						return true
					}
					for _, a := range n.attr {
						if isTable(a.Name) {
							return true
						}
					}
					return false
				}) != nil {
					s.Look["HasTable"] = "true"
				}
			}
		case len(c.children) == 1 && (isRDF(c.children[0].name, "Seq") || isRDF(c.children[0].name, "Bag")):
			s.Lists[k] = c.children[0].items()
		case len(c.children) == 1 && isRDF(c.children[0].name, "Alt"):
			if it := c.children[0].items(); len(it) > 0 {
				s.Fields[k] = it[0]
			} else {
				s.Fields[k] = ""
			}
		case len(c.children) == 0:
			s.Fields[k] = strings.TrimSpace(c.text.String())
		default:
			s.Extra = append(s.Extra, fmt.Sprintf("%s (structured setting, e.g. local adjustments or masks)", k))
		}
	}
	return s, nil
}
