package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/transfer"
)

func newBackupCmd() *cobra.Command {
	var (
		status        string
		asJSON        bool
		missingOnly   bool
		refresh       bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:     "backup",
		Aliases: []string{"situacao"},
		Short:   "Mostra o que há no backup, o que está incompleto e o que falta da sua lista do MAL",
		Long: "Lê o índice de cada .tar.enc do backup (sem baixar os arquivos) e diz de que anime e\n" +
			"temporada ele é, qualquer que seja o nome do contêiner. Compara com a sua lista do\n" +
			"MyAnimeList e mostra:\n\n" +
			"  - o que você completou e não está no backup (--status troca de \"completo\");\n" +
			"  - o que está lá pela metade: temporadas e episódios que faltam;\n" +
			"  - o que está guardado duas vezes, e quanto espaço isso ocupa;\n" +
			"  - o que não tem segunda cópia (veja `anicli backup copy`), e o que está com defeito.\n\n" +
			"O índice lido fica guardado: da segunda vez, só os contêineres novos ou alterados são\n" +
			"lidos. Nada é alterado no remoto. As temporadas são reconhecidas com a API pública do\n" +
			"AniList, para onde só vai o número do anime.",
		Example: `  anicli backup
  anicli backup --missing --status watching
  anicli backup --status all --json
  anicli backup copy
  anicli backup check`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if len(settings.Remotes()) == 0 {
				return errors.New("nenhum remoto configurado: `anicli config set default_remote gdrive:Animes`")
			}
			st, err := mal.ParseStatus(status)
			if err != nil {
				return err
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{AskInteractive: askPassword, FromStdin: passwordStdin, PromptLabel: "Senha dos contêineres .tar.enc"})
			if err != nil {
				return err
			}
			rep, listErr, err := readBackup(ctx, cmd.ErrOrStderr(), settings, pass, refresh, asJSON, st)
			if err != nil {
				return err
			}
			if listErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "Aviso: sem a lista do MyAnimeList, vale só o que há no backup: %v\n", listErr)
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(backupJSON(rep, settings.Remotes(), rep.Second(settings.SecondCopy)))
			}
			printBackup(cmd.OutOrStdout(), rep, settings.Remotes(), st, missingOnly)
			printSecond(cmd.OutOrStdout(), rep.Second(settings.SecondCopy))
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "completed", "Status do MAL a comparar: completed, watching, ptw, on_hold, dropped ou all")
	cmd.Flags().BoolVarP(&missingOnly, "missing", "m", false, "Mostrar só o que falta e o que está incompleto")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Ler de novo todos os contêineres")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Saída em JSON")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	cmd.AddCommand(newBackupCopyCmd(), newBackupCheckCmd())
	return cmd
}

// readBackup reads the backup and compares it with what the user's list has as
// status, as far as there is a list: listErr is why there is none.
func readBackup(ctx context.Context, warn io.Writer, settings config.Settings, pass string, refresh, quiet bool, status string) (rep *backup.Report, listErr, err error) {
	var matched []mal.MatchedAnime
	var entries []catalog.Entry
	ready := make(chan error, 1)
	go func() {
		var err error
		matched, err = loadMatchedMAL(ctx, "all", "", false, false, true)
		entries = matchingEntries(ctx, false)
		ready <- err
	}()
	progress, told := newLineProgress(os.Stderr, quiet), false
	cs, warning, err := backup.Scan(ctx, backup.Options{
		Remote: settings.DefaultRemote, Password: pass, RcloneBin: settings.RcloneBin, RcloneFlags: settings.RcloneFlags, Refresh: refresh,
		OnRead: func(done, total int, sofar []backup.Container) {
			if slow := backup.Slow(sofar); slow != "" && !told {
				progress("")
				fmt.Fprintln(warn, slow)
				told = true
			}
			if total > 0 {
				progress(fmt.Sprintf("Lendo os contêineres: %d de %d", done, total))
			}
		},
	})
	progress("")
	if err != nil {
		return nil, nil, err
	}
	if warning != "" {
		fmt.Fprintf(warn, "Aviso: %s\n", warning)
	}
	listErr = <-ready
	rep = backup.Identify(ctx, cs, entries, false).Report(matched, func(s string) bool { return status == mal.StatusAll || s == status })
	if rep.Warning != "" {
		fmt.Fprintf(warn, "Aviso: %s\n", rep.Warning)
	}
	return rep, listErr, nil
}

// newLineProgress shows a line that is written over, when out is a terminal.
// An empty text clears it.
func newLineProgress(out *os.File, quiet bool) func(text string) {
	if quiet || !term.IsTerminal(int(out.Fd())) {
		return func(string) {}
	}
	width := terminalWidth(out)
	return func(text string) { fmt.Fprintf(out, "\r\x1b[K%s", truncRunes(text, width-1)) }
}

