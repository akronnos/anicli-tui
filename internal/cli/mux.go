package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

func newMuxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "mux",
		Aliases: []string{"mesclar", "merge"},
		Short:   "Junta vídeo, áudio e legendas de arquivos diferentes num só .mkv, sem re-encodar",
		Long: "Junta o vídeo de uma fonte com o áudio e/ou as legendas de outras num .mkv por\n" +
			"episódio, copiando as faixas como são (requer FFmpeg). As fontes podem ser de\n" +
			"qualquer tipo aceito pelo anicli: Anitsu Cloud, World Cloud, Nyaa, AnimeTosho,\n" +
			"contêineres .tar.enc (remote:), pastas/arquivos locais e remotos rclone.\n\n" +
			"Pastas e torrents inteiros são casados por temporada e número do episódio. O que\n" +
			"não tem par é listado em vez de adivinhado; use --dry-run para só conferir.\n" +
			"Repita --audio e --subs para juntar faixas de várias fontes no mesmo episódio.\n" +
			"O atraso de cada episódio é medido comparando o áudio das outras fontes com o do\n" +
			"vídeo (o japonês, se houver; uma dublagem também serve, pela música e efeitos).\n" +
			"Legendas soltas (.ass/.srt) não têm áudio: entram sem atraso, ou com o informado.\n" +
			"--audio-delay/--subs-delay usam um atraso fixo no lugar da medida (0: nenhum).\n" +
			"Episódios de cortes diferentes, cuja sincronia muda no meio, ficam de fora: um\n" +
			"atraso só não os acerta. --different-cuts os mescla com o atraso do começo.",
	}
	cmd.AddCommand(newMuxDownloadCmd(), newMuxStreamCmd(), newMuxPresetsCmd())
	return cmd
}

const muxExamples = `  # vídeo do Nyaa, dublagem do Anitsu e legendas do AnimeTosho
  anicli mux %[1]s --video nyaa:1234567 --audio "Animes/Letra F/Frieren" --audio-lang por \
    --subs tosho:686871 --subs-lang por%[2]s
  # duas dublagens e legendas de dois grupos, a segunda 1,5 s mais tarde (atraso fixo)
  anicli mux %[1]s --video nyaa:1234567 --audio ~/Dub/PT --audio ~/Dub/EN \
    --subs nyaa:7654321 --subs ~/Legendas/Fansub --subs-delay 0,1500%[2]s
  # várias legendas da mesma fonte: --dry-run numera as faixas, --subs-track escolhe
  anicli mux %[1]s --video nyaa:1234567 --subs nyaa:7654321 --subs-track 1,3%[2]s
  anicli mux %[1]s --video nyaa:1234567 --subs nyaa:7654321 --subs-track "por signs" --subs-track eng%[2]s
  # legendas soltas (.ass/.srt) meio segundo mais cedo, mantendo as do vídeo
  anicli mux %[1]s --video ~/Videos/Frieren --subs ~/Legendas/Frieren --subs-delay -500 --keep-subs%[2]s
  # predefinição: áudio jpn do vídeo + por da outra fonte, e as legendas das duas
  anicli mux %[1]s --preset dual --video nyaa:1234567 --subs nyaa:7654321%[2]s
  # só conferir quais episódios formam par
  anicli mux %[1]s --video nyaa:1234567 --audio "remote:gdrive:Letra F/Frieren.tar.enc" --dry-run`

type cliMuxFlags struct {
	video, audio, subs    []string
	audioLangs, subsLangs []string
	audioTracks           []string
	subsTracks            []string
	audioDelay, subsDelay []int
	audioDefault          string
	subsDefault           string
	keepAudio, keepSubs   []string
	preset                string
	tag                   string
	dryRun                bool
	tempDir               string
	askPassword           bool
	passwordStdin         bool
	covers, noCovers      bool
	differentCuts         bool
}

// keepAll is the value of --keep-audio and --keep-subs without languages.
const keepAll = "todos"

