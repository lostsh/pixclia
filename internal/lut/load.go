package lut

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Format describes one readable LUT format.
type Format struct {
	Name  string
	Exts  []string // lower case, with the dot
	Parse func(data []byte) (*LUT, error)
}

// Formats lists the formats LoadFile understands, by extension. HaldCLUT
// PNGs are read by LoadHald (they need an image decoder, not text).
var Formats = []Format{
	{"cube", []string{".cube"}, ParseCube},
	{"3dl", []string{".3dl"}, Parse3DL},
	{"spi1d", []string{".spi1d"}, ParseSPI1D},
	{"spi3d", []string{".spi3d"}, ParseSPI3D},
	{"spimtx", []string{".spimtx"}, ParseSPIMTX},
	{"csp", []string{".csp"}, ParseCSP},
	{"clf", []string{".clf", ".ctf"}, ParseCLF},
	{"cdl", []string{".cc", ".ccc", ".cdl"}, func(d []byte) (*LUT, error) { return ParseCDL(d, "") }},
	{"look", []string{".look"}, ParseLook},
}

// Extensions returns every extension LoadFile accepts, for help texts.
func Extensions() []string {
	out := []string{".png (HaldCLUT)"}
	for _, f := range Formats {
		out = append(out, f.Exts...)
	}
	return out
}

// LoadFile reads a LUT file, choosing the parser by extension: the
// formats in Formats, and .png as a HaldCLUT. A file whose extension is
// unknown is sniffed (cube, CLF/CDL XML, CSP, SPI headers) before giving
// up, because LUTs are often renamed or downloaded without one.
//
// A CDL collection (.ccc, .cdl) may hold several corrections; append
// "#id" to the path to pick one by its id (the first one is used
// otherwise).
func LoadFile(path string) (*LUT, error) {
	id := ""
	if i := strings.LastIndexByte(path, '#'); i > 0 {
		if _, err := os.Stat(path); err != nil {
			path, id = path[:i], path[i+1:]
		}
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".png" {
		return LoadHald(path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, ok := formatByExt(ext)
	if !ok {
		f, ok = sniff(data)
		if !ok {
			return nil, fmt.Errorf("%s: unknown LUT format (supported: %s)", path, strings.Join(Extensions(), ", "))
		}
	}
	var l *LUT
	if f.Name == "cdl" {
		l, err = ParseCDL(data, id)
	} else {
		l, err = f.Parse(data)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	l.Source = path
	l.Format = f.Name
	if l.Title == "" {
		l.Title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	return l, nil
}

func formatByExt(ext string) (Format, bool) {
	for _, f := range Formats {
		for _, e := range f.Exts {
			if e == ext {
				return f, true
			}
		}
	}
	return Format{}, false
}

// sniff guesses a format from the content.
func sniff(data []byte) (Format, bool) {
	head := data[:min(len(data), 4096)]
	name := ""
	switch {
	case bytes.HasPrefix(head, []byte("CSPLUTV100")):
		name = "csp"
	case bytes.HasPrefix(head, []byte("SPILUT")):
		name = "spi3d"
	case bytes.HasPrefix(head, []byte("Version")) && bytes.Contains(head, []byte("Components")):
		name = "spi1d"
	case bytes.Contains(head, []byte("<ProcessList")):
		name = "clf"
	case bytes.Contains(head, []byte("<ColorCorrection")) || bytes.Contains(head, []byte("<ColorDecisionList")):
		name = "cdl"
	case bytes.Contains(head, []byte("<look")):
		name = "look"
	case bytes.Contains(head, []byte("LUT_3D_SIZE")) || bytes.Contains(head, []byte("LUT_1D_SIZE")):
		name = "cube"
	case bytes.Contains(head, []byte("3DMESH")) || bytes.Contains(head, []byte("Mesh ")):
		name = "3dl"
	}
	for _, f := range Formats {
		if f.Name == name {
			return f, true
		}
	}
	return Format{}, false
}
