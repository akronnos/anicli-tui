package paths

import (
	"strings"
	"testing"
)

func TestBuildPlanSingleAnimeMultiSeasonLCA(t *testing.T) {
	items := []PlannedItem{
		{RemotePath: "Animes/Letra R/Re-Zero/Season 2/ep01.mkv", Size: 200},
		{RemotePath: "Animes/Letra R/Re-Zero/Season 1/ep10.mkv", Size: 100},
		{RemotePath: "Animes/Letra R/Re-Zero/Season 1/ep2.mkv", Size: 100},
	}
	plan := BuildPlan(items)
	if plan.CommonDirPath != "Animes/Letra R/Re-Zero" {
		t.Fatalf("CommonDirPath = %q, want Animes/Letra R/Re-Zero", plan.CommonDirPath)
	}
	if plan.CommonDirName != "Re-Zero" {
		t.Fatalf("CommonDirName = %q, want Re-Zero", plan.CommonDirName)
	}
	if got := plan.DefaultContainerName(); got != "Re-Zero.tar.enc" {
		t.Fatalf("DefaultContainerName = %q, want Re-Zero.tar.enc", got)
	}
	want := []string{
		"Re-Zero/Season 1/ep2.mkv",
		"Re-Zero/Season 1/ep10.mkv",
		"Re-Zero/Season 2/ep01.mkv",
	}
	for i, w := range want {
		if plan.Items[i].RelPath != w {
			t.Fatalf("item[%d].RelPath = %q, want %q", i, plan.Items[i].RelPath, w)
		}
	}
}

func TestBuildPlanMultiAnimeInOwnDirectories(t *testing.T) {
	items := []PlannedItem{
		{RemotePath: "Animes/Letra R/Re-Zero/ep01.mkv", Size: 100},
		{RemotePath: "Animes/Letra B/Bleach/ep01.mkv", Size: 100},
	}
	plan := BuildPlan(items)
	if plan.CommonDirName != "Animes" {
		t.Fatalf("CommonDirName = %q, want Animes", plan.CommonDirName)
	}
	if got := plan.DefaultContainerName(); got != "Animes.tar.enc" {
		t.Fatalf("DefaultContainerName = %q, want Animes.tar.enc", got)
	}
	if plan.Items[0].RelPath != "Bleach/ep01.mkv" ||
		plan.Items[1].RelPath != "Re-Zero/ep01.mkv" {
		t.Fatalf("unexpected multi-anime relpaths (expected inside each anime dir): %+v", plan.Items)
	}
}

func TestBuildPlanSingleAnimeNestedReleaseAndBucketEdgeCases(t *testing.T) {
	// Nested release directory inside anime folder must still root at anime dir ("86 Eighty-Six").
	p86 := BuildPlan([]PlannedItem{
		{RemotePath: "Animes/0-9/86 Eighty-Six/[ANSK] 86 Eighty-Six [BD 1080p]/86 - Eighty Six BD 01-11/01.mkv", Size: 100},
	})
	if p86.CommonDirName != "86 Eighty-Six" || p86.DefaultContainerName() != "86_Eighty-Six.tar.enc" {
		t.Fatalf("86 CommonDirName=%q container=%q", p86.CommonDirName, p86.DefaultContainerName())
	}
	want86 := "86 Eighty-Six/_ANSK_ 86 Eighty-Six [BD 1080p]/86 - Eighty Six BD 01-11/01.mkv"
	if got := p86.Items[0].RelPath; !strings.HasPrefix(got, "86 Eighty-Six/[ANSK]") {
		t.Fatalf("86 RelPath = %q (expected rooted inside 86 Eighty-Six/..., sample %q)", got, want86)
	}

	// Single season subfolder keeps anime root directory ("Re-Zero/Season 1/ep01.mkv").
	pS1 := BuildPlan([]PlannedItem{
		{RemotePath: "Animes/Letra R/Re-Zero/Season 1/ep01.mkv", Size: 100},
	})
	if pS1.CommonDirName != "Re-Zero" || pS1.Items[0].RelPath != "Re-Zero/Season 1/ep01.mkv" {
		t.Fatalf("single season plan = %+v", pS1)
	}

	// Numeric year anime title directly inside "0-9/" bucket must not be stripped as a year bucket.
	p1999 := BuildPlan([]PlannedItem{
		{RemotePath: "Animes/0-9/1999/ep01.mkv", Size: 100},
	})
	if p1999.CommonDirName != "1999" || p1999.Items[0].RelPath != "1999/ep01.mkv" {
		t.Fatalf("year-titled anime plan = %+v", p1999)
	}

	// Explicit catalog folder hint overrides unusual non-standard category names.
	pHint := BuildPlanWithFolders(
		[]PlannedItem{{RemotePath: "CustomCollection/2025/Frieren/BD/ep01.mkv", Size: 100}},
		[]string{"CustomCollection/2025/Frieren"},
	)
	if pHint.CommonDirName != "Frieren" || pHint.Items[0].RelPath != "Frieren/BD/ep01.mkv" {
		t.Fatalf("hinted plan = %+v", pHint)
	}
}

