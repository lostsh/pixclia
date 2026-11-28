package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/lostsh/pixclia/internal/lut"
	"github.com/lostsh/pixclia/internal/recipe"
	"github.com/lostsh/pixclia/internal/render"
)

// cmdPreset: `pixclia preset import FILE` converts a preset in any
// supported format (.xmp, .lrtemplate, .pp3, .costyle, .dtstyle) to
// params JSON; `xmp2json` is the historical name of the same command.
func cmdPreset(e *env, args []string) error {
	if len(args) == 0 || args[0] != "import" {
		return usageErr("preset: want `preset import FILE` (.xmp, .lrtemplate, .pp3, .costyle, .dtstyle)")
	}
	return cmdXMP2JSON(e, args[1:])
}

// cmdLUT: `pixclia lut convert IN OUT.cube [--size 33]` converts any LUT
// this build reads (lut.Extensions) to a .cube file: exactly when the
// cube format can hold it, baked at --size otherwise.
func cmdLUT(e *env, args []string) error {
	if len(args) == 0 || args[0] != "convert" {
		return usageErr("lut: want `lut convert IN OUT.cube [--size 33]` (IN: %s)", strings.Join(lut.Extensions(), " "))
	}
	p, err := newFlags().value("size").parse(args[1:])
	if err != nil {
		return err
	}
	if len(p.pos) != 2 {
		return usageErr("lut convert: give IN OUT.cube")
	}
	size, err := p.int("size", 0)
	if err != nil {
		return err
	}
	l, err := lut.LoadFile(p.pos[0])
	if err != nil {
		return invalidErr(err)
	}
	var buf bytes.Buffer
	exact, err := l.ExportCube(&buf, lut.ExportOptions{Size3D: size})
	if err != nil {
		return invalidErr(err)
	}
	if err := os.WriteFile(p.pos[1], buf.Bytes(), 0o644); err != nil {
		return err
	}
	return e.emit(map[string]any{"in": p.pos[0], "out": p.pos[1], "exact": exact}, func(w io.Writer) {
		if !exact {
			fmt.Fprintf(w, "%s -> %s (resampled)\n", p.pos[0], p.pos[1])
		}
	})
}

// xmp2json converts a preset (Lightroom / Camera Raw, RawTherapee,
// Capture One, darktable) to pixclia params JSON
// on out, with one warning per line on errOut for everything that could
// not be mapped exactly.
func xmp2json(path string, out, errOut io.Writer) error {
	res, err := recipe.ImportPreset(path)
	if err != nil {
		return err
	}
	data, err := res.JSON()
	if err != nil {
		return err
	}
	// The result must be accepted by the renderer as is.
	if err := render.NewParams().SetJSON(data); err != nil {
		return fmt.Errorf("internal error, generated params rejected: %w", err)
	}
	if res.Name != "" {
		fmt.Fprintf(errOut, "preset: %s\n", res.Name)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(errOut, "warning: %s\n", w)
	}
	_, err = fmt.Fprintf(out, "%s\n", data)
	return err
}

// hald2cube writes a HaldCLUT (or a cube) as a 3D .cube file, at its own
// lattice size or resampled to size with tetrahedral interpolation.
func hald2cube(in, out string, size int) error {
	var l *lut.LUT
	var err error
	if strings.EqualFold(filepath.Ext(in), ".cube") {
		l, err = lut.LoadCube(in)
	} else {
		l, err = lut.LoadHald(in)
	}
	if err != nil {
		return err
	}
	if size != 0 && (size < 2 || size > 256) {
		return fmt.Errorf("--size %d outside 2..256", size)
	}
	if size != 0 || l.T1 != nil {
		if size == 0 {
			size = 33
		}
		if l.T3 == nil || l.T1 != nil || l.T3.N != size {
			l = l.Resample3D(size, lut.Tetrahedral)
		}
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	err = l.WriteCube(w)
	if err == nil {
		err = w.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func cmdXMP2JSON(e *env, args []string) error {
	p, err := newFlags().parse(args)
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return usageErr("xmp2json: give one preset file (.xmp or .lrtemplate)")
	}
	if !e.json {
		return xmp2json(p.pos[0], e.stdout, e.stderr)
	}
	res, err := recipe.ImportPreset(p.pos[0])
	if err != nil {
		return invalidErr(err)
	}
	return e.emit(map[string]any{"name": res.Name, "params": res.Params, "warnings": res.Warnings}, nil)
}

func cmdHald2Cube(e *env, args []string) error {
	p, err := newFlags().value("size").parse(args)
	if err != nil {
		return err
	}
	if len(p.pos) != 2 {
		return usageErr("hald2cube: give IN.png|IN.cube OUT.cube")
	}
	size, err := p.int("size", 0)
	if err != nil {
		return err
	}
	if err := hald2cube(p.pos[0], p.pos[1], size); err != nil {
		return err
	}
	if e.json {
		return e.emit(map[string]any{"out": p.pos[1]}, nil)
	}
	return nil
}
