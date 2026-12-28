package mux

import "testing"

func TestParseEpisode(t *testing.T) {
	for _, tc := range []struct {
		path string
		want string // epKey.String
		v    int
	}{
		{"[SubsPlease] Sousou no Frieren - 05 (1080p) [A1B2C3D4].mkv", "E05", 1},
		{"[SubsPlease] Sousou no Frieren S2 - 05v2 (1080p) [A1B2C3D4].mkv", "S02E05", 2},
		{"Frieren.S01E05.1080p.WEB-DL.AAC2.0.H.264-GRP.mkv", "S01E05", 1},
		{"Frieren S01E05v2 The Title.mkv", "S01E05", 2},
		{"Show 1x05.mkv", "S01E05", 1},
		{"Show S01 E05 (1920x1080 x265).mkv", "S01E05", 1},
		{"Frieren/Season 2/ep01.mkv", "S02E01", 1},
		{"Frieren/2ª Temporada/Episódio 07.mp4", "S02E07", 1},
		{"[Judas] Frieren (Season 1) [1080p]/[Judas] Frieren - S01E28.mkv", "S01E28", 1},
		{"Mob Psycho 100 - 03.mkv", "E03", 1},
		{"Mob Psycho 100 II - 03 [BD 1080p].mkv", "S02E03", 1},
		{"[Coalgirls]_Clannad_After_Story_24_(1920x1080_Blu-Ray_FLAC)_[ABCDEF12].mkv", "E24", 1},
		{"[Moozzi2] Show - 13.5 (BD 1920x1080 x.264 Flac).mkv", "E13.5", 1},
		{"Show.13.5.mkv", "E13.5", 1},
		{"[Group][Show][05][1080P][GB].mp4", "E05", 1},
		{"[Group][Show][12 END][720].mp4", "E12", 1},
		{"[Group][2021][Show][03][1080].mkv", "E03", 1},
		{"05 - O Dia Especial.mkv", "E05", 1},
		{"05.mkv", "E05", 1},
		{"Show - 05 - Special Training.mkv", "E05", 1},
		{"Show - 05 - 10 Years Later.mkv", "E05", 1},
		{"86 - Eighty Six - 05.mkv", "E05", 1},
		{"One Piece - 1085 (1080p).mkv", "E1085", 1},
		{"Show 3rd Season 08.mkv", "S03E08", 1},
		{"Show S2 - 01.mkv", "S02E01", 1},
		{"Show Season 2/Show - 12.mkv", "S02E12", 1},
		{"Show T2 EP 03.mkv", "S02E03", 1},
		{"Overlord IV - 03 (1080p).mkv", "S04E03", 1},
		{"Show - NCOP1 [BD].mkv", "NCOP1", 1},
		{"Show S2 - NCED02a (BD).mkv", "S02 NCED2a", 1},
		{"Show Creditless Opening 2.mkv", "NCOP2", 1},
		{"Show - S01E12 NCED (BD).mkv", "S01 NCED12", 1},
		{"Show/NCOP.mkv", "NCOP", 1},
		{"Show OVA - 01 [BD].mkv", "OVA1", 1},
		{"Show OVA2v2.mkv", "OVA2", 2},
		{"Show/OVAs/03.mkv", "OVA3", 1},
		{"Show - SP02.mkv", "SP2", 1},
		{"Show S00E02.mkv", "SP2", 1},
		{"Show/Specials/Special 2.mkv", "SP2", 1},
		{"Kimi no Na wa. (2016) [1080p].mkv", "", 1},
		{"ep05.por.ass", "E05", 1},
		{"Show - 05.pt-BR.srt", "E05", 1},
		{"Show - 05 [por].ass", "E05", 1},
	} {
		k := parseEpisode(tc.path)
		if k.String() != tc.want || k.version != tc.v {
			t.Errorf("%s: got %q v%d, want %q v%d", tc.path, k, k.version, tc.want, tc.v)
		}
	}
}
