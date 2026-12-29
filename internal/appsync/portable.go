package appsync

import (
	"bytes"
	"cmp"
	"encoding/json"
	"sort"

	"anicli-tui/internal/config"
)

// PortableSettings captures all cloud-portable user preferences and encrypted
// credentials while intentionally excluding machine-specific filesystem paths
// and local binary locations (DownloadDir, TempDir, FFmpegBin, RcloneBin).
type PortableSettings struct {
	DefaultRemote       string   `json:"default_remote"`
	ExtraRemotes        []string `json:"extra_remotes"`
	SyncRemote          string   `json:"sync_remote"`
	TempRemote          string   `json:"temp_remote"`
	DefaultPassword     string   `json:"default_password"`
	IncludeCovers       bool     `json:"include_covers"`
	IncludeOST          bool     `json:"include_ost"`
	OSTFormat           string   `json:"ost_format"` // never "", which is of a version that doesn't know of it
	FFmpegReencode      bool     `json:"ffmpeg_reencode"`
	FFmpegHTTPInput     bool     `json:"ffmpeg_http_input"`
	FFmpegSkipSameCodec bool     `json:"ffmpeg_skip_same_codec"`
	FFmpegSkipCodecs    []string `json:"ffmpeg_skip_codecs"`
	FFmpegCodec         string   `json:"ffmpeg_codec"`
	FFmpegCRF           int      `json:"ffmpeg_crf"`
	FFmpegPreset        string   `json:"ffmpeg_preset"`
	FFmpegThreads       int      `json:"ffmpeg_threads"`
	FFmpegAudio         string   `json:"ffmpeg_audio"`
	FFmpegExtraArgs     string   `json:"ffmpeg_extra_args"`
	Threads             int      `json:"threads"`
	Concurrency         int      `json:"concurrency"`
	ChunkSizeMB         int      `json:"chunk_size_mb"`
	RAMBufferMB         int      `json:"ram_buffer_mb"`
	DriveChunkSize      string   `json:"drive_chunk_size"`
	RcloneFlags         []string `json:"rclone_flags"`
	BaseURL             string   `json:"base_url"`
	NyaaBaseURL         string   `json:"nyaa_base_url"`
	NyaaCategory        string   `json:"nyaa_category"`
	NyaaFilter          string   `json:"nyaa_filter"`
	TorrentSeedRatio    float64  `json:"torrent_seed_ratio"`
	MALClientID         string   `json:"mal_client_id"`
	MALClientSecret     string   `json:"mal_client_secret"`
	MALRedirectURI      string   `json:"mal_redirect_uri"`

	GoogleClientID     string `json:"google_client_id"`
	GoogleClientSecret string `json:"google_client_secret"`

	MuxPresets []config.MuxPreset `json:"mux_presets"`
	MuxPreset  string             `json:"mux_preset"`
	MuxTag     string             `json:"mux_tag"`
}

