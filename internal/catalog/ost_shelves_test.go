package catalog

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// shelvesOfTheCloud are some that it has, with part of what is on them.
var shelvesOfTheCloud = map[string][]string{
	"OSTs/Animes/F/Fate Stay Night (+ Zero + Prototype)":             {"Carnival Phantasm", "Fate-Samurai Remnant", "Fate-Stay Night", "Fate-Stay Night - Unlimited Blade Works", "Fate-Zero", "Lord El-Melloi II Sei no Jikenbo"},
	"OSTs/Animes/A/A Kite (+ Mezzo)":                                 {"Mezzo DSA"},
	"OSTs/Animes/C/ChäoS;HEAd (+ Steins;Gate + Robotics;Notes)":      {"ChäoS;HEAd", "Robotics;Notes", "Steins;Gate", "Steins;Gate 0"},
	"OSTs/Animes/C/City Hunter (+ Angel Heart)":                      {"Angel Heart", "City Hunter"},
	"OSTs/Animes/B/Blood The last Vampire (+ Blood+ + Blood C)":      {"Blood The Last Vampire", "Blood+", "Blood-C"},
	"OSTs/Animes/A/AD Police & Bubblegum Crisis (+ Bubblegum Crash)": {"AD Police", "Bubblegum Crash", "Bubblegum Crisis"},
	"OSTs/Animes/T/Toaru Majutsu no Index (+ Railgun)":               {"Toaru Kagaku no Railgun", "Toaru Kagaku no Railgun S", "Toaru Majutsu no Index", "Toaru Majutsu no Index II"},
	"OSTs/Animes/I/Initial D (+ MF Ghost)":                           {"2002.05.15 - INITIAL D BATTLE STAGE", "2023.10.18 - MF Ghost TV OP - JUNGLE FIRE", "Vocal Album"},
	"OSTs/Animes/S/Soukou Kihei Votoms (+ Kikou Ryouhei Merowlink)":  {"Kikou Ryouhei Merowlink", "TV.Complete_Music_Works"},
	"OSTs/Animes/K/Kimi ga Nozomu Eien (+ Akane Maniax)":             {"Akane Maniax", "Kimi ga Nozomu Eien", "Plus"},
	"OSTs/Animes/Q/Queen's Blade (+ Hagure Yuusha no Estetica)":      {"Hagure Yuusha no Aesthetica", "Queen's Blade - Rebellion"},
}

