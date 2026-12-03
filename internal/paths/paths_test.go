package paths

import "testing"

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

func TestBuildPlanMultiAnimeLCA(t *testing.T) {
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
	if plan.Items[0].RelPath != "Animes/Letra B/Bleach/ep01.mkv" ||
		plan.Items[1].RelPath != "Animes/Letra R/Re-Zero/ep01.mkv" {
		t.Fatalf("unexpected relpaths: %+v", plan.Items)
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
