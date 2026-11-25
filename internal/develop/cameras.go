package develop

import "strings"

// camMatrix is one entry of the built-in colour matrix table
// (cameras_cddl.go): an XYZ(D65)→camera matrix times 10000, for the models
// of maker Make whose name starts with Prefix.
type camMatrix struct {
	Make, Prefix string
	M            [9]int32
}

// makers maps substrings of the EXIF Make tag (lower case) to the maker
// names used in the table. The first match wins.
var makers = []struct{ key, name string }{
	{"canon", "Canon"},
	{"nikon", "Nikon"},
	{"sony", "Sony"},
	{"panasonic", "Panasonic"},
	{"fujifilm", "Fujifilm"},
	{"fuji", "Fujifilm"},
	{"om digital", "Olympus"},
	{"olympus", "Olympus"},
	{"hasselblad", "Hasselblad"},
	{"samsung", "Samsung"},
	{"pentax", "Pentax"},
	{"asahi", "Pentax"},
	{"ricoh", "Ricoh"},
	{"leica", "Leica"},
	{"leaf", "Leaf"},
	{"kodak", "Kodak"},
	{"phase one", "PhaseOne"},
	{"phaseone", "PhaseOne"},
	{"sigma", "Sigma"},
	{"minolta", "Minolta"},
	{"casio", "Casio"},
	{"apple", "Apple"},
	{"gopro", "GoPro"},
	{"htc", "HTC"},
	{"motorola", "Motorola"},
	{"mamiya", "Mamiya"},
	{"sinar", "Sinar"},
	{"dxo", "DXO"},
	{"epson", "Epson"},
	{"polaroid", "Polaroid"},
	{"contax", "Contax"},
	{"yi ", "YI"},
}

// canonAlias maps Canon's regional model names (North America "Rebel",
// Japan "Kiss") to the European names used in the table.
var canonAlias = map[string]string{
	"EOS DIGITAL REBEL XTI": "EOS 400D", "EOS KISS DIGITAL X": "EOS 400D",
	"EOS DIGITAL REBEL XT": "EOS 350D", "EOS KISS DIGITAL N": "EOS 350D",
	"EOS DIGITAL REBEL": "EOS 300D", "EOS KISS DIGITAL": "EOS 300D",
	"EOS REBEL XSI": "EOS 450D", "EOS KISS X2": "EOS 450D",
	"EOS REBEL XS": "EOS 1000D", "EOS KISS F": "EOS 1000D",
	"EOS REBEL T1I": "EOS 500D", "EOS KISS X3": "EOS 500D",
	"EOS REBEL T2I": "EOS 550D", "EOS KISS X4": "EOS 550D",
	"EOS REBEL T3I": "EOS 600D", "EOS KISS X5": "EOS 600D",
	"EOS REBEL T3": "EOS 1100D", "EOS KISS X50": "EOS 1100D",
	"EOS REBEL T4I": "EOS 650D", "EOS KISS X6I": "EOS 650D",
	"EOS REBEL T5I": "EOS 700D", "EOS KISS X7I": "EOS 700D",
	"EOS REBEL T5": "EOS 1200D", "EOS KISS X70": "EOS 1200D", "EOS HI": "EOS 1200D",
	"EOS REBEL SL1": "EOS 100D", "EOS KISS X7": "EOS 100D",
	"EOS REBEL T6I": "EOS 750D", "EOS KISS X8I": "EOS 750D",
	"EOS REBEL T6S": "EOS 760D", "EOS 8000D": "EOS 760D",
	"EOS REBEL T6": "EOS 1300D", "EOS KISS X80": "EOS 1300D",
	"EOS REBEL T7I": "EOS 800D", "EOS KISS X9I": "EOS 800D",
	"EOS REBEL SL2": "EOS 200D", "EOS KISS X9": "EOS 200D",
	"EOS 9000D":    "EOS 77D",
	"EOS REBEL T7": "EOS 1500D", "EOS 2000D": "EOS 1500D", "EOS KISS X90": "EOS 1500D",
	"EOS REBEL T100": "EOS 3000D", "EOS 4000D": "EOS 3000D",
	"EOS REBEL T8I": "EOS 850D", "EOS KISS X10I": "EOS 850D",
	"EOS REBEL SL3": "EOS 250D", "EOS KISS X10": "EOS 250D", "EOS 200D II": "EOS 250D",
	"EOS KISS M2": "EOS M50 Mark II", "EOS KISS M": "EOS M50",
}

// normaliseCamera returns the table maker name and the model with the
// maker's name stripped and regional aliases resolved.
func normaliseCamera(mk, model string) (string, string) {
	lmk := strings.ToLower(strings.TrimSpace(mk))
	lmodel := strings.ToLower(strings.TrimSpace(model))
	name := ""
	for _, m := range makers {
		if strings.Contains(lmk+" ", m.key) {
			name = m.name
			break
		}
	}
	// Pentax bodies made by Ricoh say "RICOH IMAGING" but "PENTAX K-1".
	if strings.HasPrefix(lmodel, "pentax") {
		name = "Pentax"
	}
	model = strings.TrimSpace(model)
	// Strip a leading maker word: "Canon EOS R6", "NIKON D850",
	// "PENTAX K-1", "LEICA Q2".
	for _, p := range []string{strings.ToLower(name), firstWord(lmk)} {
		if p != "" && len(model) > len(p) && strings.HasPrefix(strings.ToLower(model), p+" ") {
			model = strings.TrimSpace(model[len(p)+1:])
		}
	}
	switch name {
	case "Canon":
		if a, ok := canonAlias[strings.ToUpper(model)]; ok {
			model = a
		}
	case "Panasonic", "Leica":
		if a, ok := panasonicAlias[model]; ok {
			model = a
			name = "Panasonic"
		}
	}
	return name, model
}

func firstWord(s string) string {
	if i := strings.IndexAny(s, " ,"); i >= 0 {
		return s[:i]
	}
	return s
}

// lookupMatrix finds the built-in XYZ→camera matrix for a camera. The
// first table entry of the maker whose prefix starts the model wins (the
// table lists longer, more specific names first).
func lookupMatrix(mk, model string) (mat3, bool) {
	name, model := normaliseCamera(mk, model)
	if name == "" {
		return mat3{}, false
	}
	lm := strings.ToLower(model)
	for _, e := range adobeCoeff {
		if e.Make != name || !strings.HasPrefix(lm, strings.ToLower(e.Prefix)) {
			continue
		}
		if e.M[0] == 0 {
			return mat3{}, false
		}
		var m mat3
		for i, v := range e.M {
			m[i/3][i%3] = float64(v) / 10000
		}
		return m, true
	}
	return mat3{}, false
}