func TestOSTsOnShelves(t *testing.T) {
	var index []Entry
	add := func(folder string) {
		at := strings.LastIndex(folder, "/")
		index = append(index, Entry{Path: folder[:at], Name: folder[at+1:]})
	}
	add("OSTs/Animes/H/Hagure Yuusha no Aesthetica")
	add("OSTs/Animes/Z/Zero no Tsukaima")
	for _, s := range slices.Sorted(func(yield func(string) bool) {
		for s := range shelvesOfTheCloud {
			if !yield(s) {
				return
			}
		}
	}) {
		add(s)
	}
	fate := "Animes/Letra F/Fate (Franquia)"
	cat := []Entry{
		{Path: fate, Name: "[2006] Fate-stay night", Title: "Fate/stay night", AltTitles: []string{"Fate - Stay Night"}},
		{Path: fate, Name: "[2010] Fate-stay night Movie - Unlimited Blade Works", Title: "Fate/stay night: Unlimited Blade Works"},
		{Path: fate, Name: "[2014] Fate-stay night - Unlimited Blade Works", Title: "Fate/stay night [Unlimited Blade Works]", AltTitles: []string{"Fate/stay night: Unlimited Blade Works", "Fate - Stay Night"}},
		{Path: fate, Name: "[2011] Fate-Zero", Title: "Fate/Zero"},
		{Path: fate, Name: "[2011] Carnival Phantasm", Title: "Carnival Phantasm"},
		{Path: fate, Name: "[2019] Lord El-Melloi II-sei no Jikenbo", Title: "Lord El-Melloi II's Case Files"},
		{Path: "Animes/Letra C", Name: "City Hunter", Title: "City Hunter"},
		{Path: "Animes/Letra B", Name: "Blood The Last Vampire", Title: "Blood: The Last Vampire"},
		{Path: "Animes/Letra A", Name: "A Channel", Title: "A-Channel"},
		{Path: "Animes/Letra A", Name: "Angel Heart", Title: "Angel Heart"},
		{Path: "Animes/Letra S", Name: "Steins;Gate", Title: "Steins;Gate"},
		{Path: "Animes/Letra B", Name: "Blood+", Title: "Blood+"},
		{Path: "Animes/Letra A", Name: "A.D. Police", Title: "A.D. Police", AltTitles: []string{"AD Police"}},
		{Path: "Animes/Letra A", Name: "A.D. Police (TV)", Title: "A.D. Police (TV)", AltTitles: []string{"AD Police"}},
		{Path: "Animes/Letra T", Name: "Toaru Majutsu no Index", Title: "Toaru Majutsu no Index"},
		{Path: "Animes/Letra T", Name: "Toaru Kagaku no Railgun", Title: "Toaru Kagaku no Railgun"},
		{Path: "Animes/Letra I", Name: "Initial D", Title: "Initial D First Stage", AltTitles: []string{"Initial D"}},
		{Path: "Animes/Letra S", Name: "Soukou Kihei Votoms", Title: "Armored Trooper Votoms", AltTitles: []string{"Soukou Kihei Votoms"}},
		{Path: "Animes/Letra K", Name: "Kimi ga Nozomu Eien", Title: "Kimi ga Nozomu Eien"},
		{Path: "Animes/Letra H", Name: "Hagure Yuusha no Estetica", Title: "Hagure Yuusha no Aesthetica"},
		{Path: "Animes/Letra Z", Name: "Zero no Tsukaima", Title: "Zero no Tsukaima"},
		{Path: "Animes/Letra K", Name: "K-On!", Title: "K-On!"},
		{Path: "worldsub:/0:", Name: "Toaru Kagaku no Railgun S [BD]", Title: "Toaru Kagaku no Railgun S"}, // a season, there
	}
	for _, c := range []struct {
		name, folder string // "" is that of the cloud
		want         string // the folders, "+ files" where those without one are taken too
		opened       int
	}{
		{"[2014] Fate-stay night - Unlimited Blade Works", "", "Fate-Stay Night - Unlimited Blade Works", 1},
		{"[2010] Fate-stay night Movie - Unlimited Blade Works", "Fate Stay Night - Unlimited Blade Works", "Fate-Stay Night - Unlimited Blade Works", 1},
		{"[2006] Fate-stay night", "", "Fate-Samurai Remnant, Fate-Stay Night + files", 1},
		{"[2011] Fate-Zero", "", "Fate-Zero", 1},
		{"[2011] Carnival Phantasm", "", "Carnival Phantasm", 1},
		{"City Hunter", "", "City Hunter + files", 1},
		{"Angel Heart", "", "Angel Heart", 1},
		{"Steins;Gate", "", "Steins;Gate, Steins;Gate 0", 1},
		{"Blood+", "", "Blood+", 1},
		{"A.D. Police", "", "AD Police", 1},
		{"A.D. Police (TV)", "", "AD Police", 1},
		{"Toaru Majutsu no Index", "", "Toaru Majutsu no Index, Toaru Majutsu no Index II + files", 1},
		{"Toaru Kagaku no Railgun", "", "Toaru Kagaku no Railgun, Toaru Kagaku no Railgun S", 1},
		{"Initial D", "", "2002.05.15 - INITIAL D BATTLE STAGE, Vocal Album + files", 1},
		{"Soukou Kihei Votoms", "", "TV.Complete_Music_Works + files", 1},
		{"Kimi ga Nozomu Eien", "", "Kimi ga Nozomu Eien, Plus + files", 1},
		{"Hagure Yuusha no Estetica", "", "all of OSTs/Animes/H/Hagure Yuusha no Aesthetica", 0}, // it has a folder of its own
		{"Zero no Tsukaima", "", "all of OSTs/Animes/Z/Zero no Tsukaima", 0},
		{"[2019] Lord El-Melloi II-sei no Jikenbo", "", "Lord El-Melloi II Sei no Jikenbo", 1},
		{"Blood The Last Vampire", "", "Blood The Last Vampire + files", 1},
		{"K-On!", "", "", 0},
		{"A Channel", "", "", 0}, // "A Kite" has nothing to do with it
	} {
		e := cat[slices.IndexFunc(cat, func(e Entry) bool { return e.Name == c.name })]
		folder := c.folder
		if folder == "" {
			folder = c.name
		}
		titles := append(e.AllTitles(), folder)
		found := MatchOSTEntries(index, titles)
		shelves := ShelvesFor(index, found, titles, &e)
		for _, s := range shelves {
			var on []Entry
			for _, dir := range shelvesOfTheCloud[s.Folder()] {
				on = append(on, Entry{Path: s.Folder(), Name: dir})
			}
			found = append(found, MatchOSTEntries(on, titles)...)
		}
		var got []string
		for _, s := range OffShelves(found, folder, &e, cat) {
			switch {
			case s.Takes == nil && IsOSTShelf(s.Path):
				got = append(got, s.Name)
			case s.Takes == nil:
				got = append(got, "all of "+s.Folder())
			default:
				dirs := slices.DeleteFunc(slices.Clone(shelvesOfTheCloud[s.Folder()]), func(dir string) bool { return !s.Takes(dir) })
				if s.Loose {
					dirs[len(dirs)-1] += " + files"
				}
				got = append(got, strings.Join(dirs, ", "))
			}
		}
		if g := strings.Join(got, " | "); g != c.want || len(shelves) != c.opened {
			t.Errorf("%s:\n got %q, %d opened\nwant %q, %d opened", c.name, g, len(shelves), c.want, c.opened)
		}
	}
	if got := OffShelves(MatchOSTEntries(index, []string{"Fate Stay Night"}), "Fate Stay Night", nil, nil); len(got) != 1 || !got[0].Loose || got[0].Takes("Fate-Zero") || !got[0].Takes("Fate-Stay Night") {
		t.Errorf("without a catalog: %s", fmt.Sprint(got))
	}
}
