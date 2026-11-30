package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "faces.json")
	os.WriteFile(path, []byte(`{"a.jpg": [0.1, 0.2, 0.3, 0.4], "b": [0.5, 0.5, 0.9, 0.9], "dir/c.jpg": [0, 0, 1, 1]}`), 0o644)
	faces, err := loadFaces(path)
	if err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]float64{"photos/a.jpg": 0.1, "b.jpg": 0.5, "dir/c.jpg": 0} {
		b := faceFor(faces, f)
		if b == nil || b[0] != want {
			t.Errorf("faceFor(%q) = %v, want x0 %g", f, b, want)
		}
	}
	if faceFor(faces, "d.jpg") != nil {
		t.Error("faceFor(d.jpg) should be nil")
	}
	os.WriteFile(path, []byte(`{"a.jpg": [0.5, 0.2, 0.4, 0.6]}`), 0o644)
	if _, err := loadFaces(path); err == nil {
		t.Error("an inverted box should be rejected")
	}
}
