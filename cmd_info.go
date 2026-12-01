package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/lostsh/rawroom/internal/icc"
	"github.com/lostsh/rawroom/internal/raw"
)

// Info is what `rawroom info` reports. It is read from file headers only:
// no pixel data is decoded, so it takes milliseconds even on raw files.
type Info struct {
	Path   string `json:"path"`
	Format string `json:"format"` // jpeg, png, tiff, or a raw format name (DNG, CR3, ...)
	Bytes  int64  `json:"bytes"`
	// Width and Height are the stored size; DisplayWidth/Height apply the
	// EXIF orientation (what rawroom decodes to).
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	DisplayWidth  int    `json:"display_width"`
	DisplayHeight int    `json:"display_height"`
	Orientation   int    `json:"orientation,omitempty"`
	BitDepth      int    `json:"bit_depth,omitempty"`
	ColorModel    string `json:"color_model,omitempty"` // "YCbCr", "Gray", "RGB", "RGBA", "CMYK", "CFA"
	// ColorSpace: "srgb", "display-p3", "adobe-rgb", "prophoto", "other"
	// or "unknown" (treated as sRGB).
	ColorSpace string    `json:"color_space"`
	ICC        *ICCInfo  `json:"icc,omitempty"`
	JPEG       *JPEGInfo `json:"jpeg,omitempty"`
	EXIF       *EXIF     `json:"exif,omitempty"`
	Raw        *RawInfo  `json:"raw,omitempty"`
	Warnings   []string  `json:"warnings,omitempty"`
}

// ICCInfo describes an embedded ICC profile.
type ICCInfo struct {
	Description string `json:"description"`
	Bytes       int    `json:"bytes"`
	Version     string `json:"version,omitempty"`
	Space       string `json:"space,omitempty"` // data colour space, "RGB ", "GRAY", ...
	// SRGB reports a profile equivalent to sRGB (any vendor's copy).
	SRGB bool `json:"srgb_equivalent"`
	// Usable reports whether rawroom's colour engine (package icc) can
	// convert from this profile (matrix/TRC profiles); LUT-based profiles
	// are described but not converted.
	Usable bool `json:"usable"`
}

// JPEGInfo holds encoding details useful when re-encoding.
type JPEGInfo struct {
	// Quality is the IJG quality that best explains the luminance
	// quantisation table (estimate; camera tables are not IJG-scaled).
	// Re-encode at or above it to avoid visible generation loss.
	Quality     int    `json:"quality_estimate"`
	Progressive bool   `json:"progressive"`
	Subsampling string `json:"subsampling"` // "4:2:0", "4:2:2", "4:4:4", ...
}

// EXIF holds common capture metadata.
type EXIF struct {
	Make         string  `json:"make,omitempty"`
	Model        string  `json:"model,omitempty"`
	Lens         string  `json:"lens,omitempty"`
	ISO          float64 `json:"iso,omitempty"`
	ExposureTime float64 `json:"exposure_time,omitempty"`
	FNumber      float64 `json:"f_number,omitempty"`
	FocalLength  float64 `json:"focal_length,omitempty"`
	DateTime     string  `json:"datetime,omitempty"`
	Exposure     string  `json:"exposure,omitempty"` // "1/125 s f/2.8 ISO 400 25 mm"
}

// RawInfo holds raw-specific metadata.
type RawInfo struct {
	Format           string     `json:"format"`
	Compression      string     `json:"compression,omitempty"`
	BitsPerSample    int        `json:"bits_per_sample,omitempty"`
	CFA              string     `json:"cfa,omitempty"`
	WhiteLevel       float32    `json:"white_level,omitempty"`
	BlackLevel       float32    `json:"black_level,omitempty"`
	AsShotWB         [3]float32 `json:"as_shot_wb"`
	BaselineExposure float64    `json:"baseline_exposure,omitempty"`
	Crop             [4]int     `json:"crop"` // x, y, w, h of the image area
	PreviewBytes     int64      `json:"preview_bytes,omitempty"`
}

