package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/tosho"
)

// relCLI runs `anicli releases` against made-up sites.
type relCLI struct {
	t     *testing.T
	sites *releasestest.Sites
	rang  []string
}

func newRelCLI(t *testing.T) *relCLI {
	t.Helper()
	for _, env := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR", "ANICLI_CACHE_DIR"} {
		t.Setenv(env, t.TempDir())
	}
	seasonstest.Serve(t, &seasons.APIURL)
	seadextest.Serve(t)
	r := &relCLI{t: t, sites: releasestest.Serve(t, releasestest.Addresses{Feed: &tosho.FeedURL, Arm: &releases.ArmURL, AniZip: &releases.AniZipURL})}
	s := config.DefaultSettings()
	s.NyaaBaseURL = r.sites.URL
	if err := config.Save(s); err != nil {
		t.Fatal(err)
	}
	old := sound
	sound = func(title, text string) { r.rang = append(r.rang, title) }
	t.Cleanup(func() { sound = old })
	return r
}

// run returns what `anicli releases args…` writes to its output, and beside
// it.
func (r *relCLI) run(wantErr, typed string, args ...string) (out, beside string) {
	r.t.Helper()
	var o, e strings.Builder
	cmd := NewRootCmd(nil)
	cmd.SetArgs(append([]string{"releases"}, args...))
	cmd.SetIn(strings.NewReader(typed))
	cmd.SetOut(&o)
	cmd.SetErr(&e)
	if err := cmd.ExecuteContext(r.t.Context()); (err != nil) != (wantErr != "") || err != nil && !strings.Contains(err.Error(), wantErr) {
		r.t.Fatalf("%q: %v, want %q", args, err, wantErr)
	}
	return o.String(), e.String()
}

func (r *relCLI) says(want string, args ...string) {
	r.t.Helper()
	if out, _ := r.run("", "", args...); out != want {
		r.t.Errorf("%q says\n%s\nwant\n%s", args, out, want)
	}
}