// registerTracks adds the flags a preset can hold.
func (f *cliMuxFlags) registerTracks(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.StringSliceVar(&f.audioLangs, "audio-lang", nil, "Só o áudio nestes idiomas, o primeiro como padrão (ex.: por,jpn)")
	fl.StringSliceVar(&f.subsLangs, "subs-lang", nil, "Só as legendas nestes idiomas, o primeiro como padrão (ex.: por,eng)")
	fl.StringSliceVar(&f.keepAudio, "keep-audio", nil, "Manter também o áudio do próprio vídeo: todo, ou --keep-audio=jpn")
	fl.StringSliceVar(&f.keepSubs, "keep-subs", nil, "Manter também as legendas do próprio vídeo: todas, ou --keep-subs=por,eng")
	fl.Lookup("keep-audio").NoOptDefVal = keepAll
	fl.Lookup("keep-subs").NoOptDefVal = keepAll
	fl.StringVar(&f.audioDefault, "audio-default", "", "Idioma do áudio padrão, que também vem primeiro (ex.: jpn)")
	fl.StringVar(&f.subsDefault, "subs-default", "", "Idioma da legenda padrão, que também vem primeiro (ex.: por)")
}

func (f *cliMuxFlags) register(cmd *cobra.Command) {
	f.registerTracks(cmd)
	fl := cmd.Flags()
	fl.StringVar(&f.tag, "tag", "", "Tag no lugar da do grupo no nome dos arquivos, ex.: --tag Eu vira \"[Eu] …\" (padrão: mux_tag; vazia tira a do grupo)")
	fl.StringVar(&f.preset, "preset", "", "Predefinição de faixas (veja `anicli mux presets`); as outras opções prevalecem sobre ela")
	fl.StringArrayVar(&f.video, "video", nil, "Fonte do vídeo; dá nome aos arquivos gerados (repetível)")
	fl.StringArrayVar(&f.audio, "audio", nil, "Fonte do áudio (repita para somar fontes; sem ela, fica o áudio do vídeo)")
	fl.StringArrayVar(&f.subs, "subs", nil, "Fonte das legendas: vídeos ou .ass/.srt/.vtt/.sup (repita para somar fontes; sem ela, ficam as do vídeo)")
	fl.StringArrayVar(&f.audioTracks, "audio-track", nil, "Só estas faixas de áudio, a primeira como padrão: número do --dry-run ou texto (idioma, nome); repetível")
	fl.StringArrayVar(&f.subsTracks, "subs-track", nil, "Só estas legendas, a primeira como padrão: número do --dry-run ou texto (ex.: 1,3 ou \"por signs\"); repetível")
	fl.IntSliceVar(&f.audioDelay, "audio-delay", nil, "Atraso fixo do áudio de --audio em ms, um para todas as fontes ou um por fonte (negativo adianta); sem ele, é medido pelo áudio")
	fl.IntSliceVar(&f.subsDelay, "subs-delay", nil, "Atraso fixo das legendas de --subs em ms, um para todas as fontes ou um por fonte (negativo adianta); sem ele, é medido pelo áudio")
	fl.BoolVar(&f.differentCuts, "different-cuts", false, "Mesclar também os episódios cuja sincronia muda no meio (cortes diferentes), com o atraso do começo")
	fl.BoolVar(&f.dryRun, "dry-run", false, "Só mostrar os pares e as faixas, sem mesclar")
	fl.StringVar(&f.tempDir, "temp-dir", "", "Pasta temporária (padrão: maior disco disponível)")
	fl.BoolVar(&f.askPassword, "ask-password", false, "Perguntar a senha dos contêineres interativamente")
	fl.BoolVar(&f.passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	fl.BoolVar(&f.covers, "covers", true, "Incluir a capa (cover.jpg) do anime e a de cada temporada nas pastas deles")
	fl.BoolVar(&f.noCovers, "no-covers", false, "Não incluir capas")
	_ = cmd.MarkFlagRequired("video")
}

// check rejects flags that would silently do nothing.
func (f *cliMuxFlags) check() error {
	if len(f.audio) == 0 && len(f.subs) == 0 {
		return errors.New("informe de onde vem o áudio (--audio) e/ou as legendas (--subs)")
	}
	if len(f.audio) == 0 && (len(f.audioDelay) > 0 || len(f.keepAudio) > 0) {
		return errors.New("--audio-delay e --keep-audio valem para a fonte de --audio, que não foi informada")
	}
	if len(f.subs) == 0 && (len(f.subsDelay) > 0 || len(f.keepSubs) > 0) {
		return errors.New("--subs-delay e --keep-subs valem para a fonte de --subs, que não foi informada")
	}
	if len(f.audioTracks) > 0 && len(f.audioLangs) > 0 {
		return errors.New("use --audio-lang ou --audio-track, não os dois")
	}
	if len(f.subsTracks) > 0 && len(f.subsLangs) > 0 {
		return errors.New("use --subs-lang ou --subs-track, não os dois")
	}
	return nil
}

// keepFlag reads --keep-audio or --keep-subs: whether to keep the video's
// tracks, and in which languages.
func keepFlag(v []string) (keep bool, langs []string) {
	for _, l := range v {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case "false", "":
			return false, nil
		case keepAll, "todas", "true":
			return true, nil
		}
		langs = append(langs, l)
	}
	return len(langs) > 0, langs
}