func cmdInfo(e *env, args []string) error {
	p, err := newFlags().parse(args)
	if err != nil {
		return err
	}
	if len(p.pos) == 0 {
		return usageErr("info: no files")
	}
	files, err := expandInputs(p.pos)
	if err != nil {
		return err
	}
	var infos []*Info
	for _, f := range files {
		in, err := probe(f)
		if err != nil {
			return err
		}
		infos = append(infos, in)
	}
	text := func(w io.Writer) {
		for _, in := range infos {
			fmt.Fprintf(w, "%s: %s %dx%d", in.Path, in.Format, in.DisplayWidth, in.DisplayHeight)
			if in.Orientation > 1 {
				fmt.Fprintf(w, " (stored %dx%d, orientation %d)", in.Width, in.Height, in.Orientation)
			}
			fmt.Fprintf(w, ", %s, %s", humanBytes(in.Bytes), in.ColorSpace)
			if in.JPEG != nil {
				fmt.Fprintf(w, ", q~%d %s", in.JPEG.Quality, in.JPEG.Subsampling)
			}
			if in.EXIF != nil {
				fmt.Fprintf(w, ", %s %s %s", in.EXIF.Make, in.EXIF.Model, in.EXIF.Exposure)
			}
			fmt.Fprintln(w)
			for _, wn := range in.Warnings {
				fmt.Fprintf(w, "  warning: %s\n", wn)
			}
		}
	}
	if len(infos) == 1 {
		return e.emit(infos[0], text)
	}
	return e.emit(infos, text)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f kB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// probe reads the metadata of one file.
func probe(path string) (*Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	in := &Info{Path: path, Bytes: st.Size(), ColorSpace: "unknown"}
	head := make([]byte, 64)
	n, _ := f.ReadAt(head, 0)
	head = head[:n]
	switch {
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8}):
		in.Format = "jpeg"
		err = probeJPEG(f, st.Size(), in)
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		in.Format = "png"
		err = probePNG(f, st.Size(), in)
	default:
		if name := raw.Detect(f, st.Size()); name != "" {
			err = probeRaw(path, in)
		} else if _, _, ok := raw.IsTIFFHeader(head); ok && !isRawExt(path) {
			in.Format = "tiff"
			err = probeTIFF(f, st.Size(), in)
		} else if isRawExt(path) {
			return nil, &cliError{Code: "unsupported_format", Message: fmt.Sprintf("%s: raw format not supported by this build (registered raw formats: %v)", path, raw.Formats()),
				Hint: "rawroom formats lists the supported inputs", exit: exitUnsupported}
		} else {
			return nil, &cliError{Code: "unsupported_format", Message: path + ": unknown image format", Hint: "rawroom formats lists the supported inputs", exit: exitUnsupported}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	in.DisplayWidth, in.DisplayHeight = in.Width, in.Height
	if in.Orientation >= 5 {
		in.DisplayWidth, in.DisplayHeight = in.Height, in.Width
	}
	if in.ICC != nil {
		in.ColorSpace = spaceFromDescription(in.ICC.Description)
		if in.ICC.SRGB {
			in.ColorSpace = "srgb"
		}
	}
	if in.ColorSpace != "srgb" && in.ColorSpace != "unknown" && in.ColorSpace != "camera" {
		in.Warnings = append(in.Warnings, fmt.Sprintf("input colour space is %s; check that this build converts it (JPEG/PNG/TIFF ICC conversion on load); otherwise colours shift slightly", in.ColorSpace))
	}
	if in.EXIF != nil {
		in.EXIF.Exposure = exposureString(in.EXIF)
	}
	return in, nil
}

func isRawExt(path string) bool {
	return slices.Contains([]string{".dng", ".cr2", ".cr3", ".arw", ".rw2", ".nef", ".raf", ".orf", ".pef", ".srw"},
		strings.ToLower(filepath.Ext(path)))
}

func spaceFromDescription(d string) string {
	l := strings.ToLower(d)
	switch {
	case strings.Contains(l, "srgb"), strings.Contains(l, "iec61966"):
		return "srgb"
	case strings.Contains(l, "p3"):
		return "display-p3"
	case strings.Contains(l, "adobe rgb"), strings.Contains(l, "adobergb"), strings.Contains(l, "compatible with adobe"):
		return "adobe-rgb"
	case strings.Contains(l, "prophoto"), strings.Contains(l, "romm"):
		return "prophoto"
	}
	return "other"
}

func exposureString(x *EXIF) string {
	var parts []string
	if t := x.ExposureTime; t > 0 {
		if t < 1 {
			parts = append(parts, fmt.Sprintf("1/%.0f s", 1/t))
		} else {
			parts = append(parts, fmt.Sprintf("%g s", t))
		}
	}
	if x.FNumber > 0 {
		parts = append(parts, fmt.Sprintf("f/%g", math.Round(x.FNumber*10)/10))
	}
	if x.ISO > 0 {
		parts = append(parts, fmt.Sprintf("ISO %g", x.ISO))
	}
	if x.FocalLength > 0 {
		parts = append(parts, fmt.Sprintf("%g mm", math.Round(x.FocalLength*10)/10))
	}
	return strings.Join(parts, " ")
}

// IJG standard luminance quantisation table (ITU-T T.81 Annex K).
var stdLumaQ = [64]int{
	16, 11, 10, 16, 24, 40, 51, 61, 12, 12, 14, 19, 26, 58, 60, 55,
	14, 13, 16, 24, 40, 57, 69, 56, 14, 17, 22, 29, 51, 87, 80, 62,
	18, 22, 37, 56, 68, 109, 103, 77, 24, 35, 55, 64, 81, 104, 113, 92,
	49, 64, 78, 87, 103, 121, 120, 101, 72, 92, 95, 98, 112, 100, 103, 99,
}

// probeJPEG walks the marker segments up to the start of scan.
func probeJPEG(r io.ReaderAt, size int64, in *Info) error {
	in.JPEG = &JPEGInfo{}
	in.BitDepth = 8
	var iccChunks [][]byte
	pos := int64(2)
	hdr := make([]byte, 4)
	for pos+4 <= size {
		if _, err := r.ReadAt(hdr, pos); err != nil {
			return err
		}
		if hdr[0] != 0xFF {
			return fmt.Errorf("corrupt JPEG marker at %d", pos)
		}
		m := hdr[1]
		if m == 0xFF {
			pos++
			continue
		}
		if m == 0xD9 || m == 0xDA {
			break
		}
		if m >= 0xD0 && m <= 0xD7 || m == 0x01 {
			pos += 2
			continue
		}
		segLen := int64(binary.BigEndian.Uint16(hdr[2:]))
		if segLen < 2 || pos+2+segLen > size {
			return fmt.Errorf("corrupt JPEG segment at %d", pos)
		}
		seg := make([]byte, segLen-2)
		if _, err := r.ReadAt(seg, pos+4); err != nil {
			return err
		}
		switch {
		case m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC:
			if len(seg) >= 6 {
				in.BitDepth = int(seg[0])
				in.Height = int(binary.BigEndian.Uint16(seg[1:]))
				in.Width = int(binary.BigEndian.Uint16(seg[3:]))
				nc := int(seg[5])
				in.JPEG.Progressive = m == 0xC2 || m == 0xC6 || m == 0xCA || m == 0xCE
				switch nc {
				case 1:
					in.ColorModel = "Gray"
				case 3:
					in.ColorModel = "YCbCr"
				case 4:
					in.ColorModel = "CMYK"
				}
				if nc >= 3 && len(seg) >= 6+3*nc {
					h0, v0 := seg[7]>>4, seg[7]&15
					h1, v1 := seg[10]>>4, seg[10]&15
					switch {
					case h0 == h1 && v0 == v1:
						in.JPEG.Subsampling = "4:4:4"
					case h0 == 2*h1 && v0 == 2*v1:
						in.JPEG.Subsampling = "4:2:0"
					case h0 == 2*h1 && v0 == v1:
						in.JPEG.Subsampling = "4:2:2"
					case h0 == 4*h1 && v0 == v1:
						in.JPEG.Subsampling = "4:1:1"
					default:
						in.JPEG.Subsampling = fmt.Sprintf("%dx%d/%dx%d", h0, v0, h1, v1)
					}
				} else if nc == 1 {
					in.JPEG.Subsampling = "gray"
				}
			}
		case m == 0xDB:
			if q := estimateQuality(seg); q > 0 && in.JPEG.Quality == 0 {
				in.JPEG.Quality = q
			}
		case m == 0xE1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")):
			readExif(seg[6:], in)
		case m == 0xE2 && bytes.HasPrefix(seg, []byte("ICC_PROFILE\x00")) && len(seg) > 14:
			iccChunks = append(iccChunks, seg[12:]) // seq, count, data
		}
		pos += 2 + segLen
	}
	if len(iccChunks) > 0 {
		slices.SortStableFunc(iccChunks, func(a, b []byte) int { return int(a[0]) - int(b[0]) })
		var prof []byte
		for _, c := range iccChunks {
			prof = append(prof, c[2:]...)
		}
		in.ICC = parseICC(prof)
	}
	if in.Width == 0 {
		return fmt.Errorf("no frame header found")
	}
	return nil
}

// estimateQuality inverts IJG table scaling on the first luminance table:
// S = 100·Σq/Σstd, then quality = (200−S)/2 for S ≤ 100, else 5000/S.
func estimateQuality(seg []byte) int {
	for len(seg) > 0 {
		pq, id := seg[0]>>4, seg[0]&15
		n := 64 * (1 + int(pq))
		if len(seg) < 1+n {
			return 0
		}
		if id == 0 {
			var sum float64
			for i := 0; i < 64; i++ {
				v := int(seg[1+i])
				if pq == 1 {
					v = int(binary.BigEndian.Uint16(seg[1+2*i:]))
				}
				sum += float64(v)
			}
			var std float64
			for _, v := range stdLumaQ {
				std += float64(v)
			}
			s := 100 * sum / std
			q := 5000 / s
			if s <= 100 {
				q = (200 - s) / 2
			}
			return int(math.Round(min(max(q, 1), 100)))
		}
		seg = seg[1+n:]
	}
	return 0
}

// readExif parses an Exif TIFF block (from a JPEG APP1 or PNG eXIf).
func readExif(t []byte, in *Info) {
	tf, err := raw.ParseTIFF(bytes.NewReader(t), int64(len(t)), 0)
	if err != nil {
		return
	}
	ifd0, err := tf.IFD(tf.First)
	if err != nil {
		return
	}
	var m raw.Meta
	raw.ReadMeta(ifd0, &m)
	in.EXIF = &EXIF{Make: m.Make, Model: m.Model, Lens: m.Lens, ISO: m.ISO, ExposureTime: m.ExposureTime,
		FNumber: m.FNumber, FocalLength: m.FocalLength, DateTime: m.DateTime}
	if o, ok := ifd0.Uint(raw.TagOrientation); ok && o >= 1 && o <= 8 {
		in.Orientation = int(o)
	}
	for _, ex := range ifd0.Sub(raw.TagExifIFD) {
		if cs, ok := ex.Uint(0xA001); ok && in.ColorSpace == "unknown" {
			switch cs {
			case 1:
				in.ColorSpace = "srgb"
			case 2:
				in.ColorSpace = "adobe-rgb"
			}
		}
	}
}

// parseICC reads the header and the description tag of an ICC profile.
func parseICC(p []byte) *ICCInfo {
	info := parseICCHeader(p)
	if prof, err := icc.Parse(p); err == nil {
		info.Usable, info.SRGB = true, prof.IsSRGB()
		if prof.Description != "" {
			info.Description = prof.Description
		}
	}
	return info
}

// parseICCHeader reads the version, data space and description of any
// ICC profile (also the LUT-based ones icc.Parse rejects).
func parseICCHeader(p []byte) *ICCInfo {
	info := &ICCInfo{Bytes: len(p)}
	if len(p) < 132 {
		return info
	}
	info.Version = fmt.Sprintf("%d.%d", p[8], p[9]>>4)
	info.Space = strings.TrimSpace(string(p[16:20]))
	n := int(binary.BigEndian.Uint32(p[128:]))
	for i := 0; i < n && 132+12*i+12 <= len(p); i++ {
		e := p[132+12*i:]
		if string(e[:4]) != "desc" {
			continue
		}
		off, sz := int(binary.BigEndian.Uint32(e[4:])), int(binary.BigEndian.Uint32(e[8:]))
		if off < 0 || sz < 12 || off+sz > len(p) {
			break
		}
		t := p[off : off+sz]
		switch string(t[:4]) {
		case "desc": // ICC v2 textDescriptionType: count + ASCII
			cnt := int(binary.BigEndian.Uint32(t[8:]))
			if 12+cnt <= len(t) {
				info.Description = strings.TrimRight(string(t[12:12+cnt]), "\x00 ")
			}
		case "mluc": // ICC v4: first record, UTF-16BE
			if len(t) >= 28 {
				l, o := int(binary.BigEndian.Uint32(t[20:])), int(binary.BigEndian.Uint32(t[24:]))
				if o+l <= len(t) {
					u := make([]uint16, l/2)
					for k := range u {
						u[k] = binary.BigEndian.Uint16(t[o+2*k:])
					}
					info.Description = strings.TrimRight(string(utf16.Decode(u)), "\x00 ")
				}
			}
		}
		break
	}
	return info
}

// probePNG walks the chunks up to the first IDAT.
func probePNG(r io.ReaderAt, size int64, in *Info) error {
	pos := int64(8)
	h := make([]byte, 8)
	for pos+8 <= size {
		if _, err := r.ReadAt(h, pos); err != nil {
			return err
		}
		n, typ := int64(binary.BigEndian.Uint32(h)), string(h[4:])
		if n > size-pos-12 {
			return fmt.Errorf("corrupt PNG chunk %q", typ)
		}
		if typ == "IDAT" || typ == "IEND" {
			break
		}
		if typ == "IHDR" || typ == "iCCP" || typ == "sRGB" || typ == "eXIf" {
			data := make([]byte, n)
			if _, err := r.ReadAt(data, pos+8); err != nil {
				return err
			}
			switch typ {
			case "IHDR":
				if len(data) >= 10 {
					in.Width = int(binary.BigEndian.Uint32(data))
					in.Height = int(binary.BigEndian.Uint32(data[4:]))
					in.BitDepth = int(data[8])
					in.ColorModel = map[byte]string{0: "Gray", 2: "RGB", 3: "Palette", 4: "GrayA", 6: "RGBA"}[data[9]]
				}
			case "sRGB":
				in.ColorSpace = "srgb"
			case "iCCP":
				if i := bytes.IndexByte(data, 0); i > 0 && i+2 <= len(data) {
					zr, err := zlib.NewReader(bytes.NewReader(data[i+2:]))
					if err == nil {
						prof, _ := io.ReadAll(io.LimitReader(zr, 16<<20))
						in.ICC = parseICC(prof)
						if in.ICC.Description == "" {
							in.ICC.Description = string(data[:i])
						}
					}
				}
			case "eXIf":
				readExif(data, in)
			}
		}
		pos += 12 + n
	}
	if in.Width == 0 {
		return fmt.Errorf("no IHDR chunk")
	}
	return nil
}

// probeTIFF reads a plain (non-raw) TIFF's first IFD.
func probeTIFF(r io.ReaderAt, size int64, in *Info) error {
	tf, err := raw.ParseTIFF(r, size, 0)
	if err != nil {
		return err
	}
	ifd, err := tf.IFD(tf.First)
	if err != nil {
		return err
	}
	w, _ := ifd.Uint(raw.TagImageWidth)
	h, _ := ifd.Uint(raw.TagImageLength)
	in.Width, in.Height = int(w), int(h)
	if b := ifd.Uints(raw.TagBitsPerSample); len(b) > 0 {
		in.BitDepth = int(b[0])
	}
	if o, ok := ifd.Uint(raw.TagOrientation); ok {
		in.Orientation = int(o)
	}
	var m raw.Meta
	raw.ReadMeta(ifd, &m)
	if m.Make != "" || m.Model != "" || m.ISO != 0 {
		in.EXIF = &EXIF{Make: m.Make, Model: m.Model, Lens: m.Lens, ISO: m.ISO, ExposureTime: m.ExposureTime,
			FNumber: m.FNumber, FocalLength: m.FocalLength, DateTime: m.DateTime}
	}
	if b, ok := ifd.Bytes(34675); ok { // InterColorProfile
		in.ICC = parseICC(b)
	}
	return nil
}

// probeRaw uses the raw decoders in metadata-only mode.
func probeRaw(path string, in *Info) error {
	im, err := raw.DecodeFile(path, raw.Options{MetaOnly: true})
	if err != nil {
		return err
	}
	m := im.Meta
	in.Format = m.Format
	in.Width, in.Height = im.Crop.Dx(), im.Crop.Dy()
	if in.Width == 0 {
		in.Width, in.Height = im.W, im.H
	}
	in.Orientation = im.Orientation
	in.BitDepth = m.BitsPerSample
	in.ColorModel = "CFA"
	if im.Channels == 3 {
		in.ColorModel = "linear RGB"
	}
	in.ColorSpace = "camera"
	in.EXIF = &EXIF{Make: m.Make, Model: m.Model, Lens: m.Lens, ISO: m.ISO, ExposureTime: m.ExposureTime,
		FNumber: m.FNumber, FocalLength: m.FocalLength, DateTime: m.DateTime}
	ri := &RawInfo{Format: m.Format, Compression: m.Compression, BitsPerSample: m.BitsPerSample,
		WhiteLevel: im.White, BlackLevel: im.Black[0], AsShotWB: im.WB, BaselineExposure: im.BaselineExposure,
		Crop: [4]int{im.Crop.Min.X, im.Crop.Min.Y, im.Crop.Dx(), im.Crop.Dy()}, PreviewBytes: im.PreviewLength}
	if im.Channels == 1 && im.CFAW > 0 {
		var sb strings.Builder
		for y := 0; y < im.CFAH; y++ {
			for x := 0; x < im.CFAW; x++ {
				sb.WriteByte("RGB"[im.CFA[y][x]%3])
			}
		}
		ri.CFA = sb.String()
	}
	in.Raw = ri
	return nil
}
