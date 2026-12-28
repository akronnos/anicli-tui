package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"anicli-tui/internal/auth"
	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive"
	"anicli-tui/internal/i18n"
)

func newRemotesCreateCmd() *cobra.Command {
	var (
		client    string
		shared    bool
		noBrowser bool
	)
	cmd := &cobra.Command{
		Use:     i18n.T("create [name[:folder]]"),
		Aliases: []string{"new"},
		Short:   i18n.T("Sign in to a Google Drive, make its remote in rclone and add it to the backup"),
		Long: i18n.T("Makes a remote of Google Drive without `rclone config`: it opens the sign-in of Google,\n" +
			"and what you allow there becomes a remote of rclone that is part of the backup.\n" +
			"\n" +
			"Google wants to know who asks. --client-secret takes the client_secret.json that you\n" +
			"downloaded from it (or the folder that has it, or what the file has), and it is kept for\n" +
			"the next remotes. Without it, the one that is kept is used, or else that of a remote\n" +
			"that you already have, or a client_secret.json in the downloads folder. If there is none,\n" +
			"rclone's own is, which everybody shares and Google slows down.\n" +
			"\n" +
			"On another device that syncs with this one, it makes the remotes of the backup that\n" +
			"rclone doesn't know there, one at a time.\n" +
			"\n" +
			"Over SSH, open the link on the device in front of you. The page at the end doesn't open\n" +
			"there: copy its address and paste it here."),
		Example: "  anicli remotes create\n" +
			"  anicli remotes create gdrive2 --client-secret ~/Downloads\n" +
			"  anicli remotes create gdrive2:Backup/Animes",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			s, err := config.Load()
			if err != nil {
				return err
			}
			r := gdrive.Rclone{Bin: s.RcloneBin, Flags: s.RcloneFlags}
			known, err := r.Remotes(ctx)
			if err != nil {
				return err
			}
			n := gdrive.Suggest(s, known, s.Remotes()...)
			if len(args) > 0 {
				name, folder, ok := strings.Cut(args[0], ":")
				n = gdrive.New{Name: name, Folder: gdrive.FolderFor(s)}
				for _, r := range s.Remotes() {
					if gdrive.NameOf(r) == name { // it is made for another device's
						_, n.Folder, _ = strings.Cut(r, ":")
						break
					}
				}
				if ok {
					n.Folder = folder
				}
			}
			from := i18n.T("yours##client")
			switch {
			case strings.TrimSpace(client) != "":
				if n.Client, err = gdrive.ReadClient(client); err != nil {
					return err
				}
			case shared:
			default:
				if found := r.Choices(ctx, s, s.DownloadDir); len(found) > 0 {
					n.Client, from = found[0].Client, found[0].From()
				}
			}
			if err := n.Check(s, known); err != nil {
				return err
			}
			if n.Client == (gdrive.Client{}) {
				fmt.Fprintln(out, i18n.T("Google client: rclone's own, which everybody shares and Google slows down (--client-secret uses yours)"))
			} else {
				i18n.Fprintf(out, "Google client: %s (%s)\n", n.Client.Short(), from)
			}

			token, err := signIn(ctx, r, n.Client, cmd.InOrStdin(), out, cmd.ErrOrStderr(), noBrowser)
			if err != nil {
				return err
			}
			if err := r.Create(ctx, n.Name, n.Client, token); err != nil {
				return err
			}
			others := s.Remotes()
			if s, err = config.Load(); err != nil { // the sign-in may have taken long
				return err
			}
			was := n.In(s)
			if err := n.Join(&s); err != nil {
				return i18n.Errorf("rclone has %s now, but it isn't part of the backup: %w", n.Name, err)
			}
			if err := config.Save(s); err != nil {
				return err
			}
			if was {
				i18n.Fprintf(out, "%s was made: this device has access to %s now.\n", n.Name, n.Target())
			} else {
				i18n.Fprintf(out, "%s was made, and %s is now part of the backup.\n", n.Name, n.Target())
			}
			if doubts := r.Doubts(ctx, n, others); doubts != "" {
				i18n.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", doubts)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&client, "client-secret", "", i18n.T("Google's client_secret.json: the file, its folder or what it has. It is kept for the next remotes"))
	cmd.Flags().BoolVar(&shared, "shared-client", false, i18n.T("Use rclone's own client, even if there is another"))
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, i18n.T("Don't try to open the browser by itself"))
	cmd.MarkFlagsMutuallyExclusive("client-secret", "shared-client")
	return cmd
}

// signIn has somebody allow the access to a Google Drive, in the browser of
// this device or of another, and returns the token that rclone wants.
func signIn(ctx context.Context, r gdrive.Rclone, c gdrive.Client, in io.Reader, out, errOut io.Writer, noBrowser bool) (string, error) {
	l, err := r.SignIn(ctx, c)
	if err != nil {
		return "", err
	}
	defer l.Close()
	i18n.Fprintf(out, "Open the link below and allow the access, with the Google account that the files are to go to:\n\n  %s\n\n", l.URL)
	if !noBrowser {
		if err := auth.OpenBrowser(l.URL); err != nil {
			i18n.Fprintf(errOut, "Warning: %v\n", err)
		}
	}
	fmt.Fprintln(out, i18n.T("Waiting for the browser... If it is on another device, the page at the end doesn't open: copy its address, paste it here and press Enter."))
	go func() {
		for lines := bufio.NewScanner(in); lines.Scan(); {
			if strings.TrimSpace(lines.Text()) == "" {
				continue
			}
			if err := l.Paste(ctx, lines.Text()); err != nil {
				i18n.Fprintf(errOut, "Invalid input: %v. Try again:\n", err)
			}
		}
	}()
	return l.Token()
}