func TestBuildPlanSingleFileAndCustomContainer(t *testing.T) {
	items := []PlannedItem{
		{RemotePath: "Animes/Letra N/Narue no Sekai /ep01.mkv", Size: 50},
	}
	plan := BuildPlan(items)
	if plan.CommonDirName != "Narue no Sekai " {
		t.Fatalf("CommonDirName = %q", plan.CommonDirName)
	}
	// Remote path preserves trailing space, local/tar RelPath is sanitized cleanly.
	if plan.Items[0].RemotePath != "Animes/Letra N/Narue no Sekai /ep01.mkv" {
		t.Fatalf("RemotePath was altered: %q", plan.Items[0].RemotePath)
	}
	if plan.Items[0].RelPath != "Narue no Sekai/ep01.mkv" {
		t.Fatalf("RelPath = %q, want Narue no Sekai/ep01.mkv", plan.Items[0].RelPath)
	}
	if got := ContainerFilename("MyBackup", plan.DefaultContainerName()); got != "MyBackup.tar.enc" {
		t.Fatalf("ContainerFilename = %q", got)
	}
	if got := ContainerFilename("MyBackup.tar.enc", ""); got != "MyBackup.tar.enc" {
		t.Fatalf("ContainerFilename double suffix = %q", got)
	}
	pNGNL := Plan{CommonDirName: "No Game No Life"}
	if got := pNGNL.DefaultContainerName(); got != "No_Game_No_Life.tar.enc" {
		t.Fatalf("No Game No Life DefaultContainerName = %q, want No_Game_No_Life.tar.enc", got)
	}
}

func TestSafeNameReservedAndInvalidChars(t *testing.T) {
	if got := SafeName("CON.txt"); got != "_CON.txt" {
		t.Fatalf("SafeName(CON.txt) = %q", got)
	}
	if got := SafeName("Re:Zero? <1>"); got != "Re_Zero_ _1_" {
		t.Fatalf("SafeName invalid chars = %q", got)
	}
}