// applyTo changes in t what the flags given say.
func (f *cliMuxFlags) applyTo(cmd *cobra.Command, kind string, t *config.MuxTracks) {
	langs, keep, def := f.audioLangs, f.keepAudio, f.audioDefault
	if kind == "subs" {
		langs, keep, def = f.subsLangs, f.keepSubs, f.subsDefault
	}
	if cmd.Flags().Changed(kind + "-lang") {
		t.Langs = langs
	}
	if cmd.Flags().Changed("keep-" + kind) {
		t.Keep, t.KeepLangs = keepFlag(keep)
	}
	if cmd.Flags().Changed(kind + "-default") {
		t.Default = def
	}
}

// sources says where the audio and the subtitles come from and what to take:
// what the preset does, with the other flags on top.
func (f *cliMuxFlags) sources(cmd *cobra.Command, settings config.Settings) (audio, subs mux.TrackSource, err error) {
	var p config.MuxPreset
	if f.preset != "" {
		var ok bool
		if p, ok = settings.FindMuxPreset(f.preset); !ok {
			var names []string
			for _, p := range settings.AllMuxPresets() {
				names = append(names, p.Name)
			}
			return audio, subs, fmt.Errorf("não há a predefinição %q (há: %s)", f.preset, strings.Join(names, ", "))
		}
		if p.SameSource && len(f.audio) == 0 {
			f.audio = f.subs
			if len(f.audioDelay) == 0 {
				f.audioDelay = f.subsDelay
			}
		} else if p.SameSource && len(f.subs) == 0 {
			f.subs = f.audio
			if len(f.subsDelay) == 0 {
				f.subsDelay = f.audioDelay
			}
		}
	}
	if err := f.check(); err != nil {
		return audio, subs, err
	}
	f.applyTo(cmd, "audio", &p.Audio)
	f.applyTo(cmd, "subs", &p.Subs)
	audio, subs = mux.PresetSources(p, f.audio, f.subs)
	// Without a source, the languages are about the video's own tracks.
	for _, own := range []struct {
		src   *mux.TrackSource
		langs []string
	}{{&audio, f.audioLangs}, {&subs, f.subsLangs}} {
		if len(own.src.Targets) == 0 && len(own.langs) > 0 {
			own.src.Langs = own.langs
		}
	}
	audio.Delays, subs.Delays = millis(f.audioDelay), millis(f.subsDelay)
	return audio, subs, nil
}

func millis(in []int) []time.Duration {
	var out []time.Duration
	for _, ms := range in {
		out = append(out, time.Duration(ms)*time.Millisecond)
	}
	return out
}

