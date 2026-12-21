package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/transfer"
)

func newRemotesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "remotes",
		Aliases: []string{"remotos"},
		Short:   "Mostra e muda os remotos em que o backup está (mais de um soma o espaço)",
		Long: "O backup pode ficar em vários remotos do rclone, para somar o espaço deles: outra\n" +
			"conta, outro serviço ou outra pasta. Todos têm a mesma estrutura (0-9, Letra A..Z)\n" +
			"e aparecem juntos na aba Remoto, na biblioteca e em `anicli remote ls`.\n\n" +
			"  - Um anime novo vai para o remoto padrão.\n" +
			"  - O que falta de um anime que já está no backup vai para onde ele está.\n" +
			"  - --remote (ou o destino na janela de envio) escolhe outro só para aquele envio;\n" +
			"    as partes de um anime podem ficar em remotos diferentes e abrem como uma só.\n\n" +
			"Os remotos precisam existir no rclone (`rclone config`).",
		Example: "  anicli remotes\n" +
			"  anicli remotes add gdrive2:Animes\n" +
			"  anicli remotes default gdrive2:Animes\n" +
			"  anicli remotes rm gdrive2:Animes",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := config.Load()
			if err != nil {
				return err
			}
			if s.DefaultRemote == "" {
				fmt.Fprintln(cmd.OutOrStdout(), "Nenhum remoto configurado: `anicli remotes add gdrive:Animes`")
				return nil
			}
			printRemotes(cmd.Context(), cmd.OutOrStdout(), s)
			return nil
		},
	}
	change := func(use, short, done string, aliases []string, apply func(*config.Settings, string) error) *cobra.Command {
		return &cobra.Command{
			Use:     use + " <remoto:pasta>",
			Aliases: aliases,
			Short:   short,
			Args:    cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := config.Load()
				if err != nil {
					return err
				}
				sync := s.SyncRemote
				if err := apply(&s, args[0]); err != nil {
					return err
				}
				if err := config.Save(s); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), done+"\n", args[0])
				if s.DefaultRemote != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "Padrão: %s\n", s.DefaultRemote)
				}
				if s.SyncRemote != "" && s.SyncRemote != sync {
					fmt.Fprintf(cmd.OutOrStdout(), "O sync continua em %s (muda com `anicli config set sync_remote`).\n", s.SyncRemote)
				}
				return nil
			},
		}
	}
	add := change("add", "Põe mais um remoto no backup", "%s agora faz parte do backup.", nil, (*config.Settings).AddRemote)
	save := add.RunE
	add.RunE = func(cmd *cobra.Command, args []string) error {
		s, _ := config.Load()
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		// A folder that isn't there yet is fine: the first upload makes it.
		_, err := archive.ListRemote(ctx, archive.ListOptions{RemoteDir: args[0], Alone: true, RcloneBin: s.RcloneBin, RcloneFlags: s.RcloneFlags})
		if err := save(cmd, args); err != nil {
			return err
		}
		if err != nil && !archive.IsRemoteNotFound(err) {
			fmt.Fprintf(cmd.ErrOrStderr(), "Aviso: ele não respondeu agora: %v\n", err)
		}
		return nil
	}
	cmd.AddCommand(
		add,
		change("rm", "Tira um remoto do backup (os arquivos continuam lá)", "%s não faz mais parte do backup; os arquivos continuam lá.", []string{"remove", "del"}, (*config.Settings).RemoveRemote),
		change("default", "Escolhe para onde vão os animes novos", "Os animes novos vão para %s.", []string{"padrao"}, (*config.Settings).SetDefaultRemote),
	)
	return cmd
}

// printRemotes lists the remotes with their room, asked of all at once.
func printRemotes(ctx context.Context, out io.Writer, s config.Settings) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	remotes := s.Remotes()
	room := make([]string, len(remotes))
	var wg sync.WaitGroup
	for i, r := range remotes {
		wg.Go(func() {
			space, err := archive.RemoteSpace(ctx, r, s.RcloneBin, s.RcloneFlags)
			switch {
			case errors.Is(err, context.DeadlineExceeded), ctx.Err() != nil:
				room[i] = "não respondeu"
			case err != nil, space.Free < 0:
				room[i] = "espaço desconhecido"
			case space.Total > 0:
				room[i] = fmt.Sprintf("%s livres de %s", transfer.FormatBytes(space.Free), transfer.FormatBytes(space.Total))
			default:
				room[i] = transfer.FormatBytes(space.Free) + " livres"
			}
		})
	}
	wg.Wait()
	for i, r := range remotes {
		mark := " "
		if i == 0 {
			mark = "*"
		}
		fmt.Fprintf(out, "%s %-32s %s\n", mark, r, room[i])
	}
	if len(remotes) > 1 {
		fmt.Fprintln(out, "(* padrão: recebe os animes novos)")
	}
}
