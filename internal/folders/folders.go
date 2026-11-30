// Package folders gestisce le cartelle di destinazione, senza mai uscire dalla radice.
package folders

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ErrOutside segnala un percorso fuori dalla radice.
var ErrOutside = errors.New("non si può uscire dalla cartella principale")

// Root è la cartella sotto cui si scarica tutto.
type Root struct{ path string }

// New accetta la cartella radice, creandola se manca.
func New(path string) (Root, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return Root{}, err
	}
	return Root{absolute}, os.MkdirAll(absolute, 0o755)
}

// Path è la radice sul disco.
func (r Root) Path() string { return r.path }

// Abs converte un percorso relativo alla radice.
func (r Root) Abs(relative string) (string, error) {
	relative = filepath.Clean(relative)
	if !filepath.IsLocal(relative) {
		return "", ErrOutside
	}
	return filepath.Join(r.path, relative), nil
}

// Enter restituisce il percorso di name a partire da current, se è una cartella esistente.
// Un name che inizia con / riparte dalla radice; vuoto torna alla radice.
func (r Root) Enter(current, name string) (string, error) {
	name = strings.TrimSpace(name)
	target := "."
	if strings.HasPrefix(name, "/") {
		target = filepath.Clean("." + filepath.Clean(name))
	} else if name != "" {
		target = filepath.Join(current, name)
	}
	absolute, err := r.Abs(target)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absolute)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("la cartella «%s» non esiste", name)
	}
	return filepath.Clean(target), nil
}

// Make crea una sottocartella di current e restituisce il suo percorso.
func (r Root) Make(current, name string) (string, error) {
	name = Clean(name)
	if name == "" || name == "." || name == ".." {
		return "", errors.New("nome della cartella non valido")
	}
	target := filepath.Join(current, name)
	absolute, err := r.Abs(target)
	if err != nil {
		return "", err
	}
	return target, os.MkdirAll(absolute, 0o755)
}

// List restituisce cartelle e file di un percorso, in ordine alfabetico.
func (r Root) List(current string) (dirs, files []string, err error) {
	absolute, err := r.Abs(current)
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(absolute)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		info, err := os.Stat(filepath.Join(absolute, entry.Name()))
		if err == nil && info.IsDir() {
			dirs = append(dirs, entry.Name())
		} else {
			files = append(files, entry.Name())
		}
	}
	for _, names := range [][]string{dirs, files} {
		slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	}
	return dirs, files, nil
}

// Exists indica se c'è già un file con quel percorso.
func (r Root) Exists(relative string) bool {
	absolute, err := r.Abs(relative)
	if err != nil {
		return false
	}
	_, err = os.Stat(absolute)
	return err == nil
}

var (
	forbidden = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)
	spaces    = regexp.MustCompile(` +`)
)

// Clean toglie da un nome i caratteri non ammessi.
func Clean(name string) string {
	return strings.TrimSpace(spaces.ReplaceAllString(forbidden.ReplaceAllString(name, ""), " "))
}
