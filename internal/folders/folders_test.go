package folders

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRootNeverEscapes(t *testing.T) {
	root, err := New(filepath.Join(t.TempDir(), "dati"))
	if err != nil {
		t.Fatal(err)
	}
	made, err := root.Make(".", `An:ime / due`)
	if err != nil || made != "Anime due" {
		t.Fatalf("%q %v", made, err)
	}
	for _, name := range []string{"..", "../..", "Anime due/../.."} {
		if got, err := root.Enter(".", name); err == nil {
			t.Errorf("Enter(%q) = %q, attesa un errore", name, got)
		}
	}
	for _, name := range []string{"..", ".", "", "///"} {
		if got, err := root.Make(".", name); err == nil {
			t.Errorf("Make(%q) = %q, attesa un errore", name, got)
		}
	}
	for name, want := range map[string]string{"Anime due": "Anime due", "": ".", "/": ".", "/Anime due": "Anime due", "Anime due/..": ".", "/../..": "."} {
		if got, err := root.Enter(".", name); err != nil || got != want {
			t.Errorf("Enter(%q) = %q, %v", name, got, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root.Path(), "b.mkv"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dirs, files, err := root.List(".")
	if err != nil || len(dirs) != 1 || len(files) != 1 || !root.Exists("b.mkv") || root.Exists("../dati/b.mkv") {
		t.Fatal(dirs, files, err)
	}
}
