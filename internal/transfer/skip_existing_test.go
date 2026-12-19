package transfer

import (
	"reflect"
	"testing"

	"anicli-tui/internal/paths"
)

// skipExistingCandidates must cover where every earlier version uploaded a
// container, so `--skip-existing` recognizes backups made before the bucket
// folders (main) and before the underscore naming (early v2).
func TestSkipExistingCandidatesCoverLegacyLayouts(t *testing.T) {
	nogame := paths.Plan{
		CommonDirPath: "Animes/Letra N/No Game No Life",
		CommonDirName: "No Game No Life",
		Items:         []paths.PlannedItem{{RemotePath: "Animes/Letra N/No Game No Life/ep01.mkv", RelPath: "No Game No Life/ep01.mkv", Size: 10}},
	}
	bleach := paths.Plan{
		CommonDirPath: "Animes/Letra B/Bleach",
		CommonDirName: "Bleach",
		Items:         []paths.PlannedItem{{RemotePath: "Animes/Letra B/Bleach/ep01.mkv", RelPath: "Bleach/ep01.mkv", Size: 10}},
	}

	cases := []struct {
		name string
		opts StreamOptions
		plan paths.Plan
		want []existingContainer
	}{
		{
			name: "default name with spaces",
			opts: StreamOptions{RemoteDir: "gdrive:Animes"},
			plan: nogame,
			want: []existingContainer{
				{Target: "gdrive:Animes/Letra N/No_Game_No_Life.tar.enc", Name: "No_Game_No_Life.tar.enc"},
				{Target: "gdrive:Animes/No Game No Life.tar.enc", Name: "No Game No Life.tar.enc"},
				{Target: "gdrive:Animes/Letra N/No Game No Life.tar.enc", Name: "No Game No Life.tar.enc"},
			},
		},
		{
			name: "single-word name has one legacy spelling",
			opts: StreamOptions{RemoteDir: "gdrive:Animes"},
			plan: bleach,
			want: []existingContainer{
				{Target: "gdrive:Animes/Letra B/Bleach.tar.enc", Name: "Bleach.tar.enc"},
				{Target: "gdrive:Animes/Bleach.tar.enc", Name: "Bleach.tar.enc"},
			},
		},
		{
			name: "flat layout",
			opts: StreamOptions{RemoteDir: "gdrive:Animes", Flat: true},
			plan: nogame,
			want: []existingContainer{
				{Target: "gdrive:Animes/No_Game_No_Life.tar.enc", Name: "No_Game_No_Life.tar.enc"},
				{Target: "gdrive:Animes/No Game No Life.tar.enc", Name: "No Game No Life.tar.enc"},
			},
		},
		{
			name: "remote dir already a bucket folder",
			opts: StreamOptions{RemoteDir: "gdrive:Animes/Letra N"},
			plan: nogame,
			want: []existingContainer{
				{Target: "gdrive:Animes/Letra N/No_Game_No_Life.tar.enc", Name: "No_Game_No_Life.tar.enc"},
				{Target: "gdrive:Animes/Letra N/No Game No Life.tar.enc", Name: "No Game No Life.tar.enc"},
			},
		},
		{
			name: "custom container name is spelled the same in every version",
			opts: StreamOptions{RemoteDir: "gdrive:Animes", ContainerName: "My Backup"},
			plan: nogame,
			want: []existingContainer{
				{Target: "gdrive:Animes/Letra M/My Backup.tar.enc", Name: "My Backup.tar.enc"},
				{Target: "gdrive:Animes/My Backup.tar.enc", Name: "My Backup.tar.enc"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			container, target := ResolveRemoteTarget(tc.opts, tc.plan)
			if target != tc.want[0].Target || container != tc.want[0].Name {
				t.Fatalf("ResolveRemoteTarget = (%q, %q), want (%q, %q)", container, target, tc.want[0].Name, tc.want[0].Target)
			}
			got := skipExistingCandidates(tc.opts, tc.plan, container, target)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("candidates:\n got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}
