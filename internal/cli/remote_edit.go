package cli

import (
	"bufio"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

func newRemoteEditCmd() *cobra.Command {
	var (
		remoteDir     string
		deletes       []string
		moves         []string
		undo          bool
		fixNames      bool
		tag           string
		dryRun        bool
		yes           bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:   i18n.T("edit <file.tar.enc>"),
		Short: i18n.T("Move, rename and delete files and folders inside a container"),
		Long: i18n.T(`Moves, renames and deletes what is inside a container, without downloading or sending its
files again: what changes is written down in a small file beside it. --undo takes back the
last change, and again the one before it.

What is deleted isn't shown or restored any more, but its space is only freed by joining
the container (anicli remote join), which also ends the undoing.

--fix-names gives what earlier versions merged into the container the names that merges get
today: without the dots of the release, and with the audio that each file has. It reads how
each of them begins, shows the new names and asks. Merged files are known by your tag.

Paths are those that "anicli remote peek" shows. A folder stands for all that is in it, and
* and ? for anything in the names of files. In --move, a destination that ends in "/" is the
folder to put it in; otherwise it is its new path. Deletions come first, then the moves, in
their order.`),
		Example: "  anicli remote edit Frieren.tar.enc --move \"Frieren/S1 => Frieren/Season 1\"\n" +
			"  anicli remote edit Frieren.tar.enc --move \"*NCOP* => Frieren/Extras/\" --delete \"Frieren/Samples\"\n" +
			"  anicli remote edit Frieren.tar.enc --undo\n" +
			"  anicli remote edit Frieren.tar.enc --fix-names",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			archive.SetBackupRemotes(settings.Remotes())
			e := archive.Edit{Delete: deletes, Undo: undo}
			for _, m := range moves {
				from, to, ok := strings.Cut(m, "=>")
				if from, to = strings.TrimSpace(from), strings.TrimSpace(to); !ok || from == "" || to == "" {
					return i18n.Errorf("%q isn't \"from => to\"", m)
				}
				e.Move = append(e.Move, archive.MoveTo{From: from, To: to})
			}
			switch some := len(e.Delete)+len(e.Move) > 0; {
			case undo && (some || fixNames):
				return i18n.Error("--undo goes alone")
			case fixNames && some:
				return i18n.Error("--fix-names goes alone")
			case cmd.Flags().Changed("tag") && !fixNames:
				return i18n.Error("--tag goes with --fix-names")
			case !some && !undo && !fixNames:
				return i18n.Error("say what to do: --move, --delete, --fix-names or --undo")
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password of the .tar.enc container"),
			})
			if err != nil {
				return err
			}
			target := archive.ResolveRemoteArchiveTarget(ctx, nonEmpty(remoteDir, settings.DefaultRemote), args[0], settings.RcloneBin, settings.RcloneFlags)
			i18n.Fprintf(cmd.ErrOrStderr(), "Reading the index of %s (AES-CBC random access)…\n", target)
			idx, err := archive.Peek(ctx, target, archive.PeekOptions{Password: pass, RcloneBin: settings.RcloneBin, RcloneFlags: settings.RcloneFlags})
			if err != nil {
				return err
			}
			if fixNames {
				if !cmd.Flags().Changed("tag") {
					tag = settings.MuxTag
				}
				return fixTheNames(cmd, settings, idx, tag, pass, dryRun, yes)
			}
			plan, err := idx.Plan(e)
			if err != nil {
				return err
			}
			tellEdit(out, plan)
			if says, _ := backup.Inside(idx, plan.Gone); says != "" {
				fmt.Fprintln(out, says)
			}
			if dryRun {
				i18n.Fprintf(out, "Nothing was changed (--dry-run).\n")
				return nil
			}
			if n := len(plan.Gone); n > 0 && !yes && !agrees(cmd.InOrStdin(), out, i18n.F("Delete %d file(s) in %s? [y/N] ", n, idx.Name)) {
				i18n.Fprintf(out, "Nothing was changed.\n")
				return nil
			}
			done, err := archive.EditContainer(ctx, idx, e, archive.EditOptions{DeleteOptions: queue.DeleteOptions(settings, false), Password: pass})
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "✓ %s\n", done.Says(idx.Name))
			if n := done.Index.Unused(); n > 0 {
				i18n.Fprintf(out, "Joining it frees %s: anicli remote join %q\n", transfer.FormatBytes(n), args[0])
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVarP(&deletes, "delete", "d", nil, i18n.T("Delete a file or folder in there (repeatable)"))
	cmd.Flags().StringArrayVarP(&moves, "move", "m", nil, i18n.T("Move or rename a file or folder in there: \"from => to\" (repeatable)"))
	cmd.Flags().BoolVarP(&undo, "undo", "u", false, i18n.T("Take back the last change"))
	cmd.Flags().BoolVar(&fixNames, "fix-names", false, i18n.T("Give what was merged by earlier versions the names that merges get today"))
	cmd.Flags().StringVar(&tag, "tag", "", i18n.T("With --fix-names, the tag that the merged files have (default: mux_tag)"))
	cmd.Flags().BoolVarP(&dryRun, "dry-run", "n", false, i18n.T("Only show what it would do"))
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, i18n.T("Don't ask before deleting or giving new names"))
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("Base rclone remote directory (default: default_remote)"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	return cmd
}

// fixTheNames gives what was merged into the container of idx the names of today.
func fixTheNames(cmd *cobra.Command, settings config.Settings, idx *archive.ArchiveIndex, tag, pass string, dryRun, yes bool) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	i18n.Fprintf(cmd.ErrOrStderr(), "Reading what audio the merged files have…\n")
	names, err := mux.FindRightNames(ctx, idx, tag, archive.RemoteInspectOptions{
		Password: pass, FFprobeBin: settings.FFmpegBin, RcloneBin: settings.RcloneBin, RcloneFlags: settings.RcloneFlags,
	})
	if err != nil {
		return err
	}
	in := "\x00"
	for _, it := range names.List {
		if dir := path.Dir(it.Path); dir != in {
			in = dir
			fmt.Fprintf(out, "%s/\n", dir)
		}
		slash := ""
		if it.Folder {
			slash = "/"
		}
		fmt.Fprintf(out, "    %s%s\n  → %s%s\n", path.Base(it.Path), slash, it.To, slash)
	}
	for _, p := range names.Taken {
		i18n.Fprintf(out, "%s stays, as something else there has its new name.\n", p)
	}
	switch {
	case len(names.List) == 0 && len(names.Taken) == 0:
		i18n.Fprintf(out, "The names of the merged files are right already.\n")
		return nil
	case len(names.List) == 0:
		i18n.Fprintf(out, "Nothing was changed.\n")
		return nil
	case dryRun:
		i18n.Fprintf(out, "Nothing was changed (--dry-run).\n")
		return nil
	}
	if !yes && !agrees(cmd.InOrStdin(), out, i18n.F("Give %d file(s) and folder(s) in %s new names? [y/N] ", len(names.List), idx.Name)) {
		i18n.Fprintf(out, "Nothing was changed.\n")
		return nil
	}
	if _, err := archive.EditContainer(ctx, idx, names.Edit(), archive.EditOptions{DeleteOptions: queue.DeleteOptions(settings, false), Password: pass}); err != nil {
		return err
	}
	i18n.Fprintf(out, "✓ the names in %s are right now (--undo takes it back)\n", idx.Name)
	return nil
}

// tellEdit lists what an edit does.
func tellEdit(out io.Writer, e *archive.Edited) {
	inside := func(m archive.Moved) string {
		if !m.Dir {
			return ""
		}
		return i18n.F("/  (%d file(s))", m.Files)
	}
	for _, m := range e.Deleted {
		i18n.Fprintf(out, "Delete  %s\n", m.From+inside(m))
	}
	for _, m := range e.Moved {
		i18n.Fprintf(out, "Move    %s  →  %s\n", m.From, m.To+inside(m))
	}
	const most = 10
	for i, b := range e.Back {
		if i == most {
			i18n.Fprintf(out, "        and %d more\n", len(e.Back)-most)
			break
		}
		i18n.Fprintf(out, "Back    %s\n", b.Path)
	}
}

// agrees asks a question, to which anything but a yes is a no.
func agrees(in io.Reader, out io.Writer, question string) bool {
	fmt.Fprint(out, question)
	answer := bufio.NewScanner(in)
	if !answer.Scan() {
		fmt.Fprintln(out)
		return false
	}
	return i18n.Yes(answer.Text())
}
