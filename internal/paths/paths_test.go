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
	if p86.CommonDirName != "86 Eighty-Six" || p86.DefaultContainerName() != "86 Eighty-Six.tar.enc" {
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
		[]PlannedItem{{RemotePath: "AcervoCustom/2025/Frieren/BD/ep01.mkv", Size: 100}},
		[]string{"AcervoCustom/2025/Frieren"},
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
	if got := ContainerFilename("MeuBackup", plan.DefaultContainerName()); got != "MeuBackup.tar.enc" {
		t.Fatalf("ContainerFilename = %q", got)
	}
	if got := ContainerFilename("MeuBackup.tar.enc", ""); got != "MeuBackup.tar.enc" {
		t.Fatalf("ContainerFilename double suffix = %q", got)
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

func TestAnitsuBucketHelpers(t *testing.T) {
	cases := map[string]string{
		"Re-Zero.tar.enc":        "Letra R",
		"Serial Experiments Lain": "Letra S",
		"Übel Blatt.tar.enc":     "Letra U",
		"86 Eighty-Six.tar.enc":  "0-9",
		"07-Ghost":               "0-9",
		"#Compass 2.0":           "0-9",
		`"Eiji"`:                 "0-9",
		".hack//SIGN":            "0-9",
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
