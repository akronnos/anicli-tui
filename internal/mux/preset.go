package mux

import (
	"slices"
	"strings"

	"anicli-tui/internal/config"
)

// PresetSources returns what the preset p takes from the given targets. When
// p uses one source for both kinds of tracks, the kind without targets gets
// those of the other.
func PresetSources(p config.MuxPreset, audio, subs []string) (TrackSource, TrackSource) {
	if p.SameSource {
		if len(audio) == 0 {
			audio = subs
		} else if len(subs) == 0 {
			subs = audio
		}
	}
	return presetTracks(p.Audio, audio, p.SameSource), presetTracks(p.Subs, subs, p.SameSource)
}

func presetTracks(t config.MuxTracks, targets []string, optional bool) TrackSource {
	src := TrackSource{Targets: slices.Clone(targets), Default: t.Default}
	if len(targets) == 0 {
		// Only the video's own tracks are left to choose from.
		if t.Keep {
			src.Langs = slices.Clone(t.KeepLangs)
		}
		return src
	}
	src.Langs, src.Keep, src.Optional = slices.Clone(t.Langs), t.Keep, optional
	if t.Keep {
		src.KeepLangs = slices.Clone(t.KeepLangs)
	}
	return src
}

// DescribePreset says in a sentence what p does.
func DescribePreset(p config.MuxPreset) string {
	from := "da fonte"
	if p.SameSource {
		from = "da mesma fonte"
	}
	side := func(t config.MuxTracks, all string) string {
		s := langNames(t.Langs, all) + " " + from
		if t.Keep {
			s += " + " + langNames(t.KeepLangs, all) + " do vídeo"
		}
		if t.Default != "" {
			s += " (padrão " + nonEmpty(normLang(t.Default), t.Default) + ")"
		}
		return s
	}
	return "Áudio: " + side(p.Audio, "todos") + ". Legendas: " + side(p.Subs, "todas") + "."
}

func langNames(langs []string, all string) string {
	return nonEmpty(strings.Join(normLangs(langs), "/"), all)
}
