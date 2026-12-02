package lists

import (
	"path/filepath"
	"testing"
)

func TestListSaveLoadAddRemove(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANICLI_DATA_DIR", tmp)
	t.Setenv("ANICLI_CONFIG_DIR", tmp)

	p, err := Save("favoritos", []string{
		"Animes/Letra N/Naruto",
		"Animes/Letra B/Bleach",
		"Animes/Letra N/Naruto", // dup
	})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p) != "favoritos.txt" {
		t.Fatalf("unexpected path: %s", p)
	}
	items, err := Load("favoritos")
	if err != nil || len(items) != 2 {
		t.Fatalf("Load = (%v, %v)", items, err)
	}
	_, count, err := Add("favoritos", []string{"Animes/Letra R/Re-Zero"})
	if err != nil || count != 3 {
		t.Fatalf("Add = (%d, %v)", count, err)
	}
	removed, err := Remove("favoritos", []string{"Animes/Letra B/Bleach"})
	if err != nil || removed != 1 {
		t.Fatalf("Remove = (%d, %v)", removed, err)
	}
	saved, err := ListSaved()
	if err != nil || len(saved) != 1 || saved[0].Count != 2 {
		t.Fatalf("ListSaved = (%+v, %v)", saved, err)
	}
}
