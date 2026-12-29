package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// ifExistsFlags is what an upload command does about a container that is
// already on the remote.
type ifExistsFlags struct {
	value string
	skip  bool
	merge bool // of a merge, which can also upgrade
}

func (f *ifExistsFlags) register(cmd *cobra.Command) {
	about := i18n.T("If the container is on the remote already: add (send only what is missing), replace (replace everything) or skip")
	if f.merge {
		about = i18n.T("If the container is on the remote already: upgrade (add what is missing, in place of the old versions of the same episodes), add (leave those too), replace (replace everything) or skip")
	}
	usual, _ := archive.ParseIfExists("", f.merge)
	cmd.Flags().StringVar(&f.value, "if-exists", string(usual), about)
	cmd.Flags().BoolVar(&f.skip, "skip-existing", false, i18n.T("The same as --if-exists skip"))
}

func (f *ifExistsFlags) resolve(cmd *cobra.Command) (archive.IfExists, error) {
	v, err := archive.ParseIfExists(f.value, f.merge)
	if err != nil {
		return "", fmt.Errorf("--if-exists: %w", err)
	}
	if f.skip {
		if cmd.Flags().Changed("if-exists") && v != archive.IfExistsSkip {
			return "", i18n.Error("use --if-exists or --skip-existing, not both")
		}
		v = archive.IfExistsSkip
	}
	return v, nil
}

// printUpload says how an upload ended.
func printUpload(res transfer.StreamResult) {
	switch {
	case res.Skipped && res.AddedTo != "":
		i18n.Printf("Nothing to send: %s already has the %d file(s)\n", res.RemoteTarget, res.FilesPresent)
		if res.CoversLeft > 0 {
			i18n.Printf("%d new cover(s) go once there is something else to send\n", res.CoversLeft)
		}
		printTakenOut(res)
		return
	case res.Skipped:
		i18n.Printf("Skipped (exists already): %s\n", res.RemoteTarget)
		return
	}
	speed := 0.0
	if s := res.Duration.Seconds(); s > 0 {
		speed = float64(res.CipherBytes) / s
	}
	sent := i18n.F("%s in %s • average %s", transfer.FormatBytes(res.CipherBytes), transfer.FormatElapsed(res.Duration), transfer.FormatSpeed(speed))
	if res.SameMD5 {
		sent += i18n.T(" • MD5 checked")
	}
	if res.AddedTo == "" {
		i18n.Printf("Done: %s (%s)\n", res.RemoteTarget, sent)
		return
	}
	i18n.Printf("%d file(s) added to %s, in %s (%s)\n", res.FilesCount, res.AddedTo, res.ContainerName, sent)
	if res.FilesPresent > 0 {
		i18n.Printf("%d file(s) already there\n", res.FilesPresent)
	}
	printTakenOut(res)
}

// printTakenOut says what an upgrade took out of a container, and what can be
// done about it.
func printTakenOut(res transfer.StreamResult) {
	if res.TakenOut == 0 {
		return
	}
	i18n.Printf("%d older version(s) taken out of the container. To have them back: anicli remote edit %q --undo\n", res.TakenOut, res.AddedTo)
	i18n.Printf("Joining it frees %s: anicli remote join %q\n", transfer.FormatBytes(res.Unused), res.AddedTo)
}
