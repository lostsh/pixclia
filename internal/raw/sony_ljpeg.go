package raw

import "fmt"

// Sony's lossless compressed ARW (ILCE-1, ILCE-7M4 and later, TIFF
// Compression 7) stores the raw image as tiles, each an independent
// lossless JPEG stream decoded by the shared T.81 decoder (ljpeg.go). The
// only Sony-specific part is where the decoded samples go: see
// sonyLJPEGTile.

// sonyLosslessTiles decodes the lossless JPEG tiles of the raw IFD into
// im.Data, tiles in parallel (each tile is an independent JPEG stream).
func sonyLosslessTiles(d *IFD, im *Image) error {
	tw32, _ := d.Uint(TagTileWidth)
	th32, _ := d.Uint(TagTileLength)
	tw, th := int(tw32), int(th32)
	offs := d.Uints(TagTileOffsets)
	cnts := d.Uints(TagTileByteCounts)
	if tw <= 0 || th <= 0 || tw > 1<<14 || th > 1<<14 || len(offs) == 0 || len(offs) != len(cnts) {
		return fmt.Errorf("lossless ARW without valid tiles: %w", ErrUnsupported)
	}
	across := (im.W + tw - 1) / tw
	down := (im.H + th - 1) / th
	if len(offs) < across*down {
		return fmt.Errorf("lossless ARW: %d tiles, need %d", len(offs), across*down)
	}
	errs := make([]error, across*down)
	arwParallel(across*down, func(t0, t1 int) {
		var src []byte
		for t := t0; t < t1; t++ {
			n := int(cnts[t])
			if cap(src) < n {
				src = make([]byte, n)
			}
			src = src[:n]
			if _, err := d.T.R.ReadAt(src, d.T.Base+int64(offs[t])); err != nil {
				errs[t] = err
				continue
			}
			errs[t] = sonyLJPEGTile(src, im, (t%across)*tw, (t/across)*th, tw, th)
		}
	})
	for _, err := range errs {
		if err != nil {
			return fmt.Errorf("lossless ARW tile: %w", err)
		}
	}
	return nil
}

// sonyLJPEGTile decodes one tile and stores it at (x0, y0). Sony codes a
// tw×th tile as a (tw/2)×(th/2) frame of 4 components: each JPEG sample
// carries one 2×2 CFA quad, components in raster order (top-left,
// top-right, bottom-left, bottom-right). Established by comparison with
// LibRaw output.
func sonyLJPEGTile(src []byte, im *Image, x0, y0, tw, th int) error {
	j, err := ParseLJPEG(src)
	if err != nil {
		return err
	}
	if j.Components != 4 || j.Width*2 != tw || j.Height*2 != th {
		return fmt.Errorf("tile frame %d×%d×%d for a %d×%d tile: %w", j.Width, j.Height, j.Components, tw, th, ErrUnsupported)
	}
	// Columns of the tile inside the image: whole quads, then possibly
	// the left half of one.
	cols := min(tw, max(im.W-x0, 0))
	quads, odd := cols/2, cols%2 == 1
	return j.DecodeRows(func(jy int, s []uint16) {
		for dy := range 2 {
			y := y0 + 2*jy + dy
			if y >= im.H {
				return
			}
			row := im.Data[y*im.W+x0 : y*im.W+x0+cols]
			q := s[2*dy:]
			for jx := range quads {
				row[2*jx] = q[4*jx]
				row[2*jx+1] = q[4*jx+1]
			}
			if odd {
				row[2*quads] = q[4*quads]
			}
		}
	})
}