// prepare finds and pairs the sources, and prints the pairs. needPassword
// asks for the password even when no source is encrypted.
func (f *cliMuxFlags) prepare(ctx context.Context, cmd *cobra.Command, settings config.Settings, needPassword bool) (plan *mux.Plan, password string, status *statusLine, err error) {
	audio, subs, err := f.sources(cmd, settings)
	if err != nil {
		return nil, "", nil, err
	}
	targets := slices.Concat(f.video, audio.Targets, subs.Targets)
	needs := player.NeedsFor(targets)
	reenc := transfer.ReencodeOptionsFromSettings(settings)
	if dir := strings.TrimSpace(f.tempDir); dir != "" {
		reenc.TempDir = dir
	}
	res := player.ResolveOptions{
		RcloneBin:       settings.RcloneBin,
		RcloneFlags:     settings.RcloneFlags,
		NyaaBaseURL:     settings.NyaaBaseURL,
		TempDir:         reenc.TempDir,
		FallbackTempDir: reenc.FallbackTempDir,
	}
	if len(needs.Anitsu) > 0 {
		client, _, cerr := requireClientForTargets(ctx, needs.Anitsu)
		if cerr != nil {
			return nil, "", nil, cerr
		}
		res.Client = client
	}
	if needs.Password || needPassword {
		password, err = config.ResolvePassword(settings, config.PasswordOptions{
			AskInteractive: f.askPassword,
			FromStdin:      f.passwordStdin,
			PromptLabel:    "Senha do contêiner (.tar.enc)",
		})
		if err != nil {
			return nil, "", nil, err
		}
		res.Password = password
	}
	covers := settings.IncludeCovers
	if cmd.Flags().Changed("covers") {
		covers = f.covers
	}
	covers = covers && !f.noCovers && !f.dryRun
	tag := settings.MuxTag
	if cmd.Flags().Changed("tag") {
		tag = f.tag
	}

	status = newStatusLine(os.Stderr)
	defer status.Clear()
	var cat []catalog.Entry
	if covers || len(needs.Anitsu) > 0 || needs.Torrent {
		status.Set("Carregando catálogo...")
		cat = loadCombinedCatalogForTargets(ctx, f.video, false)
	}
	plan, err = mux.Prepare(ctx, mux.Options{
		Video:         f.video,
		Audio:         audio,
		Subs:          subs,
		Resolve:       res,
		FFmpegBin:     reenc.Bin,
		Threads:       settings.Threads,
		ChunkSizeMB:   settings.ChunkSizeMB,
		RAMBufferMB:   settings.RAMBufferMB,
		Catalog:       cat,
		IncludeCovers: covers,
		Tag:           tag,
		Sync:          true,
		OnStatus:      status.Set,
	})
	if err != nil {
		return nil, "", nil, err
	}
	status.Clear()
	printMuxPairs(os.Stdout, plan)
	if len(plan.Jobs) == 0 {
		plan.Close()
		return nil, "", nil, errors.New("nenhum episódio com todas as fontes; nada a mesclar")
	}
	return plan, password, status, nil
}

// analyze reads the tracks of every pair and prints what goes in the files.
func (f *cliMuxFlags) analyze(ctx context.Context, plan *mux.Plan, status *statusLine) error {
	err := plan.Analyze(ctx)
	status.Clear()
	if err != nil {
		return err
	}
	for kind, patterns := range [][]string{f.audioTracks, f.subsTracks} {
		if len(patterns) > 0 {
			if err := plan.SelectTracks(transfer.MuxTrackKind(kind), patterns); err != nil {
				return err
			}
		}
	}
	if f.dryRun {
		printMuxChoices(os.Stdout, plan)
	}
	printMuxTracks(os.Stdout, plan)
	failed := 0
	for _, j := range plan.Jobs {
		if j.Err != nil {
			failed++
		}
	}
	if failed == len(plan.Jobs) || (failed > 0 && f.dryRun) {
		return fmt.Errorf("%d de %d episódio(s) não podem ser mesclados", failed, len(plan.Jobs))
	}
	if f.differentCuts {
		return nil
	}
	var keep []*mux.Job
	var cut []int
	for i, j := range plan.Jobs {
		if j.Err == nil && j.DifferentCut() != "" {
			cut = append(cut, i+1)
		} else {
			keep = append(keep, j)
		}
	}
	if len(cut) == 0 {
		return nil
	}
	fmt.Printf("De fora, cortes diferentes (%s): --different-cuts os mescla com o atraso do começo\n", formatRanges(cut))
	if len(keep) == 0 {
		return errors.New("nenhum episódio para mesclar: todos têm cortes diferentes")
	}
	if !f.dryRun {
		plan.Jobs = keep
	}
	return nil
}

