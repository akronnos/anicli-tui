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
			name: "a release's folder gave its whole name",
			opts: StreamOptions{RemoteDir: "gdrive:Animes"},
			plan: paths.Plan{CommonDirName: "When They Cry Higurashi S03"},
			want: []string{
				"gdrive:Animes/Letra W/When_They_Cry_Higurashi.tar.enc",
				"gdrive:Animes/When_They_Cry_Higurashi_S03.tar.enc",
				"gdrive:Animes/Letra W/When_They_Cry_Higurashi_S03.tar.enc",
				"gdrive:Animes/When They Cry Higurashi S03.tar.enc",
				"gdrive:Animes/Letra W/When They Cry Higurashi S03.tar.enc",
			},
		},
		{
			name: "each name in the folder of its letter",
			opts: StreamOptions{RemoteDir: "gdrive:Animes"},
			plan: paths.Plan{CommonDirName: "[Me] Show S2 [BD]"},
			want: []string{
				"gdrive:Animes/Letra S/Show.tar.enc",
				"gdrive:Animes/[Me]_Show_S2_[BD].tar.enc",
				"gdrive:Animes/0-9/[Me]_Show_S2_[BD].tar.enc",
				"gdrive:Animes/[Me] Show S2 [BD].tar.enc",
				"gdrive:Animes/0-9/[Me] Show S2 [BD].tar.enc",
			},
		},
		{
			name: "a release of an anime that is called otherwise",
			opts: StreamOptions{RemoteDir: "gdrive:Animes", Automatic: "Higurashi_no_Naku"},
			plan: paths.Plan{CommonDirName: "[Me] Cry S3"},
			want: []string{
				"gdrive:Animes/Letra H/Higurashi_no_Naku.tar.enc",
				"gdrive:Animes/Higurashi_no_Naku.tar.enc",
				"gdrive:Animes/[Me]_Cry_S3.tar.enc",
				"gdrive:Animes/0-9/[Me]_Cry_S3.tar.enc",
				"gdrive:Animes/[Me] Cry S3.tar.enc",
				"gdrive:Animes/0-9/[Me] Cry S3.tar.enc",
			},
		},
		{
			name: "a folder that may be of any anime",
			opts: StreamOptions{RemoteDir: "gdrive:Animes", Automatic: "Show"},
			plan: paths.Plan{CommonDirName: "Season 1"},
			want: []string{
				"gdrive:Animes/Letra S/Show.tar.enc",
				"gdrive:Animes/Show.tar.enc",
			},
		},
		{
			name: "a typed name goes before the automatic one",
			opts: StreamOptions{RemoteDir: "gdrive:Animes", ContainerName: "Mine", Automatic: "Show"},
			plan: paths.Plan{CommonDirName: "[Me] Show S3"},
			want: []string{
				"gdrive:Animes/Letra M/Mine.tar.enc",
				"gdrive:Animes/Mine.tar.enc",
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