// ToPortableSettings extracts the portable subset from s with normalized
// non-nil slices so canonical JSON comparisons are deterministic.
func ToPortableSettings(s config.Settings) PortableSettings {
	c := s.Clamped()
	skip := make([]string, len(c.FFmpegSkipCodecs))
	copy(skip, c.FFmpegSkipCodecs)
	rflags := make([]string, len(c.RcloneFlags))
	copy(rflags, c.RcloneFlags)
	return PortableSettings{
		DefaultRemote:       c.DefaultRemote,
		ExtraRemotes:        append([]string{}, c.ExtraRemotes...),
		SyncRemote:          c.SyncRemote,
		TempRemote:          c.TempRemote,
		DefaultPassword:     c.DefaultPassword,
		IncludeCovers:       c.IncludeCovers,
		IncludeOST:          c.IncludeOST,
		OSTFormat:           cmp.Or(c.OSTFormat, config.OSTFormats[0]),
		FFmpegReencode:      c.FFmpegReencode,
		FFmpegHTTPInput:     c.FFmpegHTTPInput,
		FFmpegSkipSameCodec: c.FFmpegSkipSameCodec,
		FFmpegSkipCodecs:    skip,
		FFmpegCodec:         c.FFmpegCodec,
		FFmpegCRF:           c.FFmpegCRF,
		FFmpegPreset:        c.FFmpegPreset,
		FFmpegThreads:       c.FFmpegThreads,
		FFmpegAudio:         c.FFmpegAudio,
		FFmpegExtraArgs:     c.FFmpegExtraArgs,
		Threads:             c.Threads,
		Concurrency:         c.Concurrency,
		ChunkSizeMB:         c.ChunkSizeMB,
		RAMBufferMB:         c.RAMBufferMB,
		DriveChunkSize:      c.DriveChunkSize,
		RcloneFlags:         rflags,
		BaseURL:             c.BaseURL,
		NyaaBaseURL:         c.NyaaBaseURL,
		NyaaCategory:        c.NyaaCategory,
		NyaaFilter:          c.NyaaFilter,
		TorrentSeedRatio:    c.TorrentSeedRatio,
		MALClientID:         c.MALClientID,
		MALClientSecret:     c.MALClientSecret,
		MALRedirectURI:      c.MALRedirectURI,
		GoogleClientID:      c.GoogleClientID,
		GoogleClientSecret:  c.GoogleClientSecret,
		MuxPresets:          append([]config.MuxPreset{}, c.MuxPresets...),
		MuxPreset:           c.MuxPreset,
		MuxTag:              c.MuxTag,
	}
}

// Normalize ensures non-nil slices and canonical clamped values.
func (p PortableSettings) Normalize() PortableSettings {
	merged := ApplyPortableSettings(config.DefaultSettings(), p)
	return ToPortableSettings(merged)
}

// MarshalCanonical serializes p in deterministic indented JSON.
func (p PortableSettings) MarshalCanonical() ([]byte, error) {
	return json.MarshalIndent(p.Normalize(), "", "  ")
}

// ApplyPortableSettings copies all portable fields onto base while preserving
// base's machine-specific fields (DownloadDir, TempDir, FFmpegBin, RcloneBin).
func ApplyPortableSettings(base config.Settings, p PortableSettings) config.Settings {
	out := base
	out.DefaultRemote = p.DefaultRemote
	if p.ExtraRemotes != nil { // nil: synced by a version with a single remote
		out.ExtraRemotes = append([]string(nil), p.ExtraRemotes...)
	}
	out.SyncRemote = p.SyncRemote
	out.TempRemote = p.TempRemote
	out.DefaultPassword = p.DefaultPassword
	out.IncludeCovers = p.IncludeCovers
	out.IncludeOST = p.IncludeOST
	if p.OSTFormat != "" {
		out.OSTFormat = p.OSTFormat
	}
	out.FFmpegReencode = p.FFmpegReencode
	out.FFmpegHTTPInput = p.FFmpegHTTPInput
	out.FFmpegSkipSameCodec = p.FFmpegSkipSameCodec
	out.FFmpegSkipCodecs = append([]string(nil), p.FFmpegSkipCodecs...)
	out.FFmpegCodec = p.FFmpegCodec
	out.FFmpegCRF = p.FFmpegCRF
	out.FFmpegPreset = p.FFmpegPreset
	out.FFmpegThreads = p.FFmpegThreads
	out.FFmpegAudio = p.FFmpegAudio
	out.FFmpegExtraArgs = p.FFmpegExtraArgs
	out.Threads = p.Threads
	out.Concurrency = p.Concurrency
	out.ChunkSizeMB = p.ChunkSizeMB
	out.RAMBufferMB = p.RAMBufferMB
	out.DriveChunkSize = p.DriveChunkSize
	out.RcloneFlags = append([]string(nil), p.RcloneFlags...)
	out.BaseURL = p.BaseURL
	if p.NyaaBaseURL != "" {
		out.NyaaBaseURL = p.NyaaBaseURL
	}
	if p.NyaaCategory != "" {
		out.NyaaCategory = p.NyaaCategory
	}
	if p.NyaaFilter != "" {
		out.NyaaFilter = p.NyaaFilter
	}
	out.TorrentSeedRatio = p.TorrentSeedRatio
	out.MALClientID = p.MALClientID
	out.MALClientSecret = p.MALClientSecret
	out.MALRedirectURI = p.MALRedirectURI
	if p.GoogleClientID != "" { // of a version that knows of it
		out.GoogleClientID, out.GoogleClientSecret = p.GoogleClientID, p.GoogleClientSecret
	}
	if p.MuxTag != "" {
		out.MuxTag = p.MuxTag
	}
	if p.MuxPresets != nil { // nil: synced by a version without presets
		out.MuxPresets = append([]config.MuxPreset(nil), p.MuxPresets...)
		out.MuxPreset = p.MuxPreset
	}
	return out.Clamped()
}