func printMuxPairs(w io.Writer, plan *mux.Plan) {
	for _, warn := range plan.Warnings {
		fmt.Fprintf(w, "Aviso: %s\n", warn)
	}
	pairs := plan.Pairs()
	if len(pairs) > 0 {
		fmt.Fprintf(w, "%d episódio(s) para mesclar:\n", len(pairs))
	}
	for i, p := range pairs {
		fmt.Fprintf(w, "%3d. %s\n", i+1, strings.TrimSpace(path.Dir(p.Rel)+"/ "+p.Episode))
		fmt.Fprintf(w, "     vídeo:   %s\n", p.Video)
		for _, a := range p.Audio {
			fmt.Fprintf(w, "     áudio:   %s\n", a)
		}
		for _, s := range p.Subs {
			fmt.Fprintf(w, "     legenda: %s\n", s)
		}
	}
	if len(plan.Unpaired) > 0 {
		fmt.Fprintf(w, "Sem par, ficam de fora (%d):\n", len(plan.Unpaired))
		for _, u := range plan.Unpaired {
			fmt.Fprintf(w, "  - %s: %s\n", u.Name, u.Reason)
		}
	}
}

// printMuxChoices numbers every track the sources offer, for --audio-track
// and --subs-track.
func printMuxChoices(w io.Writer, plan *mux.Plan) {
	for _, k := range []struct {
		kind       transfer.MuxTrackKind
		name, flag string
	}{{transfer.MuxAudio, "Áudio", "--audio-track"}, {transfer.MuxSubtitle, "Legendas", "--subs-track"}} {
		groups := plan.TrackGroups(k.kind)
		if len(groups) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s (* entra, > é o padrão; %s escolhe):\n", k.name, k.flag)
		label := ""
		for i, g := range groups {
			if g.Label != label {
				label = g.Label
				fmt.Fprintf(w, "  %s\n", label)
			}
			mark := " "
			switch {
			case g.On && g.Default:
				mark = ">"
			case g.On:
				mark = "*"
			}
			fmt.Fprintf(w, "  %s %2d. %s", mark, i+1, g)
			if g.Episodes < len(plan.Jobs) {
				fmt.Fprintf(w, " (em %d de %d)", g.Episodes, len(plan.Jobs))
			}
			fmt.Fprintln(w)
		}
	}
}

