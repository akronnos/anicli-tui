package transfer

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
)

// What is left out when an OST is wanted in one format. The folders and names
// are laid out as on the cloud.
func TestInOneFormat(t *testing.T) {
	const flac, mp3 = config.OSTFLAC, config.OSTMP3
	tests := []struct {
		name   string
		format string
		files  string // "path size", one per line; "-" in front of what is left out
	}{
		{"an album in both, and another rip of it", flac, `
			A/01 - Crow Song.flac 312
			A/02 - Alchemy.flac 312
			-A/MP3/01 - Crow Song.mp3 82
			-A/MP3/02 - Alchemy.Mp3 84
			-A/MP3/folder.jpg 1
			-A/MP3/Versão 02/01 - crow song!.mp3 95
			-A/MP3/Versão 02/02 - Alchemy.mp3 98
			-A/MP3/Versão 02/Nipponsei - Album.txt 1
			A/Scans/folder.jpg 1
			A/Scans/Back.jpg 9`},
		{"the same as MP3", mp3, `
			-A/01 - Crow Song.flac 312
			-A/02 - Alchemy.flac 312
			-A/A.cue 1
			-A/MP3/01 - Crow Song.mp3 82
			-A/MP3/02 - Alchemy.mp3 84
			A/MP3/folder.jpg 1
			A/MP3/Versão 02/01 - Crow Song.mp3 95
			A/MP3/Versão 02/02 - Alchemy.mp3 98
			A/Scans/Back.jpg 9`},
		{"all", "", `
			A/01 - Crow Song.flac 312
			A/MP3/01 - Crow Song.mp3 82`},
		{"translated titles", flac, `
			A/CD 01/1-01 - Snowfield.flac 300
			A/CD 01/1-02 - Town, Flow of Time, People.flac 200
			A/CD 01/1-03 - Mag Mell.flac 400
			A/CD 02/2-01 - THE ANSWER.flac 290
			-A/CD 01/MP3/Versão 02/01.Yuki Nohara.mp3 95
			-A/CD 01/MP3/Versão 02/02.Machi, Toki no Nagare, Hito.mp3 60
			-A/CD 01/MP3/Versão 02/03.Megu Meru.mp3 120
			-A/CD 02/MP3/01 - Kotae.mp3 80`},
		{"one title is typed differently, and its number is another's too", flac, `
			A/07 - 4N.flac 338
			A/08 - 6eighty.flac 337
			A/09 - 2side.flac 273
			A/11 - ZERO+5.flac 365
			-A/MP3/07 - 4N.mp3 163
			-A/MP3/08 - 2side.mp3 106
			-A/MP3/08 - 6eighty.mp3 121
			-A/MP3/11 - ZERO and 5.mp3 126`},
		{"other episodes of a radio show", flac, `
			A/1-01 - Radio Vol.2-1.flac 322
			A/1-02 - Radio Vol.2-2.flac 549
			A/MP3/2-01 - RADIO Turn 05.mp3 337
			A/MP3/2-02 - RADIO Turn 06.mp3 368
			A/MP3/2-03 - RADIO Turn 07.mp3 378
			A/MP3/folder.jpg 2`},
		{"as many of them, on another disc", flac, `
			A/1-01 - Radio Vol.2-1.flac 922
			A/1-02 - Radio Vol.2-2.flac 949
			A/MP3/2-01 - RADIO Turn 05.mp3 337
			A/MP3/2-02 - RADIO Turn 06.mp3 368`},
		{"as many of them, too large", flac, `
			A/01 - Radio Vol.2-1.flac 322
			A/02 - Radio Vol.2-2.flac 549
			A/MP3/01 - RADIO Turn 05.mp3 337
			A/MP3/02 - RADIO Turn 06.mp3 468`},
		{"fewer of them", flac, `
			A/01 - One.flac 300
			A/02 - Two.flac 300
			A/MP3/01 - Hitotsu.mp3 90`},
		{"without numbers", flac, `
			A/One.flac 300
			A/MP3/Hitotsu.mp3 90`},
		{"titles without a letter", flac, `
			A/01 - ♪.flac 300
			A/02 - Two.flac 300
			A/MP3/05 - ….mp3 90`},
		{"one title on two discs", flac, `
			A/1-01 - Theme.flac 300
			A/MP3/2-01 - Theme.mp3 90`},
		{"as many of them, of other lengths", mp3, `
			A/01 - Radio Vol.2-1.flac 1000
			A/02 - Radio Vol.2-2.flac 1000
			A/MP3/01 - RADIO Turn 05.mp3 100
			A/MP3/02 - RADIO Turn 06.mp3 310`},
		{"without sizes", flac, `
			A/01 - One.flac 300
			A/MP3/01 - Hitotsu.mp3 0`},
		{"a song of the album that is only there as MP3", flac, `
			A/1-01 - Day Game.flac 372
			A/2-01 - Yuma Nyan no Heya.mp3 322
			A/folder.jpg 2
			-A/MP3/1-01 - Day Game.mp3 94
			-A/MP3/2-01 - Yuma Nyan no Heya.mp3 322
			-A/MP3/folder.jpg 2`},
		{"a picture and a scan that are nowhere else", flac, `
			A/01 - One.flac 300
			-A/MP3/01 - One.mp3 90
			-A/MP3/One.m3u 1
			A/MP3/folder.jpg 1
			A/MP3/Booklet.pdf 9`},
		{"side by side", flac, `
			A/01 - One.flac 300
			-A/01 - One.mp3 90
			A/folder.jpg 1
			A/Notes.txt 1`},
		{"told by the names of the folders", flac, `
			S/Blue Sky [FLAC]/01 - One.flac 300
			-S/Blue Sky [MP3 320]/01 - One.mp3 90
			S/Red Sky (MP3)/01 - One.mp3 90
			S/Blue Sky [Ending]/01 - One.mp3 90`},
		{"TV sizes where the others have the instrumentals", flac, `
			A/01 - Avid.flac 3156
			A/06 - Avid (Instrumental).flac 2972
			A/07 - Hands Up to the Sky (Instrumental).flac 2648
			-A/MP3/01 - Avid.mp3 861
			-A/MP3/06 - Avid (Instrumental).mp3 1014
			-A/MP3/07 - Hands Up to the Sky (Instrumental).mp3 848
			-A/MP3/Versão 02/01 - Avid.mp3 1002
			A/MP3/Versão 02/06 - Avid (TV size).mp3 371
			A/MP3/Versão 02/07 - Hands Up to the Sky (TV size).mp3 355`},
		{"a TV size where the other is the whole song", flac, `
			A/03 - Colorful.flac 2972
			A/MP3/03 - Colourful -TV MIX-.mp3 371`},
		{"an instrumental where the other is sung", flac, `
			A/03 - Colorful.flac 2972
			A/MP3/03 - Colourful ~Instrumental~.mp3 949`},
		{"the same takes, with translated titles", flac, `
			A/03 - Mag Mell -TV animation Ver.-.flac 1200
			A/05 - Mag Mell -off vocal ver.-.flac 3000
			A/06 - Two Shadows (Instrumental).flac 3000
			-A/MP3/03 - Megumeru (TV size).mp3 400
			-A/MP3/05 - Megumeru ~Karaoke~.mp3 900
			-A/MP3/06 - Kage Futatsu カラオケ.mp3 900`},
		{"other albums, and a disc of the same", flac, `
			A/CD 01/1-01 - Theme.flac 300
			A/CD 02/2-01 - Theme.mp3 90
			B/01 - Theme.mp3 90
			C/Opus 1/01 - Theme.mp3 90
			C/01 - Theme.flac 300`},
		// Two MP3 versions, with sizes from the cloud.
		{"the first is as good", mp3, `
			A/01 - 000329.mp3 847
			A/02 - Milk Tablet.mp3 1047
			A/folder.jpg 8
			-A/Versão 02/01 - 3pun 29byou.mp3 838
			-A/Versão 02/02 - Milk Tablet.mp3 1039
			-A/Versão 02/Nipponsei - OP Single.txt 1`},
		{"a little larger, for the pictures inside", mp3, `
			A/CD 01/1-01 - Tomorrowland.mp3 709
			A/CD 01/1-06 - Ryūsazai.mp3 561
			-A/CD 01/Versão 02/01 - Tomorrowland.mp3 722
			-A/CD 01/Versão 02/06 - Ryusazai.mp3 574`},
		{"pictures inside, and a short song", mp3, `
			A/12 - Test.mp3 510
			A/21 - On The Uilleann Pipes.mp3 60
			-A/Versão 02/12 - Test.mp3 479
			-A/Versão 02/21 - On The Uileann Pipes.mp3 29`},
		{"pictures inside the second, and a short song", mp3, `
			A/11 - Morning.mp3 950
			A/12 - Test.mp3 900
			A/21 - Pipes.mp3 29
			-A/Versão 02/11 - Morning.mp3 981
			-A/Versão 02/12 - Test.mp3 931
			-A/Versão 02/21 - Pipes.mp3 60`},
		{"an album that is only there as MP3", flac, `
			-S/A mp3/01 - Connect.mp3 800
			-S/A mp3/02 - Dualism.mp3 700
			S/A mp3/Versão 02/01 - Connect.mp3 940
			S/A mp3/Versão 02/02 - Dualism.mp3 830
			S/B/01 - Connect.mp3 800`},
		{"the smaller one has more songs", mp3, `
			A/01 - Magia.mp3 1156
			A/02 - Magia (Magic Mix).mp3 670
			A/05 - Snow Falling.mp3 915
			-A/Versão 02/01 - Magia.mp3 1252
			-A/Versão 02/02 - snow falling.mp3 1131`},
		{"the second has more songs, and isn't larger", mp3, `
			-A/01 - Gomakashi.mp3 1033
			-A/02 - Utsuroi.mp3 945
			A/Versão 02/01 - Gomakashi.mp3 1008
			A/Versão 02/02 - Utsuroi.mp3 927
			A/Versão 02/03 - Gomakashi -TV ver.-.mp3 370`},
		{"each has a song that the other lacks", mp3, `
			A/01 - Colorful.mp3 934
			A/02 - Surely.mp3 896
			A/04 - Colorful -Instrumental-.mp3 949
			A/Versão 02/01 - Colourful.mp3 1082
			A/Versão 02/02 - Surely.mp3 1044
			A/Versão 02/04 - Colourful -movie MIX-.mp3 400`},
		{"the same, and as many aren't left", mp3, `
			A/01 - Luminous.mp3 839
			A/04 - Luminous -movie MIX-.mp3 349
			A/05 - Connect -Orchestra ver.-.mp3 318
			A/Versão 02/01 - Luminous.mp3 1006
			A/Versão 02/04 - Luminous -instrumental-.mp3 1005`},
		{"one title, and other recordings", mp3, `
			A/01 - Theme.mp3 900
			A/02 - Song.mp3 900
			A/Versão 02/01 - Theme.mp3 1000
			A/Versão 02/02 - Song.mp3 400`},
		{"one title on two discs, twice", mp3, `
			A/1-01 - Theme.mp3 900
			A/Versão 02/2-01 - Theme.mp3 1000`},
		{"titles without a letter, twice", mp3, `
			A/01 - ♪.mp3 900
			A/Versão 02/05 - ….mp3 1000`},
		{"two songs of one title", mp3, `
			A/01 - Theme.mp3 900
			A/02 - Theme.mp3 900
			A/Versão 02/01 - Theme.mp3 1000
			A/Versão 02/03 - Song.mp3 1000`},
		{"no telling which is better", mp3, `
			A/01 - Theme.mp3 0
			A/Versão 02/01 - Theme.mp3 1000`},
		{"three versions", mp3, `
			-A/01 - Theme.mp3 700
			-A/Versão 02/01 - Theme.mp3 800
			A/Versão 03/01 - Theme.mp3 1000`},
		{"three versions, each a little larger", mp3, `
			-A/01 - Theme.mp3 1000
			-A/Versão 02/01 - Theme.mp3 1040
			A/Versão 03/01 - Theme.mp3 1080`},
		{"a number typed wrong, and the FLACs tell", mp3, `
			-A/1-01 - THE ANSWER.flac 3029
			-A/1-02 - 8SIX.flac 3141
			-A/1-06 - sp∃ar.flac 3389
			-A/1-08 - 6eighty.flac 3452
			-A/1-09 - 2side.flac 2801
			-A/MP3/1-01 - THE ANSWER.mp3 773
			-A/MP3/1-02 - EIGHTY-SIX.mp3 1055
			-A/MP3/1-06 - Spear Head.mp3 1087
			-A/MP3/1-08 - Six-eighty.mp3 1080
			-A/MP3/1-09 - Two-Side.mp3 943
			A/MP3/Versão 02/01 - THE ANSWER.mp3 905
			A/MP3/Versão 02/02 - 8SIX.mp3 1241
			A/MP3/Versão 02/06 - spear.mp3 1250
			A/MP3/Versão 02/08 - 2side.mp3 1092
			A/MP3/Versão 02/08 - 6eighty.mp3 1240`},
		{"a number typed wrong, and no FLACs", mp3, `
			A/MP3/1-01 - THE ANSWER.mp3 773
			A/MP3/1-02 - EIGHTY-SIX.mp3 1055
			A/MP3/1-06 - Spear Head.mp3 1087
			A/MP3/1-08 - Six-eighty.mp3 1080
			A/MP3/1-09 - Two-Side.mp3 943
			A/MP3/Versão 02/01 - THE ANSWER.mp3 905
			A/MP3/Versão 02/02 - 8SIX.mp3 1241
			A/MP3/Versão 02/06 - spear.mp3 1250
			A/MP3/Versão 02/08 - 2side.mp3 1092
			A/MP3/Versão 02/08 - 6eighty.mp3 1240`},
		{"the second folder of FLACs tells", mp3, `
			A/FLAC/1-01 - Overture.flac 3029
			-A/Lossless/1-01 - THE ANSWER.flac 3029
			-A/Lossless/1-02 - 8SIX.flac 3141
			-A/Lossless/1-06 - sp∃ar.flac 3389
			-A/Lossless/1-08 - 6eighty.flac 3452
			-A/Lossless/1-09 - 2side.flac 2801
			A/WAV/1-01 - Overture.wav 5029
			-A/MP3/1-01 - THE ANSWER.mp3 773
			-A/MP3/1-02 - EIGHTY-SIX.mp3 1055
			-A/MP3/1-06 - Spear Head.mp3 1087
			-A/MP3/1-08 - Six-eighty.mp3 1080
			-A/MP3/1-09 - Two-Side.mp3 943
			A/MP3/Versão 02/01 - THE ANSWER.mp3 905
			A/MP3/Versão 02/02 - 8SIX.mp3 1241
			A/MP3/Versão 02/06 - spear.mp3 1250
			A/MP3/Versão 02/08 - 2side.mp3 1092
			A/MP3/Versão 02/08 - 6eighty.mp3 1240`},
		{"a number typed wrong in the first", mp3, `
			-A/01 - One.flac 3000
			-A/02 - Two.flac 3000
			-A/MP3/01 - One.mp3 900
			-A/MP3/01 - Two.mp3 900
			A/MP3/Versão 02/01 - Hitotsu.mp3 1000
			A/MP3/Versão 02/02 - Futatsu.mp3 1000`},
		{"a number typed wrong, and one more song", mp3, `
			-A/01 - One.flac 3000
			-A/02 - Two.flac 3000
			-A/MP3/01 - Hitotsu.mp3 900
			-A/MP3/02 - Futatsu.mp3 900
			A/MP3/Versão 02/01 - One.mp3 1000
			A/MP3/Versão 02/01 - Two.mp3 1000
			A/MP3/Versão 02/03 - Three.mp3 1000`},
		{"like the FLACs, but not as long as the other", mp3, `
			-A/01 - One.flac 3000
			-A/02 - Two.flac 3000
			A/MP3/01 - Hitotsu.mp3 900
			A/MP3/02 - Futatsu.mp3 900
			A/MP3/Versão 02/01 - One.mp3 1000
			A/MP3/Versão 02/01 - Two.mp3 350`},
		{"not all of one is there as FLAC", mp3, `
			-A/01 - One.flac 3000
			A/02 - Two.flac 3000
			A/MP3/01 - One.mp3 900
			A/MP3/03 - Mittsu.mp3 900
			A/MP3/Versão 02/01 - One.mp3 1000
			A/MP3/Versão 02/04 - Three.mp3 1000`},
		{"another kind of file", mp3, `
			A/01 - Theme.m4a 700
			A/Versão 02/01 - Theme.mp3 1000`},
		{"two versions of a radio show next to the FLACs of others", flac, `
			A/1-01 - Radio Vol.2-1.flac 3220
			-A/MP3/2-01 - Turn 05.mp3 337
			-A/MP3/2-02 - Turn 06.mp3 368
			A/MP3/Versão 02/2-01 - Turn 05.mp3 437
			A/MP3/Versão 02/2-02 - Turn 06.mp3 468`},
		{"all versions", "", `
			A/01 - Theme.mp3 700
			A/Versão 02/01 - Theme.mp3 1000`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var files []anitsu.RemoteFile
			var want []string
			for _, line := range strings.Split(strings.TrimSpace(tt.files), "\n") {
				line = strings.TrimSpace(line)
				at := strings.LastIndexByte(line, ' ')
				f := anitsu.RemoteFile{RemotePath: strings.TrimPrefix(line[:at], "-")}
				if _, err := fmt.Sscan(line[at:], &f.Size); err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
				if line[0] == '-' {
					want = append(want, f.RemotePath)
				}
			}
			left, out := inOneFormat(files, tt.format)
			var got []string
			for _, f := range out {
				got = append(got, f.RemotePath)
			}
			if !slices.Equal(got, want) {
				t.Errorf("left out %q\nwant     %q", got, want)
			}
			if len(left)+len(out) != len(files) {
				t.Errorf("%d and %d of %d", len(left), len(out), len(files))
			}
		})
	}
}

