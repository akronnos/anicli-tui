package transfer

import (
	"path"
	"reflect"
	"testing"

	"anicli-tui/internal/paths"
)

// ContainerCandidates must cover where every earlier version uploaded a
// container, so that backups are recognized that were made before the bucket
// folders (main) and before the underscore naming (early v2).
func TestContainerCandidatesCoverLegacyLayouts(t *testing.T) {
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
		want []string
	}{
		{
			name: "default name with spaces",
			opts: StreamOptions{RemoteDir: "gdrive:Animes"},
			plan: nogame,
			want: []string{
				"gdrive:Animes/Letra N/No_Game_No_Life.tar.enc",
				"gdrive:Animes/No Game No Life.tar.enc",
				"gdrive:Animes/Letra N/No Game No Life.tar.enc",
			},
		},
		{
			name: "single-word name has one legacy spelling",
			opts: StreamOptions{RemoteDir: "gdrive:Animes"},
			plan: bleach,
			want: []string{
				"gdrive:Animes/Letra B/Bleach.tar.enc",
				"gdrive:Animes/Bleach.tar.enc",
			},
		},
		{
			name: "flat layout",
			opts: StreamOptions{RemoteDir: "gdrive:Animes", Flat: true},
			plan: nogame,
			want: []string{
				"gdrive:Animes/No_Game_No_Life.tar.enc",
				"gdrive:Animes/No Game No Life.tar.enc",
			},
		},
		{
			name: "remote dir already a bucket folder",
			opts: StreamOptions{RemoteDir: "gdrive:Animes/Letra N"},
			plan: nogame,
			want: []string{
				"gdrive:Animes/Letra N/No_Game_No_Life.tar.enc",
				"gdrive:Animes/Letra N/No Game No Life.tar.enc",
			},
		},
		{
			name: "custom container name is spelled the same in every version",
			opts: StreamOptions{RemoteDir: "gdrive:Animes", ContainerName: "My Backup"},
			plan: nogame,
			want: []string{
				"gdrive:Animes/Letra M/My Backup.tar.enc",
				"gdrive:Animes/My Backup.tar.enc",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if container, target := ResolveRemoteTarget(tc.opts, tc.plan); target != tc.want[0] || container != path.Base(target) {
				t.Fatalf("ResolveRemoteTarget = (%q, %q), want %q", container, target, tc.want[0])
			}
			got := ContainerCandidates(tc.opts, tc.plan)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("candidates:\n got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}