// printMuxTracks lists the output tracks, once for all the episodes that
// have the same ones, then what to look out for.
func printMuxTracks(w io.Writer, plan *mux.Plan) {
	var order []string
	groups := make(map[string][]int)
	for i, j := range plan.Jobs {
		if j.Err != nil {
			continue
		}
		t := j.Tracks()
		if _, ok := groups[t]; !ok {
			order = append(order, t)
		}
		groups[t] = append(groups[t], i+1)
	}
	if len(order) > 0 {
		fmt.Fprintln(w, "Faixas:")
	}
	for _, t := range order {
		fmt.Fprintf(w, "  %s: %s\n", formatRanges(groups[t]), t)
	}
	order, groups = nil, make(map[string][]int)
	for i, j := range plan.Jobs {
		if s := j.Sync(); j.Err == nil && s != "" {
			if _, ok := groups[s]; !ok {
				order = append(order, s)
			}
			groups[s] = append(groups[s], i+1)
		}
	}
	if len(order) > 0 {
		fmt.Fprintln(w, "Sincronia (medida pelo áudio):")
	}
	for _, s := range order {
		fmt.Fprintf(w, "  %s: %s\n", formatRanges(groups[s]), s)
	}
	if len(order) > 0 {
		fmt.Fprintln(w, "Nomes ([CRC32] vira o checksum do arquivo pronto):")
	}
	folder := ""
	for i, j := range plan.Jobs {
		if j.Err != nil {
			continue
		}
		if dir := path.Dir(j.Rel); dir != folder {
			folder = dir
			fmt.Fprintf(w, "  %s/\n", dir)
		}
		fmt.Fprintf(w, "%3d. %s\n", i+1, path.Base(j.Rel))
	}
	for i, j := range plan.Jobs {
		if j.Err != nil {
			fmt.Fprintf(w, "Erro (%d): %v\n", i+1, j.Err)
			continue
		}
		for _, n := range j.Notes() {
			fmt.Fprintf(w, "Aviso (%d): %s\n", i+1, n)
		}
	}
}

// formatRanges writes ascending numbers compactly: "1–3, 5".
func formatRanges(nums []int) string {
	var parts []string
	for i := 0; i < len(nums); {
		k := i
		for k+1 < len(nums) && nums[k+1] == nums[k]+1 {
			k++
		}
		if k == i {
			parts = append(parts, strconv.Itoa(nums[i]))
		} else {
			parts = append(parts, fmt.Sprintf("%d–%d", nums[i], nums[k]))
		}
		i = k + 1
	}
	return strings.Join(parts, ", ")
}