func canonicalFieldMap(raw []byte) (map[string]json.RawMessage, error) {
	var p PortableSettings
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	norm, err := p.MarshalCanonical()
	if err != nil {
		return nil, err
	}
	m := make(map[string]json.RawMessage)
	if err := json.Unmarshal(norm, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// mergePortableSettings performs field-level 3-way JSON merge across portable
// configuration fields and returns the merged PortableSettings, its canonical
// JSON, whether there was any true field conflict, and a human-readable detail.
func mergePortableSettings(
	baseRaw, localRaw, remoteRaw []byte,
	localNewer bool,
	policy ConflictPolicy,
) (PortableSettings, []byte, int, error) {
	defRaw, _ := ToPortableSettings(config.DefaultSettings()).MarshalCanonical()
	defMap, err := canonicalFieldMap(defRaw)
	if err != nil {
		return PortableSettings{}, nil, 0, err
	}
	locMap, err := canonicalFieldMap(localRaw)
	if err != nil {
		return PortableSettings{}, nil, 0, err
	}
	remMap, err := canonicalFieldMap(remoteRaw)
	if err != nil {
		return PortableSettings{}, nil, 0, err
	}

	hasBase := len(bytes.TrimSpace(baseRaw)) > 0
	var baseMap map[string]json.RawMessage
	if hasBase {
		baseMap, err = canonicalFieldMap(baseRaw)
		if err != nil {
			hasBase = false
		}
	}

	keys := make([]string, 0, len(defMap))
	seen := make(map[string]struct{}, len(defMap))
	for _, mp := range []map[string]json.RawMessage{defMap, locMap, remMap} {
		for k := range mp {
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)

	outMap := make(map[string]json.RawMessage, len(keys))
	conflicts := 0
	for _, k := range keys {
		lv := compactJSON(locMap[k])
		rv := compactJSON(remMap[k])
		dv := compactJSON(defMap[k])

		if bytes.Equal(lv, rv) {
			outMap[k] = lv
			continue
		}

		if hasBase {
			bv, ok := baseMap[k]
			if ok {
				bv = compactJSON(bv)
				locCh := !bytes.Equal(lv, bv)
				remCh := !bytes.Equal(rv, bv)
				switch {
				case locCh && !remCh:
					outMap[k] = lv
				case remCh && !locCh:
					outMap[k] = rv
				default:
					conflicts++
					outMap[k] = pickSettingConflictValue(lv, rv, localNewer, policy)
				}
				continue
			}
		}

		switch {
		case bytes.Equal(lv, dv):
			outMap[k] = rv
		case bytes.Equal(rv, dv):
			outMap[k] = lv
		default:
			conflicts++
			outMap[k] = pickSettingConflictValue(lv, rv, localNewer, policy)
		}
	}

	mergedRaw, err := json.Marshal(outMap)
	if err != nil {
		return PortableSettings{}, nil, conflicts, err
	}
	var merged PortableSettings
	if err := json.Unmarshal(mergedRaw, &merged); err != nil {
		return PortableSettings{}, nil, conflicts, err
	}
	canon, err := merged.MarshalCanonical()
	return merged.Normalize(), canon, conflicts, err
}

func pickSettingConflictValue(lv, rv json.RawMessage, localNewer bool, policy ConflictPolicy) json.RawMessage {
	switch policy {
	case ConflictRemote:
		return rv
	case ConflictLocal:
		return lv
	default:
		if localNewer {
			return lv
		}
		return rv
	}
}

func compactJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return raw
	}
	return buf.Bytes()
}
