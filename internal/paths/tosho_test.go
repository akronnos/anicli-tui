package paths

import "testing"

func TestParseToshoSource(t *testing.T) {
	cases := []struct {
		in       string
		wantOK   bool
		wantID   int64
		wantLink string
	}{
		{"tosho:708632", true, 708632, ""},
		{"  TOSHO:12  ", true, 12, ""},
		{"animetosho:686871", true, 686871, ""},
		{"https://animetosho.net/view/708632", true, 708632, ""},
		{"https://www.animetosho.net/view/708632/", true, 708632, ""},
		{"https://animetosho.net/download/686871/torrent", true, 686871, ""},
		{"https://feed.animetosho.net/json?show=torrent&id=686871", true, 686871, ""},
		{"tosho:https://animetosho.net/view/9", true, 9, ""},
		// Legacy slug links: resolved by animetosho.net on request.
		{"https://animetosho.org/view/lupin-iii-1985-bdrip.n2107640", true, 0, "https://animetosho.org/view/lupin-iii-1985-bdrip.n2107640"},
		{"http://animetosho.net/view/subsplease-frieren-10-1080p.n2090652", true, 0, "https://animetosho.net/view/subsplease-frieren-10-1080p.n2090652"},
		// Not releases.
		{"tosho:abc", false, 0, ""},
		{"tosho:0", false, 0, ""},
		{"708632", false, 0, ""}, // a bare number is a Nyaa ID elsewhere
		{"https://nyaa.si/view/123", false, 0, ""},
		{"https://animetosho.net/series/17061", false, 0, ""},
		{"https://animetosho.net/view/", false, 0, ""},
		{"https://storage.animetosho.net/legacy_tosho/storage/torrents/dfc/x.torrent", false, 0, ""},
		{"https://evil.example/animetosho.net/view/1", false, 0, ""},
	}
	for _, c := range cases {
		got, ok := ParseToshoSource(c.in)
		if ok != c.wantOK || got.ID != c.wantID || got.Link != c.wantLink {
			t.Errorf("ParseToshoSource(%q) = %+v, %v; want ID=%d Link=%q ok=%v", c.in, got, ok, c.wantID, c.wantLink, c.wantOK)
		}
	}
}

func TestToshoTargetsNormalizeAndParse(t *testing.T) {
	cases := []struct {
		in, wantRaw, wantSrc, wantInner, wantDest string
	}{
		{"tosho:708632", "tosho:708632", "tosho:708632", "", ""},
		{"https://animetosho.net/view/708632", "tosho:708632", "tosho:708632", "", ""},
		{"nyaa:https://animetosho.net/view/708632|Extras", "tosho:708632|Extras", "tosho:708632", "Extras", ""},
		{"animetosho:5|S01/ep01.mkv => Frieren/S01", "tosho:5|S01/ep01.mkv => Frieren/S01", "tosho:5", "S01/ep01.mkv", "Frieren/S01"},
		{"https://animetosho.org/view/slug-a.n1", "tosho:https://animetosho.org/view/slug-a.n1", "tosho:https://animetosho.org/view/slug-a.n1", "", ""},
		// An unrecognized spec stays a torrent target so the transfer
		// reports it, instead of becoming an Anitsu folder path.
		{"tosho:abc", "tosho:abc", "tosho:abc", "", ""},
	}
	for _, c := range cases {
		pt := ParseTarget(c.in)
		if pt.Kind != TargetNyaa || pt.Raw != c.wantRaw || pt.NyaaSource != c.wantSrc || pt.InnerPath != c.wantInner || pt.DestOverride != c.wantDest {
			t.Errorf("ParseTarget(%q) = %+v; want Raw=%q Src=%q Inner=%q Dest=%q", c.in, pt, c.wantRaw, c.wantSrc, c.wantInner, c.wantDest)
		}
		// Normalizing the normalized form must not change it.
		if again := NormalizeTargetLine(pt.Raw); again != pt.Raw {
			t.Errorf("NormalizeTargetLine(%q) = %q; not idempotent", pt.Raw, again)
		}
	}

	if got := FormatNyaaTarget("tosho:5", "Season 1/"); got != "tosho:5|Season 1" {
		t.Errorf("FormatNyaaTarget(tosho:5) = %q", got)
	}
	if got := FormatNyaaTarget("https://animetosho.net/download/7/torrent", ""); got != "tosho:7" {
		t.Errorf("FormatNyaaTarget(download link) = %q", got)
	}
	if got := FormatToshoTarget("1234567", ""); got != "" {
		t.Errorf("FormatToshoTarget(bare number) = %q, want empty", got)
	}
	storage := "https://storage.animetosho.net/legacy_tosho/storage/torrents/dfc/x.torrent"
	if pt := ParseTarget(storage); pt.Kind != TargetNyaa || pt.NyaaSource != storage {
		t.Errorf("bare AnimeTosho storage .torrent URL should be a torrent target, got %+v", pt)
	}

	tg := PartitionAllTargets([]string{"tosho:1", "Animes/Letra A/Ao", "nyaa:2"})
	if len(tg.Nyaas) != 2 || len(tg.Anitsu) != 1 {
		t.Errorf("PartitionAllTargets: nyaas=%d anitsu=%d, want 2 and 1", len(tg.Nyaas), len(tg.Anitsu))
	}
}

func TestToshoTargetDisplayAndBadge(t *testing.T) {
	badge, label, detail := FormatTargetDisplay("tosho:708632")
	if badge != "[Tosho]" || label != "AnimeTosho #708632" || detail != "https://animetosho.net/view/708632" {
		t.Errorf("display = %q %q %q", badge, label, detail)
	}
	badge, label, detail = FormatTargetDisplay("tosho:708632|Extras/NCOP.mkv")
	if badge != "[Tosho]" || label != "NCOP.mkv" || detail != "AnimeTosho #708632 › Extras/NCOP.mkv" {
		t.Errorf("display with inner path = %q %q %q", badge, label, detail)
	}
	if b, _, _ := FormatTargetDisplay("nyaa:1890001"); b != "[Nyaa]" {
		t.Errorf("Nyaa badge = %q", b)
	}
	for src, want := range map[string]string{
		"https://storage.animetosho.net/x.torrent":         "[Tosho]",
		"tosho:https://animetosho.org/view/slug.n1":        "[Tosho]",
		"magnet:?xt=urn:btih:0123456789abcdef0123456789ab": "[Nyaa]",
		"https://nyaa.si/view/1":                           "[Nyaa]",
		"https://notanimetosho.net/x.torrent":              "[Nyaa]",
	} {
		if got := TorrentSourceBadge(src); got != want {
			t.Errorf("TorrentSourceBadge(%q) = %q, want %q", src, got, want)
		}
	}
	if _, leaf, _ := TargetSourceOnly("tosho:708632"); leaf != "AnimeTosho #708632" {
		t.Errorf("layout leaf = %q", leaf)
	}
}