func newMuxDownloadCmd() *cobra.Command {
	var (
		flags  cliMuxFlags
		outDir string
		force  bool
	)
	cmd := &cobra.Command{
		Use:     "download",
		Aliases: []string{"dl"},
		Short:   "Mescla e salva localmente em <pasta>/<Anime>/...",
		Example: fmt.Sprintf(muxExamples, "download", " -o ~/Videos"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if strings.TrimSpace(outDir) == "" {
				outDir = settings.DownloadDir
			}
			plan, _, status, err := flags.prepare(ctx, cmd, settings, false)
			if err != nil {
				return err
			}
			defer plan.Close()
			if err := flags.analyze(ctx, plan, status); err != nil {
				return err
			}
			opts := mux.DownloadOptions{DestDir: outDir, Force: force}
			if err := warnOfSpace(plan.CheckDownload(transfer.RoomAt(outDir), opts)); err != nil || flags.dryRun {
				return err
			}

			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker("Mux", renderer.Update)
			opts.Tracker = tracker
			res, err := plan.Download(ctx, opts)
			renderer.Finish(tracker.Snapshot())
			for _, s := range res.Skipped {
				fmt.Printf("Já existe, pulado (--force refaz): %s\n", s)
			}
			for _, fail := range res.Failed {
				if !fail.Known { // else printed with the tracks
					fmt.Fprintf(os.Stderr, "Falhou: %s: %v\n", fail.Name, fail.Err)
				}
			}
			if len(res.Files) > 0 {
				fmt.Printf("Mesclado(s) %d episódio(s) (%s) em %s\n", len(res.Files), transfer.FormatBytes(res.Bytes), outDir)
			}
			if err != nil {
				return err
			}
			if len(res.Failed) > 0 {
				return fmt.Errorf("%d de %d episódio(s) não foram mesclados", len(res.Failed), len(plan.Jobs))
			}
			gotReleases(os.Stdout, slices.Concat(flags.video, flags.audio, flags.subs))
			return nil
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "Pasta de destino (padrão: pasta de downloads)")
	cmd.Flags().BoolVar(&force, "force", false, "Refazer arquivos já mesclados (as fontes nunca são sobrescritas)")
	return cmd
}

// warnOfSpace prints the warning of a plan's check of the disk, if it has one.
func warnOfSpace(warning string, err error) error {
	if warning != "" {
		fmt.Fprintf(os.Stderr, "Aviso: %s\n", warning)
	}
	return err
}

func newMuxStreamCmd() *cobra.Command {
	var (
		flags          cliMuxFlags
		remoteDir      string
		containerName  string
		flat           bool
		ifExists       ifExistsFlags
		tempRemote     string
		driveChunkSize string
		rcloneFlags    []string
	)
	cmd := &cobra.Command{
		Use:     "stream",
		Aliases: []string{"str"},
		Short:   "Mescla e envia criptografado (.tar.enc) ao Google Drive via rclone",
		Long: "Mescla todos os episódios e os envia num único contêiner .tar.enc. O envio precisa\n" +
			"declarar o tamanho exato no início, então a mesclagem termina antes dele: reserve\n" +
			"espaço temporário para o lote inteiro, ou use --temp-remote para guardar cada\n" +
			"episódio pronto no remoto e manter só um por vez no disco.\n" +
			"Se algum episódio falhar, nada é enviado.",
		Example: fmt.Sprintf(muxExamples, "stream", " -r gdrive:Animes"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("temp-remote") {
				tempRemote = settings.TempRemote
			}
			opts := transfer.StreamOptions{
				RemoteDir:      strings.TrimSpace(nonEmpty(remoteDir, settings.DefaultRemote)),
				RemoteChosen:   strings.TrimSpace(remoteDir) != "",
				ContainerName:  containerName,
				Flat:           flat,
				Threads:        settings.Threads,
				ChunkSizeMB:    settings.ChunkSizeMB,
				RAMBufferMB:    settings.RAMBufferMB,
				DriveChunkSize: nonEmpty(driveChunkSize, settings.DriveChunkSize),
				RcloneBin:      settings.RcloneBin,
				RcloneFlags:    slices.Concat(settings.RcloneFlags, rcloneFlags),
			}
			if opts.RemoteDir == "" && !flags.dryRun {
				return errors.New("nenhum caminho remoto informado (use --remote ou configure `anicli config set default_remote gdrive:pasta`)")
			}
			plan, pass, status, err := flags.prepare(ctx, cmd, settings, !flags.dryRun)
			if err != nil {
				return err
			}
			defer plan.Close()
			opts.Password = pass
			if !flags.dryRun {
				if err := opts.Check(); err != nil {
					return err
				}
			}
			// Checked before reading the sources, unless the name depends on them.
			skip := func() (bool, error) {
				if policy != archive.IfExistsSkip || flags.dryRun {
					return false, nil
				}
				found, err := plan.FindUploaded(ctx, opts)
				if err != nil || found == nil {
					return false, err
				}
				printUpload(transfer.StreamResult{RemoteTarget: found.RemotePath, Skipped: true})
				return true, nil
			}
			pending := plan.ContainerPending()
			if !pending {
				if done, err := skip(); done || err != nil {
					return err
				}
			}
			if err := flags.analyze(ctx, plan, status); err != nil {
				return err
			}
			if pending {
				if done, err := skip(); done || err != nil {
					return err
				}
			}
			send := mux.StreamOptions{StreamOptions: opts, IfExists: policy, TempRemote: tempRemote}
			if flags.dryRun { // else Stream checks that first
				var remotes *archive.UploadRoom
				if opts.RemoteDir != "" {
					remotes = plan.AskRoom(ctx, nil, send, func(ctx context.Context, remote string) (archive.Space, error) {
						return archive.RemoteSpace(ctx, remote, opts.RcloneBin, opts.RcloneFlags)
					})
				}
				return warnOfSpace(plan.CheckSpace(transfer.RoomAt(plan.TempDir()), tempRemote, nil, remotes))
			}

			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker(nonEmpty(containerName, "Mux"), renderer.Update)
			send.Tracker = tracker
			res, err := plan.Stream(ctx, send)
			renderer.Finish(tracker.Snapshot())
			if err != nil {
				return err
			}
			printUpload(res)
			gotReleases(os.Stdout, slices.Concat(flags.video, flags.audio, flags.subs))
			return nil
		},
	}
	flags.register(cmd)
	fl := cmd.Flags()
	fl.StringVarP(&remoteDir, "remote", "r", "", "Destino rclone (ex.: gdrive:Animes)")
	fl.StringVarP(&containerName, "container", "n", "", "Nome do contêiner (padrão: pasta do anime)")
	fl.BoolVar(&flat, "flat", false, "Enviar sem criar subpasta Anitsu (0-9 / Letra X)")
	ifExists.register(cmd)
	fl.StringVar(&tempRemote, "temp-remote", "", "Remoto rclone para os episódios prontos até o envio (ex.: gdrive:.anicli-tmp)")
	fl.StringVar(&driveChunkSize, "drive-chunk-size", "", "Tamanho de chunk Google Drive do rclone")
	fl.StringArrayVar(&rcloneFlags, "rclone-flag", nil, "Flag extra repassada ao rclone (repetível)")
	return cmd
}

func newMuxPresetsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "presets",
		Aliases: []string{"preset", "predefinicoes"},
		Short:   "Lista, salva e remove predefinições de faixas",
		Long: "Uma predefinição guarda quais faixas tirar de cada fonte, não as fontes. Use com\n" +
			"--preset, ou na janela M da TUI, que lembra a última usada.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, err := config.Load()
			if err != nil {
				return err
			}
			for _, p := range settings.AllMuxPresets() {
				mark := " "
				if strings.EqualFold(p.Name, settings.MuxPreset) {
					mark = "*"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n    %s\n", mark, p.Name, mux.DescribePreset(p))
			}
			return nil
		},
	}
	cmd.AddCommand(newMuxPresetsSaveCmd(), newMuxPresetsRemoveCmd())
	return cmd
}