// The better version of an album may be in the folder of the other, which has the
// picture: that is still the album's.
func TestTheVersionThatStaysHasItsPicture(t *testing.T) {
	var files []anitsu.RemoteFile
	for name, size := range map[string]int64{"01 - Theme.flac": 3000, "MP3/01 - Theme.mp3": 700, "MP3/folder.jpg": 9, "MP3/Versão 02/01 - Theme.mp3": 1000} {
		files = append(files, anitsu.RemoteFile{RemotePath: "Show/OST/Album/" + name, Size: size})
	}
	left, _ := inOneFormat(files, config.OSTMP3)
	var music []musicFile
	for _, f := range left {
		music = append(music, musicFile{rel: f.RemotePath, size: f.Size})
	}
	dirs := songDirs(music)
	if len(left) != 2 || len(dirs) != 1 || path.Base(dirs[0].dir) != "Versão 02" || len(dirs[0].near) != 1 || path.Base(dirs[0].near[0].rel) != "folder.jpg" {
		t.Errorf("of %+v, the folders without a picture are %+v", left, dirs)
	}
}

// The OST that goes along comes in the format that was asked for, and what stays
// out is told.
func TestTheOSTComesInOneFormat(t *testing.T) {
	cloud := beatsCloud(t, 3)
	cloud.Put(beats+"/Radio/1-01 - Special.flac", []byte("a radio show"))
	cloud.Put(beats+"/Radio/MP3/2-01 - Turn 1.mp3", []byte("another"))
	for format, want := range map[string][2]int{"": {8, 0}, config.OSTFLAC: {5, 3}, config.OSTMP3: {5, 3}} {
		var out int64
		plan := AttachExtrasForRoots(context.Background(), paths.Plan{}, []string{"Angel Beats"}, nil, PlanExtrasOptions{
			Client:     cloud.Client,
			Catalog:    beatsCatalog,
			IncludeOST: true,
			OSTFormat:  format,
			OnLeftOut:  func(size int64) { out += size },
		})
		var other []string
		for _, it := range plan.Items {
			if format != "" && path.Ext(it.RelPath) != "."+format {
				other = append(other, it.RelPath)
			}
		}
		if len(plan.Items) != want[0] || out != int64(want[1]) || format != "" && len(other) != 1 {
			t.Errorf("%q: %d files, %d bytes left out, and in the other format %q", format, len(plan.Items), out, other)
		}
	}
}

// Who has the OST come along says in what format, or the choice would count for
// some transfers and not for others.
func TestEveryTransferKnowsTheFormatOfItsOST(t *testing.T) {
	fset := token.NewFileSet()
	found := 0
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() && d.Name() == "config" { // the settings themselves
			return fs.SkipDir
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			var has []string
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok {
						has = append(has, key.Name)
					}
				}
			}
			if slices.Contains(has, "OST") && slices.Contains(has, "Kind") || slices.Contains(has, "IncludeOST") {
				if found++; !slices.Contains(has, "OSTFormat") {
					t.Errorf("%s: no OSTFormat", fset.Position(lit.Pos()))
				}
			}
			return true
		})
		return nil
	})
	if err != nil || found < 20 {
		t.Errorf("found %d, %v", found, err)
	}
}