func TestReleasesCommand(t *testing.T) {
	r := newRelCLI(t)
	r.says("Nothing yet. Example: anicli releases add mushoku tensei 3\n")
	r.run(`nothing is called "xyz"`, "", "add", "xyz")
	r.run("isn't a number of the list", "9\n", "add", "re:zero", "3rd")
	r.run("nothing was chosen", "", "add", "re:zero", "3rd")

	// Of those with that name, the second. Its raw doesn't do.
	r.sites.Post(releasestest.Torrent{Title: "[H-Raws] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [BD 1080p]", Cat: "1_4", Files: 16, Size: 90 << 30, Seeders: 5, At: time.Now().Add(-50 * time.Hour)})
	_, asked := r.run("", "\n", "add", "re:zero", "kara", "3rd", "--words", "")
	if !strings.Contains(asked, " 1. Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season\n    Series · 10/2024 · 16 ep. · mal:54857\n 2. ") || !strings.HasSuffix(asked, "Which one? [1] ") {
		t.Errorf("asks\n%s", asked)
	}
	const name = "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season"
	r.says(" 1. " + name + "\n    For now: no subtitles\n")
	r.says(name+" is on the list already.\n", "add", "https://myanimelist.net/anime/54857/ReZero")
	r.says(name+" is on the list already.\nTo change what will do: anicli releases set 1 …\n", "add", "mal:54857", "--web")
	if len(r.rang) != 0 {
		t.Errorf("rang %q", r.rang)
	}

	// It comes out: said once, and as new until it was seen.
	r.says("", "check")
	r.sites.Post(releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [Dual Audio 10bit BD1080p][HEVC-x265]", Files: 18, Size: 8 << 30, Seeders: 80, At: time.Now().Add(-3 * time.Hour)})
	out, _ := r.run("", "", "check")
	if !strings.HasPrefix(out, "Out: "+name+"\n  [DB] Re:Zero") || !strings.Contains(out, "\n  [DB] BD 1080p") || !strings.Contains(out, " · 8.0 GiB · S:80 · 3 h ago\n") || !strings.Contains(out, "\n  anicli download \"nyaa:"+r.sites.URL+"/view/") {
		t.Errorf("says\n%s", out)
	}
	if len(r.rang) != 1 || r.rang[0] != "Out: "+name {
		t.Errorf("rang %q", r.rang)
	}
	r.says("", "check")
	if out, _ := r.run("", ""); !strings.HasPrefix(out, " 1. "+name+"\n    Out · new\n    [DB] BD") {
		t.Errorf("lists\n%s", out)
	}
	if out, _ := r.run("", ""); !strings.HasPrefix(out, " 1. "+name+"\n    Out\n") {
		t.Errorf("still new:\n%s", out)
	}
	out, _ = r.run("", "", "show", "3rd season")
	if !strings.HasPrefix(out, name+"\nWill do: BD\nLooked for now\n\n[DB] Re:Zero") || !strings.Contains(out, "[H-Raws] ") || !strings.Contains(out, " · won't do: no subtitles\n") {
		t.Errorf("shows\n%s", out)
	}

	// For other programs.
	var list []struct {
		Name, State string
		MAL         int64
		Releases    []struct {
			Kind, Target string
			WhyNot       string `json:"why_not"`
		}
	}
	out, _ = r.run("", "", "--json")
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 || list[0].State != "out" || list[0].MAL != 54857 || len(list[0].Releases) != 2 || list[0].Releases[0].WhyNot != "" || list[0].Releases[1].WhyNot != "no subtitles" {
		t.Errorf("%v: %s", err, out)
	}

	r.run("say what to change", "", "set", "1")
	r.says(name+": now waits for BD, or complete WEB · -dual\n", "set", "1", "--web", "--words", " -dual ")
	if out, _ := r.run("", ""); !strings.Contains(out, "For now: ") {
		t.Errorf("it still does:\n%s", out)
	}
	r.says(name+": now waits for BD, discs too, without subtitles or in another language\n", "set", "1", "--web=false", "--any", "--words=")
	if out, _ := r.run("", ""); !strings.Contains(out, "Out: 2 releases") {
		t.Errorf("the raw doesn't do:\n%s", out)
	}
	r.says(name+": you have it, not looked for any more\n", "got", "1")
	r.says(" 1. " + name + "\n    You have it\n")
	r.sites.Asked()
	r.says("", "check")
	if asked := r.sites.Asked(); len(asked) != 0 {
		t.Errorf("asked %q for what the user has", asked)
	}
	r.says(name+": waited for again\n", "got", "1", "--undo")
	r.run(`"2" isn't on the list`, "", "rm", "2")

	// Downloaded: nothing else to wait for.
	list = nil
	out, _ = r.run("", "", "--json")
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	var told strings.Builder
	gotReleases(&told, []string{list[0].Releases[0].Target})
	if want := "You have " + name + ": not looked for any more (anicli releases).\n"; told.String() != want {
		t.Errorf("says %q, want %q", told.String(), want)
	}
	r.says(name+": is off the list\n", "rm", "re:zero")
	r.says("Nothing yet. Example: anicli releases add mushoku tensei 3\n")
}

// The sites may not answer: what does is used, and none is an error, for who
// runs this by the clock.
func TestReleasesCommandWithoutTheSites(t *testing.T) {
	r := newRelCLI(t)
	r.run("", "", "add", "mal:54857")
	r.sites.Down("nyaa", 503)
	if _, beside := r.run("", "", "check"); !strings.Contains(beside, "Nyaa") {
		t.Errorf("says %q", beside)
	}
	r.sites.Down("tosho", 503)
	if out, beside := r.run("no site answered", "", "check"); out != "" || !strings.Contains(beside, "AnimeTosho") {
		t.Errorf("says %q, and %q", out, beside)
	}
	seasons.APIURL = "http://127.0.0.1:1"
	r.run("", "", "add", "mal:54857") // known already
	r.run("AniList", "", "add", "madoka")
}

func TestPickWait(t *testing.T) {
	newRelCLI(t)
	store := releases.Open()
	for i, names := range [][]string{{"Mushoku Tensei III", "Jobless Reincarnation Season 3"}, {"Mushoku Tensei II"}, {"Madoka Magica"}} {
		if _, _, err := store.Add(releases.Wait{Anime: releases.Anime{AniList: int64(i + 1), Names: names}}); err != nil {
			t.Fatal(err)
		}
	}
	for arg, want := range map[string]string{
		"madoka": "Madoka Magica", "jobless": "Mushoku Tensei III", "mushoku tensei ii": "Mushoku Tensei II",
		"mushoku": "", "4": "", "0": "", "": "",
	} {
		w, err := pickWait(store, []string{arg})
		if want == "" {
			if err == nil {
				t.Errorf("%q is %q", arg, w.Name())
			}
		} else if err != nil || w.Name() != want {
			t.Errorf("%q is %q (%v), want %q", arg, w.Name(), err, want)
		}
	}
}
