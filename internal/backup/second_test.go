package backup

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

// What has no second copy comes first by the user's rating, whatever part of
// the list the report is about, and then the smaller ones.
func TestSecond(t *testing.T) {
	data := t.TempDir()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", data)
	seasonstest.Serve(t, &seasons.APIURL)
	archive.SetBackupRemotes([]string{"gdrive:Animes", "other:More"})
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })

	const mod = 1700000000
	cs := boxes()
	for i := range cs {
		c := &cs[i]
		c.sign = fmt.Sprintf("%s|%d|%d|", c.Target, mod, c.Size)
		if c.Name == "86.tar.enc" { // half of it was added later, on the other remote
			c.sign = fmt.Sprintf("%s|%d|%d|other:More/86.part2.tar.enc|%d|%d|", c.Target, mod, c.Size-1000, mod, 1000)
		}
	}
	r := Identify(t.Context(), cs, anime(), false).Report(mal.MatchAgainstCatalog(list(), anime()), func(string) bool { return false })

	keep := func(name string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(filepath.Join(data, name), raw, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	tell := func(s *Second) (out []string) {
		for _, l := range s.Lacks {
			text := fmt.Sprintf("%d %s", l.Score, strings.TrimSuffix(l.Name, ".tar.enc"))
			if l.Old {
				text += " old"
			}
			out = append(out, text)
		}
		return out
	}
	size := func(name string) int64 {
		i := slices.IndexFunc(cs, func(c Container) bool { return c.Name == name+".tar.enc" })
		return cs[i].Size
	}

	s := r.Second("/mnt/x/Anime")
	all := []string{"10 Higurashi_1", "10 86", "10 When_They_Cry", "9 Re_Zero_Directors_Cut[SOURCE]", "8 Re_Zero_Memory_Snow", "7 KJ",
		"0 Yosuga", "0 Old", "0 TNK", "0 Weathering_with_You", "0 Chuu"}
	if got := tell(s); !slices.Equal(got, all) || !s.At.IsZero() || s.Have != 0 || s.Size != 0 || s.Need != r.Size || len(s.Damaged) != 0 {
		t.Errorf("without a second copy: %q, %+v", got, s)
	}
	if got := s.Targets(); len(got) != len(all) || got[0] != "gdrive:Animes/Higurashi_1.tar.enc" {
		t.Errorf("to copy: %q", got)
	}
	if l := s.Lacks[1]; l.Anime != "86 Eighty-Six" || l.Need != l.Size {
		t.Errorf("of 86: %+v", l)
	}

	// Some are there: one as it was before, one without its second part, and one
	// that the disk changed.
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	file := func(name string, size int64) map[string]any {
		return map[string]any{"p": name + ".tar.enc", "s": size, "m": mod, "o": mod}
	}
	keep("second.json", []any{map[string]any{"root": "/mnt/y", "at": at}, map[string]any{"root": "/mnt/x/Anime", "at": at, "files": []any{
		file("Higurashi_1", size("Higurashi_1")), file("86", size("86")-1000), file("KJ", size("KJ")-1), file("TNK", size("TNK")), file("Chuu", size("Chuu")), file("Other", 5),
	}}})
	sign := func(target string, size int64) string { return fmt.Sprintf("%s|%d|%d", target, size, int64(mod)) }
	keep("checked.json", map[string]any{
		sign("/mnt/x/Anime/TNK.tar.enc", size("TNK")):        map[string]any{"at": at, "defect": "isn't the same any more"},
		sign("gdrive:Animes/Chuu.tar.enc", size("Chuu")):     map[string]any{"at": at, "defect": "ep2.mkv is missing"},
		sign("gdrive:Animes/Yosuga.tar.enc", size("Yosuga")): map[string]any{"at": at},
		sign("gdrive:Animes/Old.tar.enc", size("Old")+1):     map[string]any{"at": at, "defect": "from when it was another"},
		sign("/mnt/x/Anime/Chuu.tar.enc", size("Chuu")):      map[string]any{"at": at, "defect": "ep2.mkv is missing"},
		sign("/mnt/x/Anime/Other.tar.enc", 5):                map[string]any{"at": at, "defect": "of one that the backup lacks"},
	})
	s = r.Second("/mnt/x/Anime/")
	want := []string{"10 86 old", "10 When_They_Cry", "9 Re_Zero_Directors_Cut[SOURCE]", "8 Re_Zero_Memory_Snow", "7 KJ old", "0 Yosuga", "0 Old", "0 TNK old", "0 Weathering_with_You"}
	if got := tell(s); !slices.Equal(got, want) || !s.At.Equal(at) || s.Have != 2 || s.Size != size("Higurashi_1")+size("Chuu") {
		t.Errorf("with some there: %q, %+v", got, s)
	}
	if s.Lacks[0].Need != 1000 || s.Need != 1000+size("When_They_Cry")+size("Re_Zero_Directors_Cut[SOURCE]")+size("Re_Zero_Memory_Snow")+size("KJ")+size("Yosuga")+size("Old")+size("TNK")+size("Weathering_with_You") {
		t.Errorf("needs %d for the first, %d for all", s.Lacks[0].Need, s.Need)
	}
	var damaged []string
	for _, d := range s.Damaged {
		damaged = append(damaged, fmt.Sprintf("%s %v %s", d.Name, d.Second, d.Defect))
	}
	if want := []string{"TNK.tar.enc true isn't the same any more", "Chuu.tar.enc false ep2.mkv is missing", "Chuu.tar.enc true ep2.mkv is missing"}; !slices.Equal(damaged, want) {
		t.Errorf("damaged: %q", damaged)
	}

	// Another place has nothing of it.
	if s := r.Second("another:Folder"); len(s.Lacks) != len(all) || !s.At.IsZero() || len(s.Damaged) != 1 {
		t.Errorf("at another place: %+v", s)
	}

	// Of videos that were damaged before, only those that a container still shows,
	// under the names they have now.
	keep("checked.json", map[string]any{
		sign("gdrive:Animes/86.tar.enc", size("86")-1000): map[string]any{"at": at, "looked": true, "videos": []any{
			map[string]any{"path": "was/a.mkv", "size": 11, "wrong": "damaged"}, map[string]any{"path": "b.mkv", "size": 12, "wrong": "damaged"}}},
		sign("other:More/86.part2.tar.enc", 1000):      map[string]any{"at": at, "looked": true, "videos": []any{map[string]any{"path": "c.mkv", "size": 13, "wrong": "damaged"}}},
		sign("gdrive:Animes/Old.tar.enc", size("Old")): map[string]any{"at": at, "looked": true, "videos": []any{map[string]any{"path": "d.mkv", "size": 14, "wrong": "damaged"}}},
	})
	r.inv.Containers = slices.Clone(r.inv.Containers)
	for i := range r.inv.Containers {
		switch c := &r.inv.Containers[i]; c.Name {
		case "86.tar.enc":
			c.Read, c.Files = true, []File{{Path: "now/a.mkv", Size: 11}, {Path: "c.mkv", Size: 13}, {Path: "b.mkv", Size: 99}}
		case "Old.tar.enc":
			c.Read, c.Files = false, nil // so nobody knows
		}
	}
	videos := make(map[string]bool)
	for _, v := range r.Second("").Videos {
		videos[v.Name+" "+v.Video.String()] = true
		if v.Name == "86.tar.enc" && v.Video.Size == 11 && v.Video.Path != "now/a.mkv" {
			t.Errorf("it is told of as %s", v.Video.Path)
		}
	}
	if want := map[string]bool{"86.tar.enc a.mkv: damaged": true, "86.tar.enc c.mkv: damaged": true, "Old.tar.enc d.mkv: damaged": true}; !maps.Equal(videos, want) {
		t.Errorf("damaged videos: %v", videos)
	}
}