func newMuxPresetsSaveCmd() *cobra.Command {
	var (
		flags cliMuxFlags
		same  bool
	)
	cmd := &cobra.Command{
		Use:   "save <nome>",
		Short: "Salva uma predefinição (as opções não informadas ficam como estavam)",
		Example: `  # áudio jpn do vídeo + eng da outra fonte, legendas só da outra fonte
  anicli mux presets save dual-eng --same-source --audio-lang eng --keep-audio=jpn --audio-default jpn --subs-default eng
  # mudar só o áudio padrão da que vem com o programa
  anicli mux presets save dual --audio-default por`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if name == "" {
				return errors.New("informe o nome da predefinição")
			}
			settings, err := config.Load()
			if err != nil {
				return err
			}
			p, ok := settings.FindMuxPreset(name)
			if !ok {
				p.Name = name
			}
			if cmd.Flags().Changed("same-source") {
				p.SameSource = same
			}
			flags.applyTo(cmd, "audio", &p.Audio)
			flags.applyTo(cmd, "subs", &p.Subs)
			settings.SetMuxPreset(p)
			if err := config.Save(settings); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Predefinição %q salva. %s\n", p.Name, mux.DescribePreset(p))
			return nil
		},
	}
	flags.registerTracks(cmd)
	cmd.Flags().BoolVar(&same, "same-source", false, "Uma fonte só para áudio e legendas")
	return cmd
}

func newMuxPresetsRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm <nome>",
		Aliases: []string{"remove", "delete"},
		Short:   "Remove uma predefinição salva (a que vem com o programa volta ao original)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if !settings.DeleteMuxPreset(args[0]) {
				return fmt.Errorf("não há predefinição salva com o nome %q", args[0])
			}
			if _, ok := settings.FindMuxPreset(args[0]); ok {
				fmt.Fprintf(cmd.OutOrStdout(), "Predefinição %q de volta ao original.\n", args[0])
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "Predefinição %q removida.\n", args[0])
				if strings.EqualFold(settings.MuxPreset, strings.TrimSpace(args[0])) {
					settings.MuxPreset = ""
				}
			}
			return config.Save(settings)
		},
	}
}