func printBackup(w io.Writer, r *backup.Report, remotes []string, status string, missingOnly bool) {
	total := len(r.Partial) + len(r.Whole)
	fmt.Fprintf(w, "%d anime(s) no backup, %s em %s\n", total, transfer.FormatBytes(r.Size), strings.Join(remotes, " e "))

	if len(r.Missing) > 0 {
		what := "da sua lista do MAL"
		if status != mal.StatusAll {
			what += " (" + mal.StatusLabelPT(status) + ")"
		}
		fmt.Fprintf(w, "\nFora do backup: %d anime(s) %s\n", len(r.Missing), what)
		if c := r.Caveat(); c != "" {
			fmt.Fprintf(w, "  Atenção: %s\n", c)
		}
		for _, a := range r.Missing {
			fmt.Fprintf(w, "  %s\n", a.Name)
			if s := a.Summary(); s != "" {
				fmt.Fprintf(w, "    %s\n", s)
			}
		}
	}
	if len(r.Partial) > 0 {
		fmt.Fprintf(w, "\nIncompletos: %d\n", len(r.Partial))
		for _, a := range r.Partial {
			fmt.Fprintf(w, "  %s\n    %s\n", a.Name, a.Summary())
			for _, l := range a.Gaps() {
				fmt.Fprintf(w, "    %s\n", l)
			}
		}
	}
	if len(r.Whole) > 0 && !missingOnly {
		fmt.Fprintf(w, "\nNo backup: %d\n", len(r.Whole))
		for _, a := range r.Whole {
			fmt.Fprintf(w, "  %s\n    %s\n", a.Name, a.Summary())
		}
	}
	if len(r.Copies) > 0 && !missingOnly {
		fmt.Fprintf(w, "\nGuardado mais de uma vez: %s a mais\n", transfer.FormatBytes(r.Spare()))
		for _, c := range r.Copies {
			fmt.Fprintf(w, "  %s\n", c.Summary())
			for _, b := range c.Containers {
				fmt.Fprintf(w, "    %s\n", b.Target)
			}
		}
	}
	if len(r.Versions) > 0 && !missingOnly {
		fmt.Fprintf(w, "\nEm versões diferentes: %d\n", len(r.Versions))
		for _, v := range r.Versions {
			fmt.Fprintf(w, "  %s\n", v.Group.Name())
			for _, rel := range v.Releases {
				fmt.Fprintf(w, "    %s\n", rel.Summary())
				for _, b := range rel.Containers {
					fmt.Fprintf(w, "      %s\n", b.Target)
				}
			}
		}
	}
	if len(r.Unread) > 0 {
		fmt.Fprintf(w, "\nNão lidos: %d\n", len(r.Unread))
		for _, c := range r.Unread {
			fmt.Fprintf(w, "  %s: %s\n", c.Target, c.Err)
		}
	}
}

type backupItemJSON struct {
	MALID  int64  `json:"mal_id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Have   int    `json:"have"`
	Want   int    `json:"want,omitempty"`
}

type backupAnimeJSON struct {
	Name       string           `json:"name"`
	Folder     string           `json:"folder,omitempty"`
	Score      int              `json:"score,omitempty"`
	Size       int64            `json:"size,omitempty"`
	Containers []string         `json:"containers,omitempty"`
	Lacks      []backupItemJSON `json:"lacks,omitempty"`
	Seasons    []*backup.Group  `json:"seasons,omitempty"`
}

func backupJSON(r *backup.Report, remotes []string, second *backup.Second) any {
	conv := func(as []backup.Anime) []backupAnimeJSON {
		out := make([]backupAnimeJSON, 0, len(as))
		for _, a := range as {
			j := backupAnimeJSON{Name: a.Name, Folder: a.Folder, Score: a.Score, Size: a.Size, Seasons: a.Groups}
			for _, c := range a.Containers {
				j.Containers = append(j.Containers, c.Target)
			}
			for _, it := range a.Lacks() {
				j.Lacks = append(j.Lacks, backupItemJSON{it.Node.ID, it.Name(), it.ListStatus.Status, it.Have, it.Want})
			}
			out = append(out, j)
		}
		return out
	}
	type copyJSON struct {
		Containers []string `json:"containers"`
		Size       int64    `json:"size"`
		Whole      bool     `json:"whole"`
	}
	type releaseJSON struct {
		Release    string   `json:"release,omitempty"`
		Episodes   int      `json:"episodes"`
		Size       int64    `json:"size"`
		Containers []string `json:"containers"`
	}
	type versionsJSON struct {
		Anime    string        `json:"anime"`
		Title    string        `json:"title"`
		MALID    int64         `json:"mal_id,omitempty"`
		Releases []releaseJSON `json:"releases"`
	}
	type unreadJSON struct {
		Container string `json:"container"`
		Error     string `json:"error"`
	}
	copies, versions, unread := []copyJSON{}, []versionsJSON{}, []unreadJSON{}
	for _, c := range r.Copies {
		j := copyJSON{Size: c.Size, Whole: c.Whole}
		for _, b := range c.Containers {
			j.Containers = append(j.Containers, b.Target)
		}
		copies = append(copies, j)
	}
	for _, v := range r.Versions {
		j := versionsJSON{Anime: path.Base(v.Group.Anime), Title: v.Group.Name(), MALID: v.Group.MALID}
		for _, rel := range v.Releases {
			k := releaseJSON{Release: rel.Release, Episodes: len(rel.Episodes), Size: rel.Size}
			for _, b := range rel.Containers {
				k.Containers = append(k.Containers, b.Target)
			}
			j.Releases = append(j.Releases, k)
		}
		versions = append(versions, j)
	}
	for _, c := range r.Unread {
		unread = append(unread, unreadJSON{c.Target, c.Err})
	}
	return struct {
		Remotes  []string          `json:"remotes"`
		Size     int64             `json:"size"`
		Missing  []backupAnimeJSON `json:"missing"`
		Partial  []backupAnimeJSON `json:"partial"`
		Whole    []backupAnimeJSON `json:"whole"`
		Copies   []copyJSON        `json:"copies"`
		Versions []versionsJSON    `json:"versions"`
		Unread   []unreadJSON      `json:"unread"`
		Second   any               `json:"second_copy,omitempty"`
		Damaged  []damagedJSON     `json:"damaged"`
	}{remotes, r.Size, conv(r.Missing), conv(r.Partial), conv(r.Whole), copies, versions, unread, secondJSON(second), damagedOf(second)}
}