func TestAnimeInitials(t *testing.T) {
	cases := map[string]string{
		"Sousou no Frieren":                     "SNF",
		"Mob Psycho 100":                        "MP100",
		"86 Eighty-Six":                         "86ES",
		"86-EightySix":                          "86E",
		"Re-Zero":                               "RZ",
		"Re:Zero kara Hajimeru Isekai Seikatsu": "RZKHIS",
		"Overlord":                              "O",
		"JoJo's Bizarre Adventure":              "JBA",
		"Frieren: Beyond Journey’s End":         "FBJE",
		"Steins;Gate 0":                         "SG0",
		"Sword Art Online 2nd Season":           "SAO2S",
		"Übel Blatt":                            "UB",
		".hack//Sign":                           "HS",
		"---":                                   "",
	}
	for in, want := range cases {
		if got := AnimeInitials(in); got != want {
			t.Errorf("AnimeInitials(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAnitsuBucketHelpers(t *testing.T) {
	cases := map[string]string{
		"Re-Zero.tar.enc":         "Letra R",
		"Serial Experiments Lain": "Letra S",
		"Übel Blatt.tar.enc":      "Letra U",
		"86 Eighty-Six.tar.enc":   "0-9",
		"07-Ghost":                "0-9",
		"#Compass 2.0":            "0-9",
		`"Eiji"`:                  "0-9",
		".hack//SIGN":             "0-9",
	}
	for in, want := range cases {
		if got := AnitsuBucketForName(in); got != want {
			t.Errorf("AnitsuBucketForName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ExtractAnitsuBucket("Animes/0-9/Hack (Franquia)/Hack Sign"); got != "0-9" {
		t.Fatalf("ExtractAnitsuBucket = %q, want 0-9", got)
	}
	if !IsAnitsuBucketFolder("0-9") || !IsAnitsuBucketFolder("Letra r") || IsAnitsuBucketFolder("Animes") {
		t.Fatalf("unexpected IsAnitsuBucketFolder results")
	}
}

func TestMixedTargetParseFormatAndPartition(t *testing.T) {
	locEnc := FormatLocalTarget("/tmp/animes/Re-Zero")
	if locEnc != "local:/tmp/animes/Re-Zero" {
		t.Fatalf("FormatLocalTarget = %q", locEnc)
	}
	remEnc := FormatRemotePartialTarget("gdrive:Animes/Weird|Name.tar.enc", "Re-Zero/Show #01.mkv")
	ptRem := ParseTarget(remEnc)
	if ptRem.Kind != TargetRemotePartial || ptRem.RemoteArchive != "gdrive:Animes/Weird|Name.tar.enc" || ptRem.InnerPath != "Re-Zero/Show #01.mkv" {
		t.Fatalf("ParseTarget(remote) = %+v", ptRem)
	}
	ptAni := ParseTarget("Animes/Letra N/Narue no Sekai ")
	if ptAni.Kind != TargetAnitsu || ptAni.AnitsuPath != "Animes/Letra N/Narue no Sekai " {
		t.Fatalf("ParseTarget(anitsu) = %+v", ptAni)
	}
	anitsu, locals, remotes := PartitionTargets([]string{ptAni.Raw, locEnc, remEnc})
	if len(anitsu) != 1 || len(locals) != 1 || len(remotes) != 1 {
		t.Fatalf("unexpected PartitionTargets counts: %v %v %v", anitsu, locals, remotes)
	}
	b, l, _ := FormatTargetDisplay(remEnc)
	if b != "[Rem]" || l != "Show #01.mkv" {
		t.Fatalf("FormatTargetDisplay(remote) = (%q, %q)", b, l)
	}
	b2, l2, _ := FormatTargetDisplay(locEnc)
	if b2 != "[Local]" || l2 != "Re-Zero" {
		t.Fatalf("FormatTargetDisplay(local) = (%q, %q)", b2, l2)
	}
}

func TestNyaaTargetParseFormatAndPartition(t *testing.T) {
	mag := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Sousou+no+Frieren"
	ptBare := ParseTarget(mag)
	if ptBare.Kind != TargetNyaa || ptBare.NyaaSource != mag || ptBare.InnerPath != "" {
		t.Fatalf("ParseTarget(bare magnet) = %+v", ptBare)
	}

	nyaaPart := FormatNyaaTarget("https://nyaa.si/view/1890001", "Season 2/ep01.mkv")
	ptPart := ParseTarget(nyaaPart)
	if ptPart.Kind != TargetNyaa || ptPart.NyaaSource != "https://nyaa.si/view/1890001" || ptPart.InnerPath != "Season 2/ep01.mkv" {
		t.Fatalf("ParseTarget(nyaa partial) = %+v", ptPart)
	}

	tg := PartitionAllTargets([]string{
		"Animes/Letra F/Frieren",
		FormatLocalTarget("/tmp/ep.mkv"),
		FormatRemotePartialTarget("gdrive:Animes/X.tar.enc", "X/01.mkv"),
		nyaaPart,
		ptBare.Raw,
	})
	if len(tg.Anitsu) != 1 || len(tg.Locals) != 1 || len(tg.Remotes) != 1 || len(tg.Nyaas) != 2 {
		t.Fatalf("unexpected PartitionAllTargets: %+v", tg)
	}
	b, l, _ := FormatTargetDisplay(ptBare.Raw)
	if b != "[Nyaa]" || l != "Sousou no Frieren" {
		t.Fatalf("FormatTargetDisplay(magnet) = (%q, %q)", b, l)
	}
	bP, lP, _ := FormatTargetDisplay(nyaaPart)
	if bP != "[Nyaa]" || lP != "ep01.mkv" {
		t.Fatalf("FormatTargetDisplay(nyaa partial) = (%q, %q)", bP, lP)
	}
}

func TestDestOverrideParseNormalizeAndRebase(t *testing.T) {
	remLine := "remote:gdrive:Animes/Letra N/NGNL_Extras.tar.enc|Extras => No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/Extras"
	pt := ParseTarget(remLine)
	if pt.Kind != TargetRemotePartial ||
		pt.RemoteArchive != "gdrive:Animes/Letra N/NGNL_Extras.tar.enc" ||
		pt.InnerPath != "Extras" ||
		pt.DestOverride != "No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/Extras" {
		t.Fatalf("ParseTarget(remote override) = %+v", pt)
	}
	_, _, detail := FormatTargetDisplay(remLine)
	if !strings.Contains(detail, "-> No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/Extras") {
		t.Fatalf("expected FormatTargetDisplay detail to show destination override, got %q", detail)
	}

	// Magnet query params containing '=' must never split without surrounding whitespace around '=>'.
	mag := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Foo=Bar => Anime/Extras"
	ptMag := ParseTarget(mag)
	if ptMag.Kind != TargetNyaa || !strings.Contains(ptMag.NyaaSource, "dn=Foo=Bar") || ptMag.DestOverride != "Anime/Extras" {
		t.Fatalf("ParseTarget(magnet with =>) = %+v", ptMag)
	}

	// Sanitization drops traversal segments while keeping valid folder structure.
	if got := CleanDestOverride("/../No Game No Life/./Extras/"); got != "No Game No Life/Extras" {
		t.Fatalf("CleanDestOverride = %q", got)
	}

	// Rebase folder without double nesting ("Extras/... => .../Extras" -> ".../Extras/...").
	gotFolder := RebaseRelPathWithOverride("Extras/Sub/NCOP.mkv", "Extras", pt.DestOverride)
	wantFolder := "No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/Extras/Sub/NCOP.mkv"
	if gotFolder != wantFolder {
		t.Fatalf("RebaseRelPathWithOverride(folder) = %q, want %q", gotFolder, wantFolder)
	}

	// Wrapped folder (e.g. Nyaa "[Group] Release/Extras/PV.mkv" selected via "|Extras").
	gotWrapped := RebaseRelPathWithOverride("[Group] NGNL/Extras/PV.mkv", "Extras", pt.DestOverride)
	wantWrapped := "No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/Extras/PV.mkv"
	if gotWrapped != wantWrapped {
		t.Fatalf("RebaseRelPathWithOverride(wrapped) = %q, want %q", gotWrapped, wantWrapped)
	}

	// Single file into directory containing a dot ("Dr.STONE") must nest inside directory, not rename to Dr.STONE!
	gotDotDir := RebaseRelPathWithOverride("Extras/SP01.mkv", "Extras/SP01.mkv", "Dr.STONE")
	if gotDotDir != "Dr.STONE/SP01.mkv" {
		t.Fatalf("RebaseRelPathWithOverride(single file -> dot dir) = %q", gotDotDir)
	}

	// Single file with matching extension renames target file explicitly.
	gotRename := RebaseRelPathWithOverride("Extras/SP01.mkv", "Extras/SP01.mkv", "Anime/Extras/Special 01.mkv")
	if gotRename != "Anime/Extras/Special 01.mkv" {
		t.Fatalf("RebaseRelPathWithOverride(single file rename) = %q", gotRename)
	}

	tg := PartitionAllTargets([]string{
		"Animes/Letra N/No Game No Life",
		remLine,
	})
	if !tg.HasDestOverrides || len(tg.Anitsu) != 1 || len(tg.AnitsuTargets) != 1 || len(tg.Remotes) != 1 {
		t.Fatalf("PartitionAllTargets override mismatch: %+v", tg)
	}
}

func TestWorldsubNormalizationAndPlan(t *testing.T) {
	url1 := "https://cloud.worldsub.workers.dev/0:/Seitokai%20ni%20mo%20Ana%20wa%20Aru!%20%5BTV%5D/?preview=1#top"
	want1 := "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]"
	if !IsWorldsubTarget(url1) {
		t.Fatalf("IsWorldsubTarget(%q) = false", url1)
	}
	if got := NormalizeWorldsubTarget(url1); got != want1 {
		t.Fatalf("NormalizeWorldsubTarget(%q) = %q, want %q", url1, got, want1)
	}

	// Drive segment with %3A and literal '+' inside title must preserve '+' cleanly.
	url2 := "https://cloud.worldsub.workers.dev/0%3A/Koukaku%20Kidoutai%3A%20The%20Ghost%20in%20the%20Shell%20+1%20%5BTV%5D/"
	want2 := "worldsub:/0:/Koukaku Kidoutai: The Ghost in the Shell +1 [TV]"
	if got := NormalizeWorldsubTarget(url2); got != want2 {
		t.Fatalf("NormalizeWorldsubTarget(%q) = %q, want %q", url2, got, want2)
	}

	pt := ParseTarget(url1 + " => CustomAnime")
	if pt.Kind != TargetAnitsu || pt.AnitsuPath != want1 || pt.DestOverride != "CustomAnime" {
		t.Fatalf("ParseTarget Worldsub mismatch: %+v", pt)
	}
	badge, label, detail := FormatTargetDisplay(pt.Raw)
	if badge != "[World]" || label != "Seitokai ni mo Ana wa Aru! [TV]" || !strings.Contains(detail, "-> CustomAnime") {
		t.Fatalf("FormatTargetDisplay = (%q, %q, %q)", badge, label, detail)
	}

	if !AllWorldsubTargets([]string{url1, want2}) || AllWorldsubTargets([]string{url1, "Animes/Letra A/Akira"}) {
		t.Fatalf("AllWorldsubTargets returned unexpected classification")
	}

	plan := BuildPlan([]PlannedItem{
		{RemotePath: want1 + "/ep01.mkv", Size: 100},
		{RemotePath: want1 + "/OST/track01.flac", Size: 50},
	})
	if plan.CommonDirName != "Seitokai ni mo Ana wa Aru! [TV]" {
		t.Fatalf("CommonDirName = %q, want anime folder", plan.CommonDirName)
	}
	if got := plan.DefaultContainerName(); got != "Seitokai_ni_mo_Ana_wa_Aru!_[TV].tar.enc" {
		t.Fatalf("DefaultContainerName = %q", got)
	}
	if got := plan.Items[0].RelPath; got != "Seitokai ni mo Ana wa Aru! [TV]/ep01.mkv" {
		t.Fatalf("unexpected RelPath[0] = %q", got)
	}
	if got := plan.Items[1].RelPath; got != "Seitokai ni mo Ana wa Aru! [TV]/OST/track01.flac" {
		t.Fatalf("unexpected RelPath[1] = %q", got)
	}
	if got := AnitsuBucketForName(ContainerFilename("", plan.DefaultContainerName())); got != "Letra S" {
		t.Fatalf("AnitsuBucketForName = %q, want Letra S", got)
	}
}

func TestContainerPartNames(t *testing.T) {
	for _, n := range []int{2, 3, 12} {
		name := ContainerPartName("Re-Zero.tar.enc", n)
		if container, got := SplitContainerPart(name); container != "Re-Zero.tar.enc" || got != n {
			t.Errorf("%s splits into %s, %d", name, container, got)
		}
	}
	for _, name := range []string{"Show.tar.enc", "Show.part1.tar.enc", "Show.part02.tar.enc", "Show.part.tar.enc", "Show.part2.mkv", ".part2.tar.enc", "Show.part2", "Show part2.tar.enc"} {
		if container, n := SplitContainerPart(name); container != name || n != 1 {
			t.Errorf("%s is taken for part %d of %s", name, n, container)
		}
	}
}
